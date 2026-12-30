package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestBudgetAgent is not a test but the fake agent of the test below. It does
// what ORCH_BUDGET_SCRIPT says: a number is a usage_update of that size.
func TestBudgetAgent(t *testing.T) {
	script := os.Getenv("ORCH_BUDGET_SCRIPT")
	if script == "" {
		return
	}
	native := fmt.Sprintf("native-%d", os.Getpid())
	say := func(message map[string]any) {
		message["jsonrpc"] = "2.0"
		_ = json.NewEncoder(os.Stdout).Encode(message)
	}
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var request struct {
			ID     json.RawMessage
			Method string
		}
		_ = json.Unmarshal(line, &request)
		result := map[string]any{}
		switch request.Method {
		case "initialize":
			result["protocolVersion"] = 1
		case "session/new":
			result["sessionId"] = native
		case "session/prompt":
			result["stopReason"] = "end_turn"
			for _, step := range strings.Fields(script) {
				update := map[string]any{}
				switch size, err := strconv.Atoi(step); {
				case err == nil:
					update = map[string]any{"sessionUpdate": "usage_update", "used": size, "size": 200000}
				case step == "text":
					update = map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "x"}}
				case step == "call":
					update = map[string]any{"sessionUpdate": "tool_call", "toolCallId": "1", "title": "read", "kind": "read", "status": "pending"}
				case step == "result":
					update = map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "1", "status": "completed"}
				case step == "fix":
					_ = os.WriteFile("code.txt", []byte("fixed"), 0o600)
					continue
				case step == "wrong":
					_ = os.WriteFile("code.txt", []byte("wrong"), 0o600)
					continue
				case step == "wait": // For the test.
					for {
						if _, err := os.Stat(os.Getenv("ORCH_BUDGET_GO")); err == nil {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					continue
				case step == "hang":
					if _, err := in.ReadBytes('\n'); err != nil { // session/cancel
						os.Exit(0)
					}
					result["stopReason"] = "cancelled"
					continue
				case strings.HasPrefix(step, "total="):
					total, _ := strconv.Atoi(step[len("total="):])
					result["usage"] = map[string]any{"totalTokens": total, "outputTokens": 600}
					continue
				}
				say(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": native, "update": update}})
			}
		default:
			continue
		}
		say(map[string]any{"id": request.ID, "result": result})
	}
}

// Only the agent is fake here: the server, its processes and database, the
// command line, Git and the test command are real. Each agent makes three
// requests, of 1200, 1700 and 2200 tokens, in the order its adapter sends them.
func TestRunBudgetWithLiveUsageOverACP(t *testing.T) {
	interval := runPollInterval
	runPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { runPollInterval = interval })
	const (
		claude = "fix 1000 text 1000 text 1200 result 1500 call 1500 call 1700 result 2000 text 2200 2200 "
		codex  = "fix 1200 call result 1700 call result 2200 text "
	)
	for name, c := range map[string]struct {
		agent          domain.AgentProvider
		script, budget string
		want, not      []string
	}{
		// Counting the repeated sizes again gives 10100, more than the budget.
		"claude fits":       {agent: "claude", script: claude + "wait total=5100", budget: "7000", want: []string{"PASSED", "Tokens: 5100 (new input 4500"}, not: []string{"NOT PASSED", "estimated"}},
		"claude is stopped": {agent: "claude", script: claude + "hang", budget: "5000", want: []string{"NOT PASSED", "stopped at the token budget (estimated 5100 of 5000 used)", "Tokens: estimated 5100"}},
		"codex fits":        {agent: "codex-acp", script: codex + "wait total=5100", budget: "7000", want: []string{"PASSED", "Tokens: 5100 (new input 4500"}, not: []string{"NOT PASSED", "estimated"}},
		// Without its first request there are only 3900, less than the budget.
		"codex is stopped":        {agent: "codex-acp", script: codex + "hang", budget: "5000", want: []string{"NOT PASSED", "stopped at the token budget (estimated 5100 of 5000 used)", "Tokens: estimated 5100"}},
		"stopped, but it reports": {agent: "claude", script: claude + "hang total=5300", budget: "5000", want: []string{"stopped at the token budget (5300 of 5000 used)"}, not: []string{"estimated"}},
		"reported at the end":     {agent: "claude", script: "total=5300", budget: "5000", want: []string{"the agent changed nothing", "Tokens: 5300"}, not: []string{"estimated"}},
		// No second attempt starts after failed tests.
		"tests fail, reported":  {agent: "claude", script: "wrong total=5300", budget: "5000", want: []string{"tests failed", "stopped at the token budget (5300 of 5000 used)"}, not: []string{"estimated", "Attempt 2 of 2"}},
		"tests fail, estimated": {agent: "codex-acp", script: "wrong text 1200", budget: "5000", want: []string{"tests failed", "codex-acp did not report its total tokens, so the budget cannot be enforced", "Tokens: estimated 1200"}, not: []string{"Attempt 2 of 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo, release := runTestRepository(t), t.TempDir()+"/go"
			address, api, _ := startFakeAgentServerAs(t, c.agent, repo, "TestBudgetAgent", map[string]string{"ORCH_BUDGET_SCRIPT": c.script, "ORCH_BUDGET_GO": release})
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			var out strings.Builder
			done := make(chan error, 1)
			go func() {
				done <- Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, []string{"--server", "http://" + address, "run", "--provider", string(c.agent), "--description", "x", "--repo", repo, "--attempts", "2", "--budget", c.budget, "--", os.Args[0], "-test.run=^TestRunGateHelper$"})
			}()
			usage := func() domain.TokenUsage {
				all, err := api.ListSessions(ctx)
				if err != nil || len(all) != 1 {
					return domain.TokenUsage{}
				}
				session, err := api.GetSession(ctx, all[0].ID) // The list has no live usage.
				if err != nil || session.Usage == nil {
					return domain.TokenUsage{}
				}
				return *session.Usage
			}
			if strings.Contains(c.script, "wait") {
				for usage().Total() != 5100 && ctx.Err() == nil {
					time.Sleep(10 * time.Millisecond)
				}
				if live := usage(); !live.Estimated {
					t.Errorf("a running session reports %+v", live)
				}
				time.Sleep(10 * runPollInterval) // Let run see it too.
				writeFile(t, release, "")
			}
			err := <-done
			text := out.String() + fmt.Sprint(err)
			for _, want := range c.want {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, not := range c.not {
				if strings.Contains(text, not) {
					t.Errorf("unexpected %q", not)
				}
			}
			if saved := usage(); saved.Estimated == strings.Contains(c.script, "total=") {
				t.Errorf("saved usage: %+v", saved)
			}
			if t.Failed() {
				t.Log(text)
			}
		})
	}
}
