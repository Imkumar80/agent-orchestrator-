package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/app"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

var partName = regexp.MustCompile(`part-\w+`)

const parallelRuns = 3

// TestParallelRunAgent is a fake ACP agent. It saves its prompt, waits until the
// agents of all runs are at the same attempt, and then writes code.txt.
func TestParallelRunAgent(t *testing.T) {
	dir := os.Getenv("ORCH_PARALLEL_AGENT")
	if dir == "" {
		return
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
			name, attempt, code := partName.FindString(prompt), "first", "broken"
			if strings.Contains(prompt, "The tests failed") {
				attempt, code = "second", "fixed"
			}
			_ = os.WriteFile(filepath.Join(dir, attempt+"-"+name), []byte(prompt), 0o600)
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
				if all, _ := filepath.Glob(filepath.Join(dir, attempt+"-*")); len(all) == parallelRuns {
					break
				}
				if time.Now().After(deadline) {
					os.Exit(4)
				}
			}
			_ = os.WriteFile("code.txt", []byte(code+" "+name), 0o600)
			result["stopReason"] = "end_turn"
		default:
			continue
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}
}

// TestParallelRunGate is the test command. It passes once code.txt is fixed.
func TestParallelRunGate(t *testing.T) {
	if os.Getenv("RUN_GATE_HELPER") != "1" {
		return
	}
	code, _ := os.ReadFile("code.txt")
	fmt.Printf("the tests saw %q\n", code)
	if !strings.HasPrefix(string(code), "fixed") {
		os.Exit(1)
	}
	os.Exit(0)
}

// startFakeAgentServer runs the real server with one agent, opencode, which is the
// given test in this binary. stop ends the server early.
func startFakeAgentServer(t *testing.T, repo, agent string, environment map[string]string) (address string, api *client.Client, stop func()) {
	t.Helper()
	return startFakeAgentServerAs(t, domain.ProviderOpenCode, repo, agent, environment)
}

