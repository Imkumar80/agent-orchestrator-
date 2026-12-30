package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/objective"
)

func TestObjectiveReviewFixAndMemory(t *testing.T) {
	interval := runPollInterval
	runPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { runPollInterval = interval })
	repo := runTestRepository(t)
	mustGit(t, repo, "config", "user.name", "t")
	mustGit(t, repo, "config", "user.email", "t@example.invalid")
	mustGit(t, repo, "config", "commit.gpgsign", "false")
	address, _, _ := startFakeAgentServer(t, repo, "TestObjectiveAgent", map[string]string{"ORCH_OBJECTIVE_AGENT": t.TempDir()})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	do := func(want string, args ...string) string {
		t.Helper()
		var out strings.Builder
		err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, append([]string{"--server", "http://" + address, "objective"}, args...))
		if text := out.String() + fmt.Sprint(err); !strings.Contains(text, want) {
			t.Fatalf("%v: %v, want %q\n%s", args, err, want, out.String())
		}
		if strings.ContainsRune(out.String(), 0x1b) {
			t.Errorf("%v: an agent's text controls the terminal", args)
		}
		return out.String()
	}
	start := func(description string, options ...string) string {
		t.Helper()
		args := append([]string{"start", "--description", description, "--agents", "opencode", "--repo", repo, "--yes"}, options...)
		return objectiveID.FindString(do("VERIFIED, not merged", append(args, "--", os.Args[0], "-test.run=^TestRunGateHelper$")...))
	}

	do("needs --reviews", "start", "--description", "x", "--reviewer", "opencode", "--repo", repo, "--", "true")
	do("procedural", "memory", "--repo", repo, "add", "--kind", "procedural", "--content", "Write plain files.")
	id := start("fix everything", "--reviews", "2")
	do("F1   open      high          defect   left.txt:1", "findings", id)
	do("see the line", "findings", id, "--finding", "F1")
	do("read left.txt", "log", id, "--activity")
	do("it changed files in its own copy, which was thrown away: code.txt", "show", id)
	do("project rules", "context", id)
	do("Write plain files.", "context", id, "--of", "review.1")
	do("there is no finding", "fix", id, "--finding", "F7")
	do("say why", "dismiss", id, "--finding", "F1")

	do("the reviewer found nothing to act on", "fix", id)
	do("F1   addressed", "findings", id)
	do("review 3", "review", id) // A person can always ask for one more.
	do("Merged into", "accept", id)
	if got, _ := os.ReadFile(repo + "/code.txt"); string(got) != "fixed" {
		t.Errorf("code.txt = %q", got)
	}

	listed := do("proposed", "memory", "--repo", repo, "list")
	proposed := regexp.MustCompile(`mem_[0-9a-f]+  procedural  proposed`).FindString(listed)
	if proposed == "" {
		t.Fatalf("no proposal:\n%s", listed)
	}
	proposed, _, _ = strings.Cut(proposed, " ")
	do("Quote", "memory", "--repo", repo, "show", proposed)
	do("active", "memory", "--repo", repo, "approve", proposed)

	// The next objective of this project knows both, and what happened before.
	plan := t.TempDir() + "/plan.json"
	writeFile(t, plan, `{"tasks":[{"id":"left","objective":"write left again","files":["left.txt"]}]}`)
	second := start("write left again", "--plan", plan)
	shown := do("Keep left before right.", "context", second, "--of", "left.1")
	if !strings.Contains(shown, "Write plain files.") || !strings.Contains(shown, id) {
		t.Errorf("the second objective was not given the project's memory:\n%s", shown)
	}
	do("nobody reviewed it", "show", second)
	do("Nothing is remembered", "memory", "--repo", runTestRepository(t), "list")
}

