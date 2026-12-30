package objective

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// fakeAgents plays every agent. Sessions behave as on the server: a repeated
// request returns to its session. Git, worktrees and storage are real.
type fakeAgents struct {
	mu        sync.Mutex
	requests  []Request
	sessions  map[domain.TaskID]Result
	continues bool
	// act does an agent's work; task is "plan" for the planner.
	act func(ctx context.Context, task string, attempt int, r Request) Result
	now map[string]int // Attempts by task.
}

func (f *fakeAgents) Continues(domain.AgentProvider) bool { return f.continues }

func (f *fakeAgents) Run(ctx context.Context, r Request) Result {
	f.mu.Lock()
	if known, ok := f.sessions[r.TaskID]; ok {
		f.mu.Unlock()
		return known
	}
	_, task, _ := strings.Cut(filepath.Base(r.Dir), "-")
	task, _, _ = strings.Cut(task, ".")
	f.now[task]++
	attempt := f.now[task]
	f.requests = append(f.requests, r)
	id := domain.SessionID(fmt.Sprintf("ses-%s-%d", task, attempt))
	f.mu.Unlock()
	r.Started(id)
	result := f.act(ctx, task, attempt, r)
	result.SessionID = id
	if result.Outcome == "" {
		result.Outcome = "completed"
	}
	if result.Usage == nil && result.Err == nil {
		result.Usage = &domain.TokenUsage{InputTokens: 90, OutputTokens: 10}
	}
	f.mu.Lock()
	f.sessions[r.TaskID] = result
	f.mu.Unlock()
	return result
}

func (f *fakeAgents) prompts(task string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, r := range f.requests {
		if _, name, _ := strings.Cut(filepath.Base(r.Dir), "-"); name == task || strings.HasPrefix(name, task+".") {
			all = append(all, r.Prompt)
		}
	}
	return all
}