func startFakeAgentServerAs(t *testing.T, name domain.AgentProvider, repo, agent string, environment map[string]string) (address string, api *client.Client, stop func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address = listener.Addr().String()
	_ = listener.Close()
	environment["GORACE"] = "atexit_sleep_ms=0"
	definition, _ := json.Marshal(config.ACPProcess{
		Name: name, Executable: os.Args[0], Args: []string{"-test.run=^" + agent + "$"},
		Environment: environment, StartupTimeout: "1m",
	})
	values := map[string]string{
		config.EnvHTTPAddress: address, config.EnvDatabasePath: filepath.Join(t.TempDir(), "app.db"), config.EnvWorkspace: repo,
		config.EnvEnabledProviders: string(name), config.EnvMemoryEnabled: "false", config.EnvACPConfig: string(definition),
	}
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) { value, ok := values[key]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.RunWithConfig(ctx, cfg) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	api, _ = client.New("http://" + address)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := api.Health(ctx); err == nil {
			return address, api, stop
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// Only the agent is fake here: the server, Git, the worktrees, the test command
// and the run log are real.
func TestParallelRunsRetryIndependently(t *testing.T) {
	repo, prompts := runTestRepository(t), t.TempDir()
	ctx := context.Background()
	address, api, _ := startFakeAgentServer(t, repo, "TestParallelRunAgent", map[string]string{"ORCH_PARALLEL_AGENT": prompts})

	limit, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	type outcome struct {
		output string
		err    error
	}
	results := make(chan outcome, parallelRuns)
	for i := range parallelRuns {
		go func() {
			var out strings.Builder
			err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(limit, []string{"--server", "http://" + address, "run", "--provider", "opencode",
				"--description", fmt.Sprintf("Fix part-%c", 'a'+i), "--repo", repo, "--attempts", "2", "--", os.Args[0], "-test.run=^TestParallelRunGate$"})
			results <- outcome{out.String(), err}
		}()
	}
	for range parallelRuns {
		if got := <-results; got.err != nil {
			t.Errorf("run error = %v\n%s", got.err, got.output)
		}
	}

	lines := strings.Split(strings.TrimSpace(readRunLog(t)), "\n")
	if len(lines) != parallelRuns {
		t.Fatalf("%d log lines for %d runs:\n%s", len(lines), parallelRuns, strings.Join(lines, "\n"))
	}
	worktrees, err := config.WorktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range lines {
		var record runRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		name := partName.FindString(record.Description)
		seen[name] = true
		if !record.Passed || len(record.AttemptResults) != 2 || record.AttemptResults[0].Verification != "failed" || record.AttemptResults[1].Verification != "passed" {
			t.Fatalf("record of %s = %+v", name, record)
		}
		for _, attempt := range record.AttemptResults {
			if attempt.SessionID == nil {
				t.Fatalf("%s: no session in %+v", name, attempt)
			}
			session, err := api.GetSession(ctx, *attempt.SessionID)
			if err != nil || session.TaskID != attempt.TaskID || seen[string(session.ID)] {
				t.Errorf("%s: attempt %+v has session %+v, %v", name, attempt, session, err)
			}
			seen[string(session.ID)] = true
		}
		worktree := filepath.Join(worktrees, string(record.TaskID))
		if code, _ := os.ReadFile(filepath.Join(worktree, "code.txt")); string(code) != "fixed "+name {
			t.Errorf("the worktree of %s has %q", name, code)
		}
		if branch := mustGit(t, worktree, "symbolic-ref", "--short", "HEAD"); branch != "agent/"+string(record.TaskID) {
			t.Errorf("the worktree of %s is on %s", name, branch)
		}
		prompt, _ := os.ReadFile(filepath.Join(prompts, "second-"+name))
		if !strings.Contains(string(prompt), `the tests saw "broken `+name+`"`) {
			t.Errorf("the retry prompt of %s lacks its test output: %s", name, prompt)
		}
		for _, other := range partName.FindAllString(string(prompt), -1) {
			if other != name {
				t.Errorf("the retry prompt of %s mentions %s", name, other)
			}
		}
	}
	if len(seen) != 3*parallelRuns { // A name and two sessions for each run.
		t.Errorf("seen = %v", seen)
	}
	if code, _ := os.ReadFile(filepath.Join(repo, "code.txt")); string(code) != "broken" || mustGit(t, repo, "status", "--porcelain") != "" {
		t.Errorf("the caller's checkout changed: %q", code)
	}
}

func TestParallelAcceptsLoseNothing(t *testing.T) {
	// Hooks hold task_b after its checks, or task_a in the middle of its merge,
	// while the other one starts. Without a hold, both start at the same time.
	const checks, merge = "held after its checks", "held in its merge"
	for _, held := range []string{checks, merge, "not held"} {
		t.Run(held, func(t *testing.T) {
			repo, dir := runTestRepository(t), t.TempDir()
			for _, setting := range [][]string{{"user.name", "t"}, {"user.email", "t@example.invalid"}, {"commit.gpgsign", "false"}, {"core.hooksPath", filepath.ToSlash(dir)}} {
				mustGit(t, repo, "config", setting[0], setting[1])
			}
			ids := []string{"task_a", "task_b"}
			for _, id := range ids {
				worktree := filepath.Join(t.TempDir(), id)
				mustGit(t, repo, "worktree", "add", "-q", "-b", "agent/"+id, worktree)
				writeFile(t, filepath.Join(worktree, id+".txt"), id)
				mustGit(t, worktree, "add", "-A")
				if err := appendRunRecord(runLogPath(t), runRecord{TaskID: domain.TaskID(id), Description: id, Passed: true}); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(repo, "other.txt"), "mine") // So that no merge is a fast-forward.
			mustGit(t, repo, "add", "-A")
			mustGit(t, repo, "commit", "-qm", "other work")

			exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
			if held != "not held" {
				const hook = "#!/bin/sh\n[ %s ] || exit 0\ncd '%s' || exit 1\n: > %s-ready\nn=0\nwhile [ ! -e %[3]s-go ] && [ $n -lt 1200 ]; do n=$((n+1)); sleep 0.05; done\n"
				for name, content := range map[string]string{
					"pre-commit":         fmt.Sprintf(hook, `"$(git symbolic-ref --short HEAD)" = agent/task_b`, filepath.ToSlash(dir), "b"),
					"prepare-commit-msg": fmt.Sprintf(hook, `"$2" = merge`, filepath.ToSlash(dir), "a"), // MERGE_HEAD exists here.
				} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			done := map[string]chan error{}
			start := func(id string) {
				result := make(chan error, 1)
				done[id] = result
				go func() { _, err := runAccept(repo, id); result <- err }()
			}
			wait := func(what string, ready func() bool) {
				t.Helper()
				for deadline := time.Now().Add(30 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("timed out waiting for %s", what)
					}
				}
			}
			errs := map[string]error{}
			if held == merge {
				writeFile(t, filepath.Join(dir, "b-go"), "")
				start("task_a")
				wait("task_a to be in its merge", func() bool { return exists("a-ready") })
				start("task_b")
				wait("task_b to be refused", func() bool { return len(done["task_b"]) == 1 })
				writeFile(t, filepath.Join(dir, "a-go"), "")
			} else {
				start("task_b")
				if held == checks {
					wait("task_b to pass its checks", func() bool { return exists("b-ready") })
				}
				start("task_a")
			}
			if held == checks {
				wait("task_a to merge or be refused", func() bool { return exists("a-ready") || len(done["task_a"]) == 1 })
				writeFile(t, filepath.Join(dir, "b-go"), "")
				if exists("a-ready") { // task_a is in its merge, so let task_b meet it.
					wait("task_b to end", func() bool { return len(done["task_b"]) == 1 })
				}
				writeFile(t, filepath.Join(dir, "a-go"), "")
			}
			for _, id := range ids {
				if errs[id] = <-done[id]; errs[id] != nil && !strings.Contains(errs[id].Error(), "another accept") {
					t.Errorf("%s was refused unclearly: %v", id, errs[id])
				}
			}
			if errs["task_a"] != nil && errs["task_b"] != nil {
				t.Errorf("neither was accepted: %v", errs)
			}
			if held != "not held" && errs["task_a"] == nil && errs["task_b"] == nil {
				t.Error("the second accept was not refused while the first was held")
			}
			for _, id := range ids {
				if errs[id] != nil {
					if _, err := runAccept(repo, id); err != nil {
						t.Errorf("second try for %s: %v", id, err)
					}
				}
			}
			for _, name := range ids {
				if got, err := git(context.Background(), repo, "show", "HEAD:"+name+".txt"); got != name {
					t.Errorf("%s in HEAD = %q, %v", name, got, err)
				}
			}
			if status := mustGit(t, repo, "status", "--porcelain"); status != "" {
				t.Errorf("the checkout is not clean:\n%s", status)
			}
			if branches := mustGit(t, repo, "branch", "--list", "agent/*"); branches != "" {
				t.Errorf("branches left behind: %s", branches)
			}
			mustGit(t, repo, "fsck", "--strict")
		})
	}
}
