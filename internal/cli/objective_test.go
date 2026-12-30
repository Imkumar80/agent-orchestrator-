package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/objective"
)

var plannedTask = regexp.MustCompile(`Your task \((\S+)\)`)

// TestObjectiveAgent is a fake ACP agent that plans, does tasks, and waits
// without end for a file named after the task when "hold-<task>" exists.
func TestObjectiveAgent(t *testing.T) {
	dir := os.Getenv("ORCH_OBJECTIVE_AGENT")
	if dir == "" {
		return
	}
	in := bufio.NewReader(os.Stdin)
	var hanging json.RawMessage
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct{ Prompt []struct{ Text string } }
		}
		_ = json.Unmarshal(line, &request)
		result := map[string]any{}
		switch request.Method {
		case "initialize":
			result["protocolVersion"] = 1
		case "session/new":
			result["sessionId"] = fmt.Sprintf("native-%d", os.Getpid())
		case "session/prompt":
			prompt := request.Params.Prompt[0].Text
			save := func(name, text string) {
				if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
					os.Exit(5)
				}
			}
			result["usage"] = map[string]any{"totalTokens": 1000, "outputTokens": 100}
			if _, err := os.Stat(filepath.Join(dir, "hang-review")); err == nil && strings.Contains(prompt, "Independently inspect") {
				say := func(update map[string]any) {
					_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": fmt.Sprintf("native-%d", os.Getpid()), "update": update}})
				}
				say(map[string]any{"sessionUpdate": "usage_update", "used": 4000, "size": 200000})
				say(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "looking"}})
				save(".agent-orchestrator-review.json", `{"complete":false,"reason":"not opened: right.txt","findings":[{"kind":"defect","severity":"high","file":"code.txt","quote":"fixed","description":"found before the stop","evidence":"e"}]}`)
				say(map[string]any{"sessionUpdate": "usage_update", "used": 5000, "size": 200000})
				hanging = request.ID
				continue
			}
			if strings.Contains(prompt, "Independently inspect") {
				for range 20 { // Events are live only, so repeat them until somebody listens.
					_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
						"sessionId": fmt.Sprintf("native-%d", os.Getpid()), "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "1", "title": "read left.txt", "kind": "read", "status": "completed"}}})
					time.Sleep(25 * time.Millisecond)
				}
				answer := `{"complete":true}`
				if _, err := os.Stat("fix-1.txt"); err != nil {
					line, _ := os.ReadFile("left.txt")
					answer = fmt.Sprintf(`{"complete":true,"findings":[{"kind":"defect","severity":"high","file":"left.txt","line":1,"quote":%q,"description":"left is \u001b[31mwrong","evidence":"see the line"}],
						"remember":[{"kind":"procedural","content":"Keep left before right.","file":"left.txt","quote":%q,"reason":"order matters"}]}`, line, line)
				}
				save("code.txt", "changed by the reviewer")
				save(".agent-orchestrator-review.json", answer)
			} else if found := plannedTask.FindStringSubmatch(prompt); found == nil {
				save(".agent-orchestrator-plan.json", `{"tasks":[
					{"id":"left","objective":"write left","files":["left.txt"],"check":"final"},
					{"id":"right","objective":"write right \u001b[31mred","files":["right.txt"],"check":"final"},
					{"id":"join","objective":"fix the code","files":["code.txt"],"depends_on":["left","right"]}]}`)
			} else {
				task := found[1]
				save(filepath.Join(dir, "started-"+task), prompt)
				for {
					if _, err := os.Stat(filepath.Join(dir, "hold-"+task)); err != nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if task == "join" {
					save("code.txt", "fixed")
				} else {
					save(task+".txt", fmt.Sprint(task, " by ", os.Getpid()))
				}
				save(".agent-orchestrator-report.json", `{"status":"done","summary":"wrote `+task+`"}`)
			}
			result["stopReason"] = "end_turn"
		case "session/cancel":
			if hanging == nil {
				continue
			}
			request.ID, hanging = hanging, nil
			result["stopReason"] = "cancelled"
		default:
			continue
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}
}

var objectiveID = regexp.MustCompile(`obj_[0-9a-f]{12}`)