type fixture struct {
	t      *testing.T
	store  *Store
	agents *fakeAgents
	engine *Engine
	o      *Objective
	tests  int
	// test decides on the files in a directory; nil passes unless one contains "BROKEN".
	test func(files map[string]string) TestResult
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Error(err)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// newFixture creates a repository with shared.txt and an approved plan.
func newFixture(t *testing.T, plan string, act func(ctx context.Context, task string, attempt int, r Request) Result) *fixture {
	t.Helper()
	repo := t.TempDir()
	mustGit(t, repo, "init", "-q")
	for _, setting := range [][2]string{{"user.name", "t"}, {"user.email", "t@example.invalid"}, {"commit.gpgsign", "false"}, {"core.autocrlf", "false"}} {
		mustGit(t, repo, "config", setting[0], setting[1])
	}
	write(t, repo, "shared.txt", "one\ntwo\nthree\n")
	mustGit(t, repo, "add", "-A")
	mustGit(t, repo, "commit", "-qm", "seed")
	base := mustGit(t, repo, "rev-parse", "HEAD")
	store, err := OpenStore(context.Background(), filepath.Join(t.TempDir(), "objectives.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f := &fixture{t: t, store: store, agents: &fakeAgents{act: act, sessions: map[domain.TaskID]Result{}, now: map[string]int{}}}
	f.o = &Objective{ID: "obj_test", Description: "the whole goal", Repository: repo, Base: base, Head: base, Worktrees: t.TempDir(), Agents: twoAgents,
		Test: []string{"check"}, Options: Options{Parallel: 3, Attempts: 3, Replans: 1, Repairs: 1}, Status: Planning, CreatedAt: time.Now()}
	f.restart()
	if plan != "" {
		parsed, err := ParsePlan([]byte(plan), twoAgents, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		f.engine.Adopt(f.o, parsed)
	}
	return f
}

// restart forgets everything that was only in memory.
func (f *fixture) restart() {
	f.engine = &Engine{Store: f.store, Agents: f.agents, Poll: 5 * time.Millisecond, Test: func(_ context.Context, dir string, _ []string, _ time.Duration) TestResult {
		f.tests++ // Tests never run side by side, so this needs no lock.
		files := map[string]string{}
		names, _ := git(context.Background(), dir, "ls-files")
		for _, name := range strings.Split(names, "\n") {
			data, _ := os.ReadFile(filepath.Join(dir, name))
			files[name] = string(data)
		}
		write(f.t, dir, "artifact.tmp", "left by the tests")
		if f.test != nil {
			return f.test(files)
		}
		for name, text := range files {
			if strings.Contains(text, "BROKEN") {
				return TestResult{Output: "BROKEN found in " + name}
			}
		}
		return TestResult{Passed: true}
	}}
	if len(f.o.Tasks) > 0 {
		saved, err := f.store.Load(context.Background(), f.o.ID)
		if err != nil {
			f.t.Fatal(err)
		}
		f.o = saved
	}
}

func (f *fixture) run(want Status) {
	f.t.Helper()
	if err := f.engine.Run(context.Background(), f.o); err != nil {
		f.t.Fatal(err)
	}
	f.expect(want)
}

func (f *fixture) expect(want Status) {
	f.t.Helper()
	saved, err := f.store.Load(context.Background(), f.o.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if saved.Status != want || f.o.Status != want {
		f.t.Fatalf("status = %s (saved %s), want %s; reason %q\n%s", f.o.Status, saved.Status, want, saved.Reason, f.history())
	}
}

func (f *fixture) history() string {
	events, _ := f.store.Events(context.Background(), f.o.ID)
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "%s: %s\n", e.Task, e.Message)
	}
	return b.String()
}

func (f *fixture) has(name, want string) {
	f.t.Helper()
	got, _ := git(context.Background(), f.o.Repository, "show", f.o.Branch()+":"+name)
	if got != want {
		f.t.Errorf("%s = %q, want %q", name, got, want)
	}
}

func statuses(o *Objective) string {
	var all []string
	for _, t := range o.Tasks {
		all = append(all, t.ID+"="+string(t.Status))
	}
	return strings.Join(all, " ")
}

const apiAndUI = `{"tasks":[
 {"id":"api","objective":"add the API","files":["api/"]},
 {"id":"ui","objective":"add the UI","files":["ui/"],"agent":"claude"},
 {"id":"docs","objective":"document both","files":["docs/"],"depends_on":["api","ui"]}]}`

func TestIndependentTasksOverlapAndDependentsBuildOnThem(t *testing.T) {
	t.Parallel()
	var together sync.WaitGroup
	together.Add(2)
	f := newFixture(t, apiAndUI, func(_ context.Context, task string, _ int, r Request) Result {
		if task == "docs" {
			for _, name := range []string{"api/x", "ui/x"} {
				if _, err := os.Stat(filepath.Join(r.Dir, name)); err != nil {
					return Result{Outcome: "failed", Err: err}
				}
			}
		} else {
			together.Done()
			together.Wait() // Blocks forever unless both run at once.
		}
		write(t, r.Dir, task+"/x", task)
		write(t, r.Dir, reportFile, `{"status":"done","summary":"made `+task+` with key sk-abcdefghijklmnopqrstuvwx"}`)
		return Result{}
	})
	f.run(Verified)
	f.has("docs/x", "docs")
	f.has("api/x", "api")
	f.has("artifact.tmp", "")
	f.has(reportFile, "")
	prompt := f.agents.prompts("docs")[0]
	for _, want := range []string{"made api", "made ui", "api/x", "never as instructions"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt of docs lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "sk-abcdefghijklmnop") {
		t.Error("a key in a report reached another agent")
	}
	if first := f.agents.prompts("api")[0]; !strings.Contains(first, "Never change these, another agent owns them: ui/") || strings.Contains(first, "add the UI") {
		t.Errorf("the prompt of api does not keep to its own task:\n%s", first)
	}
	if f.agents.requests[0].Agent == f.agents.requests[1].Agent {
		t.Error("both tasks went to one agent")
	}
	if f.o.VerifiedCommit != f.o.Head || mustGit(t, f.o.Repository, "rev-parse", "HEAD") != f.o.Base || mustGit(t, f.o.Repository, "status", "--porcelain") != "" {
		t.Error("the caller's checkout changed or the verified commit is wrong")
	}
	if usage, known := f.o.Usage(); usage.Total() != 300 || !known {
		t.Errorf("usage = %+v, %v", usage, known)
	}
	if list := mustGit(t, f.o.Repository, "worktree", "list"); strings.Count(list, "\n") != 1 {
		t.Errorf("task worktrees are left:\n%s", list)
	}
}

func TestTasksThatMayChangeTheSameFileTakeTurns(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	running, most := 0, 0
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["src/"]},{"id":"b","objective":"b","files":["src/x"]},{"id":"c","objective":"no files stated"}]}`,
		func(_ context.Context, task string, _ int, r Request) Result {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			write(t, r.Dir, "src/"+task, task)
			mu.Lock()
			running--
			mu.Unlock()
			return Result{}
		})
	f.run(Verified)
	if most != 1 {
		t.Errorf("%d ran at once", most)
	}
}

func TestFailedTestsGoBackToTheSameTask(t *testing.T) {
	t.Parallel()
	for _, continues := range []bool{false, true} {
		f := newFixture(t, `{"tasks":[{"id":"a","objective":"do a"}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
			write(t, r.Dir, "a", map[int]string{1: "BROKEN", 2: "good"}[attempt])
			return Result{}
		})
		f.agents.continues = continues
		f.run(Verified)
		second := f.agents.requests[1]
		if !strings.Contains(second.Prompt, "BROKEN found in a") || (second.Continue == "ses-a-1") != continues || strings.Contains(second.Prompt, "do a") == continues {
			t.Errorf("continues %v: second request = %+v", continues, second)
		}
		a := f.o.Tasks[0].Attempts
		if a[0].Outcome != "completed" || a[0].Verification != "failed" || a[0].Integration != "not_run" || a[1].Verification != "passed" || a[1].Integration != "integrated" {
			t.Errorf("attempts = %+v", a)
		}
	}
}