func TestActivityKeepsToolUseOnly(t *testing.T) {
	for payload, want := range map[string]string{
		`{"stream":"stdout","data":{"type":"item.completed","item":{"type":"command_execution","command":"go test","status":"failed","exit_code":1}}}`: "command_execution: go test failed exit code 1",
		`{"stream":"stdout","data":{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"a.go"}],"status":"completed"}}}`:          "file_change: a.go completed",
		`{"stream":"stdout","data":{"type":"item.started","item":{"type":"command_execution","command":"go test"}}}`:                                   ": ",
		`{"stream":"stdout","data":{"type":"item.completed","item":{"type":"agent_message","text":"hello"}}}`:                                          ": ",
		`{"stream":"stdout","kind":"tool_call","data":{"sessionUpdate":"tool_call","title":"Edit a.go","kind":"edit","status":"pending"}}`:             "tool: Edit a.go pending",
		`{"stream":"stdout","kind":"auth/status_update","data":{"title":"someone@example.invalid","status":"x"}}`:                                      ": ",
		`{"kind":"permission_request","tool_kind":"execute","decision":"reject_once"}`:                                                                 "permission: execute reject_once",
		`"text"`: ": ",
	} {
		if kind, text := activity(json.RawMessage(payload)); kind+": "+text != want {
			t.Errorf("%s = %q", payload, kind+": "+text)
		}
	}
}

func TestReviewStoppedByItsBudgetAndReviewerAlone(t *testing.T) {
	interval := runPollInterval
	runPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { runPollInterval = interval })
	repo, dir := runTestRepository(t), t.TempDir()
	mustGit(t, repo, "config", "user.name", "t")
	mustGit(t, repo, "config", "user.email", "t@example.invalid")
	mustGit(t, repo, "config", "commit.gpgsign", "false")
	address, _, _ := startFakeAgentServer(t, repo, "TestObjectiveAgent", map[string]string{"ORCH_OBJECTIVE_AGENT": dir})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	do := func(want string, args ...string) string {
		t.Helper()
		var out strings.Builder
		err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, append([]string{"--server", "http://" + address, "objective"}, args...))
		if text := out.String() + fmt.Sprint(err); !strings.Contains(text, want) {
			t.Fatalf("%v: %v, want %q\n%s", args, err, want, out.String())
		}
		return out.String()
	}
	plan := dir + "/plan.json"
	writeFile(t, plan, `{"tasks":[{"id":"join","objective":"fix the code","files":["code.txt"]}]}`)
	start := func(options ...string) string {
		t.Helper()
		args := append([]string{"start", "--description", "fix it", "--agents", "opencode", "--repo", repo, "--yes", "--plan", plan}, options...)
		return objectiveID.FindString(do("VERIFIED, not merged", append(args, "--", os.Args[0], "-test.run=^TestRunGateHelper$")...))
	}

	writeFile(t, dir+"/hang-review", "")
	id := start("--reviews", "1", "--budget", "10000")
	shown := do("INCONCLUSIVE", "findings", id)
	for _, want := range []string{"estimated 5000 tokens", "of about 5000 tokens would pass the token budget (estimated 6000 of 10000 used)", "not opened: right.txt", "found before the stop"} {
		if !strings.Contains(shown, want) {
			t.Errorf("missing %q:\n%s", want, shown)
		}
	}
	do("NOT reviewed: the review is inconclusive, but 1 finding(s) were kept", "show", id)
	do("Some of these token counts are estimates", "show", id)
	do("estimated 6000", "list")

	// The coding agent of this objective is no longer enabled on the server.
	if err := os.Remove(dir + "/hang-review"); err != nil {
		t.Fatal(err)
	}
	id = start()
	folder, err := objectiveFolder()
	if err != nil {
		t.Fatal(err)
	}
	store, err := objective.OpenStore(ctx, folder+"/objectives.db")
	if err != nil {
		t.Fatal(err)
	}
	o, err := store.Load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	o.Agents = []domain.AgentProvider{"codex"}
	if err := errors.Join(store.Save(ctx, o), store.Close()); err != nil {
		t.Fatal(err)
	}
	do(`provider "codex" is not enabled`, "review", id)
	do("review 1 of", "review", id, "--agent", "opencode")
	do(`provider "codex" is not enabled`, "fix", id, "--finding", "F1")
	do(`provider "codex" is not enabled`, "replan", id, "--reason", "more")
}