func TestObjectiveFromPlanToMerge(t *testing.T) {
	interval := runPollInterval
	runPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { runPollInterval = interval })
	repo, dir := runTestRepository(t), t.TempDir()
	mustGit(t, repo, "config", "user.name", "t")
	mustGit(t, repo, "config", "user.email", "t@example.invalid")
	mustGit(t, repo, "config", "commit.gpgsign", "false")
	address, _, stopServer := startFakeAgentServer(t, repo, "TestObjectiveAgent", map[string]string{"ORCH_OBJECTIVE_AGENT": dir})
	limit, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	in := func(ctx context.Context, args ...string) (string, error) {
		var out strings.Builder
		err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, append([]string{"--server", "http://" + address, "objective"}, args...))
		return out.String(), err
	}
	do := func(want string, args ...string) string {
		t.Helper()
		out, err := in(limit, args...)
		if text := out + fmt.Sprint(err); !strings.Contains(text, want) {
			t.Fatalf("%v: %v, want %q\n%s", args, err, want, out)
		}
		if strings.ContainsRune(out, 0x1b) {
			t.Errorf("%v: an agent's text controls the terminal", args)
		}
		return out
	}
	begin := func(options ...string) string {
		t.Helper()
		args := append([]string{"start", "--description", "fix everything", "--agents", "opencode", "--repo", repo}, options...)
		return objectiveID.FindString(do("Nothing runs before you approve it", append(args, "--", os.Args[0], "-test.run=^TestRunGateHelper$")...))
	}
	ended := make(chan error, 1)
	approve := func(ctx context.Context, id string) {
		_ = os.Remove(filepath.Join(dir, "started-join")) // From an earlier attempt.
		go func() {
			out, err := in(ctx, "approve", id)
			if err != nil {
				err = fmt.Errorf("%w\n%s", err, out)
			}
			ended <- err
		}()
	}
	started := func(task string) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "started-"+task)); err == nil {
				_ = os.Remove(filepath.Join(dir, "started-"+task))
				return
			} else if time.Now().After(deadline) {
				select {
				case err := <-ended:
					t.Fatalf("no agent started %s: %v", task, err)
				default:
					t.Fatal("no agent started " + task)
				}
			}
		}
	}
	hold := filepath.Join(dir, "hold-join")
	seed := mustGit(t, repo, "rev-parse", "HEAD")

	// Plan, refuse early steps, stop halfway, resume, and merge.
	id := begin()
	do("needs your approval", "resume", id)
	do("only a verified one", "accept", id)
	if _, err := os.Stat(filepath.Join(dir, "started-left")); err == nil {
		t.Fatal("a task ran before the plan was approved")
	}
	writeFile(t, hold, "")
	ctx, stop := context.WithCancel(limit)
	approve(ctx, id)
	started("join")
	do("another command is working", "resume", id)
	stop()
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("stopped approve = %v", err)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	do("VERIFIED, not merged", "resume", id)
	if mustGit(t, repo, "rev-parse", "HEAD") != seed || mustGit(t, repo, "status", "--porcelain") != "" {
		t.Fatal("the user's checkout changed before accept")
	}
	shown := do("the agent says: wrote left", "show", id)
	for _, want := range []string{"deferred", "Integrated changes", "Retries          1"} {
		if !strings.Contains(shown, want) {
			t.Errorf("show lacks %q:\n%s", want, shown)
		}
	}
	var saved struct {
		Metrics struct {
			Integrated    int `json:"tasks_integrated"`
			Interventions int `json:"human_interventions"`
		}
	}
	if err := json.Unmarshal([]byte(do("metrics", "show", id, "--json")), &saved); err != nil || saved.Metrics.Integrated != 3 || saved.Metrics.Interventions != 3 {
		t.Errorf("metrics = %+v, %v", saved, err)
	}
	do("Merged into", "accept", id)
	for name, want := range map[string]string{"code.txt": "fixed", "left.txt": "left", "right.txt": "right"} {
		if got, _ := os.ReadFile(filepath.Join(repo, name)); !strings.HasPrefix(string(got), want) {
			t.Errorf("%s = %q", name, got)
		}
	}
	if left := mustGit(t, repo, "branch", "--list", "agent/*"); left != "" {
		t.Errorf("branches left: %s", left)
	}
	do("already accepted", "reject", id)

	// Cancel from another terminal, then delete the work.
	writeFile(t, hold, "")
	plan := filepath.Join(dir, "plan.json")
	writeFile(t, plan, `{"tasks":[{"id":"join","objective":"fix the code"}]}`)
	id = begin("--plan", plan)
	approve(limit, id)
	started("join")
	do("Asked the process", "cancel", id)
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("cancelled approve = %v", err)
	}
	do("Rejected", "reject", id)
	if left := mustGit(t, repo, "branch", "--list", "agent/*"); left != "" {
		t.Errorf("branches left: %s", left)
	}

	// Lose the server while an agent works.
	patience := runPollPatience
	runPollPatience = 200 * time.Millisecond
	t.Cleanup(func() { runPollPatience = patience })
	id = begin("--plan", plan)
	approve(limit, id)
	started("join")
	stopServer()
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "not known what happened to join") {
		t.Fatalf("approve without a server = %v", err)
	}
	do("is unreachable", "resume", id, "--retry", "join")
}