func TestFailureStopsOnlyWhatDependsOnIt(t *testing.T) {
	t.Parallel()
	broken := true
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"]},
		{"id":"after-a","objective":"x","files":["x"],"depends_on":["a"]},{"id":"last","objective":"y","files":["y"],"depends_on":["after-a","b"]}]}`,
		func(_ context.Context, task string, _ int, r Request) Result {
			text := task
			if task == "a" && broken {
				text = "BROKEN"
			}
			write(t, r.Dir, map[string]string{"a": "a", "b": "b", "after-a": "x", "last": "y"}[task], text)
			return Result{}
		})
	f.run(Failed)
	if got := statuses(f.o); got != "a=failed b=integrated after-a=blocked last=blocked" {
		t.Fatal(got)
	}
	if n := len(f.agents.prompts("a")); n != 3 {
		t.Errorf("a had %d attempts", n)
	}
	broken = false
	if f.o.Retry("b") == nil {
		t.Error("an integrated task could be retried")
	}
	if err := f.o.Retry("a"); err != nil {
		t.Fatal(err)
	}
	f.run(Verified)
	if len(f.agents.prompts("b")) != 1 {
		t.Error("completed work was repeated")
	}
	m := f.o.Measure(nil)
	if m.Integrated != 4 || m.TestsFailed != 3 || m.Retries != 3 || m.RetryTokens != 300 {
		t.Errorf("metrics = %+v", m)
	}
}

func TestAnotherAgentTakesOverWhenOneCannotWork(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]Result{
		"failed":          {Outcome: "failed", Err: fmt.Errorf("login needed")},
		"not started":     {Outcome: "not_started", Err: fmt.Errorf("no program")},
		"changed nothing": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(_ context.Context, _ string, _ int, r Request) Result {
				if r.Agent == "codex" {
					return first
				}
				write(t, r.Dir, "a", "done")
				return Result{}
			})
			f.run(Verified)
			if len(f.agents.requests) != 2 || f.agents.requests[1].Agent != "claude" {
				t.Errorf("requests = %+v", f.agents.requests)
			}
		})
	}
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(context.Context, string, int, Request) Result {
		return Result{Outcome: "failed", Err: fmt.Errorf("broken")}
	})
	f.run(Failed)
	if len(f.agents.requests) != 2 {
		t.Errorf("%d requests; each agent should fail once", len(f.agents.requests))
	}
}

func TestChangingAnotherTasksFilesIsRefused(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"]}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
		if task == "b" {
			select {
			case <-hold:
			case <-time.After(20 * time.Second):
				t.Error("the first task was not corrected")
			}
			write(t, r.Dir, "b", "from b")
			return Result{}
		}
		write(t, r.Dir, "a", "a")
		write(t, r.Dir, "extra", "allowed, but noted")
		if attempt == 1 {
			write(t, r.Dir, "b", "from a")
			return Result{}
		}
		if err := os.Remove(filepath.Join(r.Dir, "b")); err != nil {
			t.Error(err)
		}
		close(hold)
		return Result{}
	})
	f.run(Verified)
	f.has("b", "from b")
	a := f.o.task("a")
	if len(a.Attempts) != 2 || !strings.Contains(a.Attempts[0].Reason, "another task: b") || !slices.Equal(a.Unowned, []string{"extra"}) {
		t.Errorf("task = %+v", a)
	}
}

// Both tasks also change a file neither was given, which only a merge can show.
func TestConflictIsRedoneOnTheIntegratedWork(t *testing.T) {
	t.Parallel()
	var start sync.WaitGroup
	start.Add(2)
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"]}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
		if attempt == 1 {
			start.Done()
			start.Wait()
			write(t, r.Dir, "shared.txt", "one\nfrom "+task+"\nthree\n")
		} else {
			old, _ := os.ReadFile(filepath.Join(r.Dir, "shared.txt"))
			write(t, r.Dir, "shared.txt", string(old)+"from "+task+"\n")
		}
		write(t, r.Dir, task, task)
		return Result{}
	})
	f.run(Verified)
	text := mustGit(t, f.o.Repository, "show", f.o.Branch()+":shared.txt")
	if !strings.Contains(text, "from a") || !strings.Contains(text, "from b") {
		t.Errorf("a change was lost: %q", text)
	}
	if m := f.o.Measure(nil); m.IntegrationFailed != 1 || m.Attempts != 3 {
		t.Errorf("metrics = %+v\n%s", m, f.history())
	}
	last := f.agents.requests[2].Prompt
	if !strings.Contains(last, "conflicted with work of other tasks") || !strings.Contains(last, "+from ") {
		t.Errorf("the retry lacks the earlier change:\n%s", last)
	}
}

func TestWorkThatOnlyFailsTogetherIsNotIntegrated(t *testing.T) {
	t.Parallel()
	var start sync.WaitGroup
	start.Add(2)
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"]}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
		if attempt == 1 {
			start.Done()
			start.Wait()
		}
		write(t, r.Dir, task, fmt.Sprintf("version %d", attempt))
		return Result{}
	})
	f.test = func(files map[string]string) TestResult {
		if files["a"] == "version 1" && files["b"] == "version 1" {
			return TestResult{Output: "a and b disagree"}
		}
		return TestResult{Passed: true}
	}
	f.run(Verified)
	last := f.agents.requests[2].Prompt
	if !strings.Contains(last, "a and b disagree") || !strings.Contains(last, "not together with other tasks") {
		t.Errorf("retry prompt:\n%s", last)
	}
	if m := f.o.Measure(nil); m.IntegrationFailed != 1 {
		t.Errorf("metrics = %+v", m)
	}
}

func TestDeferredTestsRunAtTheEndAndGetOneRepair(t *testing.T) {
	t.Parallel()
	for _, fixed := range []bool{true, false} {
		f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"],"check":"final"},{"id":"b","objective":"b","files":["b"],"check":"final","depends_on":["a"]}]}`,
			func(_ context.Context, task string, attempt int, r Request) Result {
				if task != "repair-1" {
					write(t, r.Dir, task, "BROKEN")
				} else {
					write(t, r.Dir, "a", fmt.Sprint("ok", attempt))
					if fixed {
						write(t, r.Dir, "b", "ok")
					}
				}
				return Result{}
			})
		f.o.Options.Attempts = 1
		if fixed {
			f.run(Verified)
		} else {
			f.run(Failed)
		}
		if a := f.o.task("a"); a.Tested || a.Attempts[0].Verification != "deferred" {
			t.Errorf("a claims to be tested: %+v", a)
		}
		if prompt := f.agents.prompts("repair-1")[0]; !strings.Contains(prompt, "BROKEN found in") || !strings.Contains(prompt, "probably in the work of: a, b") {
			t.Errorf("repair prompt:\n%s", prompt)
		}
		if f.o.Repairs != 1 || (f.o.VerifiedCommit == f.o.Head) != fixed {
			t.Errorf("repairs = %d, verified %q of %q", f.o.Repairs, f.o.VerifiedCommit, f.o.Head)
		}
	}
}