func TestObjectiveChecksItsInputBeforeAnythingRuns(t *testing.T) {
	repo := runTestRepository(t)
	plan := filepath.Join(t.TempDir(), "plan.json")
	writeFile(t, plan, `{"tasks":[{"id":"a","objective":"a","depends_on":["a"]}]}`)
	address, _, _ := startFakeAgentServer(t, repo, "TestObjectiveAgent", map[string]string{"ORCH_OBJECTIVE_AGENT": t.TempDir()})
	for want, args := range map[string][]string{
		"usage:":              {"start", "--description", "x"},
		"must be at least 1":  {"start", "--description", "x", "--parallel", "0", "--", "true"},
		"is not enabled":      {"start", "--description", "x", "--agents", "opencode,codex", "--", "true"},
		"form a loop":         {"start", "--description", "x", "--agents", "opencode", "--repo", repo, "--plan", plan, "--", "true"},
		"objective not found": {"approve", "obj_000000000000"},
		"unknown objective":   {"dance"},
		"inside a Git":        {"start", "--description", "x", "--agents", "opencode", "--repo", t.TempDir(), "--", "true"},
	} {
		var out strings.Builder
		err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"--server", "http://" + address, "objective"}, args...))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v = %v, want %q", args, err, want)
		}
	}
	worktrees, err := config.WorktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(worktrees); !os.IsNotExist(err) {
		t.Errorf("worktrees were created: %v", err)
	}
}

// A coordinator that crashed repeats its last request. The real server must
// return to that session, running or ended, and not start another agent.
func TestRepeatedRequestReturnsToTheSameSession(t *testing.T) {
	repo, dir := runTestRepository(t), t.TempDir()
	_, api, _ := startFakeAgentServer(t, repo, "TestObjectiveAgent", map[string]string{"ORCH_OBJECTIVE_AGENT": dir})
	hold := filepath.Join(dir, "hold-left")
	writeFile(t, hold, "")
	sessions := make(chan domain.SessionID, 3)
	request := objective.Request{TaskID: "task_repeated", Agent: "opencode", Dir: repo, Prompt: "Your task (left): x", CreatedAt: time.Now(),
		Started: func(id domain.SessionID) { sessions <- id }, Used: func(domain.TokenUsage) bool { return false }}
	agents := serverAgents{context.Background(), api}
	results := make(chan objective.Result, 2)
	for range 2 {
		go func() { results <- agents.Run(context.Background(), request) }()
	}
	first, second := <-sessions, <-sessions
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	for _, result := range []objective.Result{<-results, <-results, agents.Run(context.Background(), request)} {
		if result.Outcome != "completed" || result.SessionID != first || result.Err != nil {
			t.Errorf("result = %+v", result)
		}
	}
	all, err := api.ListSessions(context.Background())
	if err != nil || len(all) != 1 || first != second {
		t.Errorf("%d sessions (%s, %s), %v", len(all), first, second, err)
	}
}