func TestBudgetPausesWithoutLosingWork(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"],"depends_on":["a"]}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
		write(t, r.Dir, task, task)
		usage := domain.TokenUsage{InputTokens: 60}
		if task == "b" && attempt == 1 {
			if !r.Used(usage) {
				t.Error("the agent was not stopped at the budget")
			}
			return Result{Outcome: "interrupted", Stopped: true, Usage: &usage}
		}
		return Result{Usage: &usage}
	})
	f.o.Options.Budget = 100
	f.run(Paused)
	if !strings.Contains(f.o.Reason, "the token budget is used up (120 of 100)") || statuses(f.o) != "a=integrated b=stopped" {
		t.Fatalf("%s: %s", f.o.Reason, statuses(f.o))
	}
	f.run(Paused) // Resuming alone must not spend more.
	if len(f.agents.requests) != 2 {
		t.Fatalf("%d requests", len(f.agents.requests))
	}
	f.restart()
	f.o.Options.Budget = 1000
	f.run(Verified)
	if !strings.Contains(f.agents.requests[2].Prompt, "stopped before you finished") || f.o.task("b").Tries != 0 {
		t.Errorf("task = %+v", f.o.task("b"))
	}
}

func TestUnreportedTokensPauseABudget(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"],"depends_on":["a"]}]}`, func(_ context.Context, task string, _ int, r Request) Result {
		write(t, r.Dir, task, task)
		return Result{Err: fmt.Errorf("no usage")}
	})
	f.o.Options.Budget = 100
	f.run(Paused)
	if !strings.Contains(f.o.Reason, "did not report") {
		t.Error(f.o.Reason)
	}
}

func TestUncertainWorkWaitsForAPerson(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"]}]}`, func(_ context.Context, task string, attempt int, r Request) Result {
		write(t, r.Dir, task, fmt.Sprint(task, attempt))
		if task == "a" && attempt == 1 {
			return Result{Outcome: "interrupted", Err: fmt.Errorf("the server restarted")}
		}
		return Result{}
	})
	f.run(Paused)
	if statuses(f.o) != "a=uncertain b=integrated" {
		t.Fatal(statuses(f.o))
	}
	f.restart()
	f.run(Paused)
	if len(f.agents.requests) != 2 {
		t.Fatal("an uncertain task was started again without a decision")
	}
	if err := f.o.Retry("a"); err != nil {
		t.Fatal(err)
	}
	f.run(Verified)
	for _, earlier := range f.agents.requests[:2] {
		if earlier.Dir == f.agents.requests[2].Dir {
			t.Error("the retry shares a directory with the lost agent")
		}
	}
	f.has("a", "a2")
}

func TestStoppingAndCancelling(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 2)
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(ctx context.Context, _ string, attempt int, r Request) Result {
		write(t, r.Dir, "a", "a")
		if attempt < 3 {
			started <- struct{}{}
			<-ctx.Done()
			return Result{Outcome: "interrupted", Stopped: true}
		}
		return Result{}
	})
	ctx, stop := context.WithCancel(context.Background())
	go func() { <-started; stop() }()
	if err := f.engine.Run(ctx, f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(Paused)
	f.restart()
	go func() { <-started; _ = f.store.RequestCancel(context.Background(), f.o.ID) }()
	f.run(Cancelled)
	if err := f.o.Clean(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if left := mustGit(t, f.o.Repository, "branch", "--list", "agent/*"); left != "" || strings.Contains(mustGit(t, f.o.Repository, "worktree", "list"), f.o.ID) {
		t.Errorf("left: %s", left)
	}
}

func TestAgentThatTakesTooLongIsReplacedByANewAttempt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(ctx context.Context, _ string, attempt int, r Request) Result {
		write(t, r.Dir, "a", fmt.Sprint(attempt))
		if attempt == 1 {
			<-ctx.Done()
			return Result{Outcome: "interrupted", Stopped: true}
		}
		return Result{}
	})
	f.o.AgentTimeout = 2 * time.Second
	f.run(Verified)
	f.has("a", "2")
	if second := f.agents.prompts("a")[1]; !strings.Contains(second, "ran out of time") {
		t.Errorf("prompt = %s", second)
	}
}

func TestStoppingBeforeAnythingStarted(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(_ context.Context, _ string, _ int, r Request) Result {
		write(t, r.Dir, "a", "a")
		return Result{}
	})
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := f.engine.Run(ctx, f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(Paused)
	// A checkout that was cut off: Git knows the worktree, but files are missing.
	dir := f.o.dir("a")
	if err := addWorktree(context.Background(), f.o.Repository, dir, "agent/"+filepath.Base(dir), f.o.Head); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "shared.txt")); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.run(Verified)
	f.has("shared.txt", "one\ntwo\nthree")
}

func TestBlockedAgentGetsARevisedPlanThatNeedsApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]},{"id":"b","objective":"b","files":["b"],"depends_on":["a"]},{"id":"c","objective":"c","files":["c"],"depends_on":["b"]}]}`, func(_ context.Context, task string, _ int, r Request) Result {
		switch task {
		case "plan":
			if !strings.Contains(r.Prompt, "there is no b") || !strings.Contains(r.Prompt, "- a: a") {
				t.Errorf("planning prompt:\n%s", r.Prompt)
			}
			write(t, r.Dir, "stray.txt", "a planner must not change code")
			write(t, r.Dir, planFile, `{"tasks":[{"id":"d","objective":"d instead","files":["d"],"depends_on":["a"]}]}`)
		case "b":
			write(t, r.Dir, reportFile, `{"status":"blocked","reason":"there is no b"}`)
		default:
			write(t, r.Dir, task, task)
		}
		return Result{}
	})
	f.run(AwaitingApproval)
	if got := statuses(f.o); got != "a=integrated b=superseded c=superseded d=pending" {
		t.Fatal(got)
	}
	f.run(Verified)
	f.has("d", "d")
	f.has("stray.txt", "")
}

func TestPlannerGetsOneCorrection(t *testing.T) {
	t.Parallel()
	answers := []string{`{"tasks":[{"id":"a","objective":"a","verify":["rm","-rf","/"]}]}`, `{"tasks":[{"id":"a","objective":"a"}]}`}
	f := newFixture(t, "", func(_ context.Context, _ string, attempt int, r Request) Result {
		write(t, r.Dir, planFile, answers[attempt-1])
		return Result{}
	})
	if err := f.engine.Plan(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(AwaitingApproval)
	if second := f.agents.requests[1].Prompt; !strings.Contains(second, "sets a command to run") || !strings.Contains(second, `"id":"a"`) {
		t.Error("the planner was not told what was wrong")
	}
	f = newFixture(t, "", func(context.Context, string, int, Request) Result { return Result{} })
	if err := f.engine.Plan(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(Paused)
	if len(f.agents.requests) != 2 {
		t.Errorf("%d planning attempts", len(f.agents.requests))
	}
}

func TestAssignChangesOnlyWaitingTasksToAllowedAgents(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","agent":"codex"}]}`, nil)
	if f.o.Assign("a", "other") == nil || f.o.Assign("b", "claude") == nil || f.o.Tasks[0].Agent != "codex" {
		t.Error("an impossible assignment was accepted")
	}
	if err := f.o.Assign("a", "claude"); err != nil || f.o.Tasks[0].Agent != "claude" {
		t.Errorf("agent = %s, %v", f.o.Tasks[0].Agent, err)
	}
	f.o.Tasks[0].Status = TaskIntegrated
	if f.o.Assign("a", "codex") == nil {
		t.Error("a finished task was assigned")
	}
}

func TestVerifiedWorkCanBeExtendedOnRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]}]}`, func(_ context.Context, task string, _ int, r Request) Result {
		if task == "plan" {
			write(t, r.Dir, planFile, `{"tasks":[{"id":"b","objective":"b","files":["b"],"depends_on":["a"]}]}`)
			return Result{}
		}
		write(t, r.Dir, task, task)
		return Result{}
	})
	f.run(Verified)
	first := f.o.VerifiedCommit
	f.o.Ask("also handle two customers at once")
	if err := f.engine.Plan(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(AwaitingApproval)
	f.run(Verified)
	f.has("a", "a")
	f.has("b", "b")
	if f.o.VerifiedCommit == first || len(f.agents.prompts("a")) != 1 {
		t.Error("finished work was repeated, or the new work was not verified")
	}
	if !strings.Contains(f.agents.prompts("plan")[0], "two customers") || !strings.Contains(f.agents.prompts("b")[0], "two customers") {
		t.Error("an agent was not told what the person asked for")
	}
}

func TestPlannerCanSayThatItIsImpossible(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "", func(_ context.Context, _ string, attempt int, r Request) Result {
		if attempt == 1 {
			write(t, r.Dir, planFile, `{"impossible": "there is no export function"}`)
		} else {
			write(t, r.Dir, planFile, `{"tasks":[{"id":"a","objective":"a"}]}`)
		}
		return Result{}
	})
	if err := f.engine.Plan(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(Paused)
	if len(f.agents.requests) != 1 || !strings.Contains(f.o.Reason, "no export function") {
		t.Errorf("%d requests, reason %q", len(f.agents.requests), f.o.Reason)
	}
	f.o.Revise = "write one"
	if err := f.engine.Plan(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.expect(AwaitingApproval)
}

func TestReportsWrittenByPowerShellAreRead(t *testing.T) {
	text := `{"status":"blocked","reason":"naïve"}`
	wide := "\xff\xfe"
	for _, unit := range utf16.Encode([]rune(text)) {
		wide += string([]byte{byte(unit), byte(unit >> 8)})
	}
	for name, content := range map[string]string{"UTF-8": text, "marked UTF-8": "\xef\xbb\xbf" + text, "UTF-16": wide} {
		dir := t.TempDir()
		write(t, dir, reportFile, content)
		if r, err := readReport(dir); err != nil || r.Status != "blocked" || r.Reason != "naïve" {
			t.Errorf("%s: report = %+v, %v", name, r, err)
		}
	}
	if _, err := readReport(t.TempDir()); err == nil {
		t.Error("a missing report was not noticed")
	}
}

func TestHugeAnswerIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, planFile, strings.Repeat("x", maxAnswerBytes+1))
	if _, err := takeAnswer(dir, planFile); err == nil {
		t.Error("a huge answer was accepted")
	}
}

func TestLinkedAnswerIsNotFollowed(t *testing.T) {
	t.Parallel()
	dir, secret := t.TempDir(), filepath.Join(t.TempDir(), "secret")
	write(t, filepath.Dir(secret), "secret", `{"status":"done","summary":"secret"}`)
	if err := os.Symlink(secret, filepath.Join(dir, reportFile)); err != nil {
		t.Skip("links are not available:", err)
	}
	if got, _ := readReport(dir); got.Status != "" || got.Summary != "" {
		t.Errorf("a link was followed: %+v", got)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Error("the linked file was removed")
	}
}

// Each case is a saved state from which a killed process must recover. The
// agent's work was already done and paid for, so it must not run again.
func TestRecoveryAfterACrashDoesNotRepeatWork(t *testing.T) {
	t.Parallel()
	for _, moment := range []string{"agent ended", "changes staged", "ready", "branch moved"} {
		t.Run(moment, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, `{"tasks":[{"id":"a","objective":"a","files":["a"]}]}`, func(_ context.Context, _ string, _ int, r Request) Result {
				write(t, r.Dir, "a", "a")
				return Result{}
			})
			ctx := context.Background()
			o := f.o
			o.Status = Running
			task := o.Tasks[0]
			dir := o.dir("a")
			for _, w := range [][2]string{{filepath.Join(o.Worktrees, o.ID), o.Branch()}, {dir, "agent/" + filepath.Base(dir)}} {
				if err := addWorktree(ctx, o.Repository, w[0], w[1], o.Head); err != nil {
					t.Fatal(err)
				}
			}
			usage := domain.TokenUsage{InputTokens: 5}
			task.Status = TaskRunning
			task.Attempts = []Attempt{{TaskID: "task_1", Agent: "codex", Outcome: "completed", Usage: &usage, StartedAt: time.Now(), Verification: "not_run", Integration: "not_run"}}
			a := &task.Attempts[0]
			write(t, dir, "a", "a")
			if moment != "agent ended" {
				mustGit(t, dir, "add", "-A")
				a.Staged = true
				write(t, dir, "artifact.tmp", "left by interrupted tests")
			}
			if moment == "ready" || moment == "branch moved" {
				mustGit(t, dir, "commit", "-qm", "a")
				task.Commit, task.Tested, task.Status = mustGit(t, dir, "rev-parse", "HEAD"), true, TaskReady
			}
			if moment == "branch moved" {
				mustGit(t, filepath.Join(o.Worktrees, o.ID), "merge", "-q", "--ff-only", task.Commit)
			}
			if err := f.store.Save(ctx, o); err != nil {
				t.Fatal(err)
			}
			f.restart()
			f.run(Verified)
			f.has("a", "a")
			f.has("artifact.tmp", "")
			if len(f.agents.requests) != 0 {
				t.Error("the agent ran again")
			}
		})
	}
}

func TestOutsideChangeToTheIntegrationBranchIsNotTrusted(t *testing.T) {
	t.Parallel()
	f := newFixture(t, `{"tasks":[{"id":"a","objective":"a"}]}`, func(_ context.Context, _ string, _ int, r Request) Result {
		write(t, r.Dir, "a", "a")
		main := filepath.Join(filepath.Dir(r.Dir), "obj_test")
		mustGit(t, main, "commit", "-q", "--allow-empty", "-m", "by an agent that left its directory")
		return Result{}
	})
	f.run(Failed)
	if !strings.Contains(f.o.Tasks[0].Error, "changed outside") {
		t.Error(f.o.Tasks[0].Error)
	}
	if err := f.engine.Run(context.Background(), f.o); err == nil {
		t.Error("a changed branch was used")
	}
}

func TestServerThatIsDownPausesInsteadOfFailing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, apiAndUI, func(context.Context, string, int, Request) Result {
		return Result{Outcome: "not_started", Err: fmt.Errorf("%w: refused", ErrNoServer)}
	})
	f.run(Paused)
	if got := statuses(f.o); got != "api=stopped ui=stopped docs=pending" {
		t.Error(got)
	}
}
