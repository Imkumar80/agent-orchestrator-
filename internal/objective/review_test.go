package objective

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const onePlan = `{"tasks":[{"id":"api","objective":"add the shop","description":"sell items","acceptance":["stock never goes below zero"],"files":["api/"]}]}`

const defect = `{"complete":true,"checked":["api/x"],"findings":[{"kind":"defect","category":"correctness","severity":"High","confidence":0.9,"file":"api/x","line":"2",
 "quote":"sell without checking","description":"stock can go below zero","evidence":"nothing checks it","reproduction":"sell twice","criterion":"stock never goes below zero","suggested_verification":"a test with two sales"}]}`

// reviewed runs one task and answers each review with the next of answers.
func reviewed(t *testing.T, reviews int, answers ...string) *fixture {
	f := newFixture(t, onePlan, func(_ context.Context, task string, attempt int, r Request) Result {
		switch {
		case task == "review":
			if answer := answers[attempt-1]; answer != "" {
				write(t, r.Dir, reviewFile, answer)
			}
		case strings.HasPrefix(task, "fix"):
			write(t, r.Dir, "api/x", "one\ncheck, then sell\n")
			write(t, r.Dir, reportFile, `{"status":"done","summary":"fixed"}`)
		default:
			write(t, r.Dir, "api/x", "one\nsell   without checking\n")
			write(t, r.Dir, reportFile, `{"status":"done","summary":"I am sure that this is perfect"}`)
		}
		return Result{}
	})
	f.o.Options.Reviews = reviews
	return f
}

func (f *fixture) outcome(round int, want ReviewOutcome) *Review {
	f.t.Helper()
	saved, err := f.store.Load(context.Background(), f.o.ID)
	if err != nil || len(saved.Reviews) < round {
		f.t.Fatalf("%d reviews, %v\n%s", len(saved.Reviews), err, f.history())
	}
	r := saved.Reviews[round-1]
	if r.Outcome != want {
		f.t.Fatalf("review %d = %s (%s), want %s\n%s", round, r.Outcome, r.Reason, want, f.history())
	}
	return r
}

func TestReviewRunsOnlyWhenEnabledAndAfterTheTests(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 0)
	f.run(Verified)
	if len(f.o.Reviews) != 0 || len(f.agents.prompts("review")) != 0 {
		t.Error("a review ran without being asked for")
	}

	f = reviewed(t, 1, defect)
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		if task == "review" && (f.tests == 0 || f.o.VerifiedCommit != f.o.Head) {
			t.Error("the review started before the work was verified")
		}
		return act(ctx, task, attempt, r)
	}
	f.run(Verified)
	prompt := f.agents.prompts("review")[0]
	for _, want := range []string{"Independently inspect this implementation", "the whole goal", "stock never goes below zero", "+sell   without checking", "`check` on exactly this code"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the reviewer was not told %q", want)
		}
	}
	if strings.Contains(prompt, "perfect") {
		t.Error("the reviewer was told what the coding agent thinks of its work")
	}
	r := f.outcome(1, ReviewFindings)
	got := r.Findings[0]
	task := f.o.Tasks[0]
	if got.ID != "F1" || got.Kind != KindDefect || got.Severity != "high" || got.Confidence != "high" || got.Line != 2 || got.Review != r.Attempt.TaskID ||
		got.Task != "api" || got.Attempt != task.Attempts[0].TaskID || r.Commit != f.o.Head || got.Note != "" {
		t.Errorf("finding = %+v", got)
	}
	if usage, _ := f.o.Usage(); usage.Total() != 200 || f.o.Measure(nil).ReviewTokens != 100 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestReviewWithoutAUsableResultIsNeverAPass(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer string
		result Result
		want   ReviewOutcome
	}{
		"no answer":       {want: ReviewInconclusive},
		"not JSON":        {answer: "looks good to me", want: ReviewInconclusive},
		"empty":           {answer: `{}`, want: ReviewInconclusive},
		"not complete":    {answer: `{"complete":false,"reason":"too large"}`, want: ReviewInconclusive},
		"agent failed":    {result: Result{Outcome: "failed", Err: errors.New("quota")}, want: ReviewFailed},
		"stopped":         {result: Result{Outcome: "interrupted", Stopped: true}, want: ReviewFailed},
		"failed, saved":   {answer: `{"complete":true}`, result: Result{Outcome: "failed", Err: errors.New("quota")}, want: ReviewInconclusive},
		"stopped, saved":  {answer: `{"complete":true}`, result: Result{Outcome: "interrupted", Stopped: true}, want: ReviewInconclusive},
		"half written":    {answer: `{"complete":true,"find`, result: Result{Outcome: "interrupted", Stopped: true}, want: ReviewInconclusive},
		"unknown":         {result: Result{Outcome: "unknown", Err: errors.New("lost")}, want: ReviewUnknown},
		"server restart":  {result: Result{Outcome: "interrupted"}, want: ReviewUnknown},
		"no server":       {result: Result{Outcome: "not_started", Err: ErrNoServer}, want: ReviewNotRun},
		"only a remark":   {answer: `{"complete":true,"findings":[{"severity":"info","description":"rename it"}]}`, want: ReviewPassed},
		"nothing to find": {answer: `{"complete":true,"findings":[]}`, want: ReviewPassed},
	} {
		t.Run(name, func(t *testing.T) {
			f := reviewed(t, 1, c.answer)
			act := f.agents.act
			f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
				result := act(ctx, task, attempt, r)
				if task == "review" {
					return c.result
				}
				return result
			}
			f.run(Verified) // The work itself did pass its tests.
			f.outcome(1, c.want)
			if says := strings.Contains(f.o.ReviewState(), "NOT reviewed"); says == (c.want == ReviewPassed) {
				t.Errorf("state = %q", f.o.ReviewState())
			}
		})
	}
}

func TestClaimsThatTheCodeDoesNotSupportAreOnlyConcerns(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, `{"complete":true,"findings":[
	 {"kind":"defect","severity":"critical","file":"api/x","quote":"os.RemoveAll(everything)","description":"invented code","evidence":"e"},
	 {"kind":"defect","severity":"high","file":"api/none","quote":"sell without checking","description":"invented file","evidence":"e"},
	 {"kind":"defect","severity":"high","file":"../../etc/passwd","quote":"sell without checking","description":"outside","evidence":"e"},
	 {"kind":"defect","severity":"huge","file":"api/x","line":999,"quote":"sell without checking","description":"no evidence"},
	 {"kind":"defect","severity":"low","description":""}]}`)
	f.run(Verified)
	found := f.outcome(1, ReviewFindings).Findings
	if len(found) != 4 {
		t.Fatalf("%d findings", len(found))
	}
	for _, got := range found {
		if got.Kind != KindConcern || got.Note == "" {
			t.Errorf("%s: %+v", got.Description, got)
		}
	}
	if found[3].Severity != "unspecified" || found[3].Line != 0 {
		t.Errorf("severity and line = %+v", found[3])
	}
	if _, err := f.o.Fix(nil, ""); err == nil {
		t.Error("unconfirmed findings were fixed without being named")
	}
}

func TestReviewerCannotChangeTheProject(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, `{"complete":true}`)
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		if task == "review" {
			write(t, r.Dir, "api/x", "changed by the reviewer")
			mustGit(t, r.Dir, "-c", "user.name=r", "-c", "user.email=r@example.invalid", "commit", "-qam", "sneaky")
			mustGit(t, r.Dir, "branch", "-f", f.o.Branch(), "HEAD")
			if remotes := mustGit(t, r.Dir, "remote"); remotes != "" {
				t.Errorf("the copy can push to %s", remotes)
			}
		}
		return act(ctx, task, attempt, r)
	}
	f.run(Verified)
	r := f.outcome(1, ReviewPassed)
	if !slices.Equal(r.Strayed, []string{"api/x"}) {
		t.Errorf("reported changes = %v", r.Strayed)
	}
	f.has("api/x", "one\nsell   without checking")
	if head := mustGit(t, f.o.Repository, "rev-parse", f.o.Branch()); head != f.o.VerifiedCommit {
		t.Error("the reviewer moved the branch")
	}
	if _, err := os.Stat(r.dir(f.o)); !os.IsNotExist(err) {
		t.Errorf("the copy was not removed: %v", err)
	}

	// An agent without a sandbox could still write to the project's worktree.
	f = reviewed(t, 1, `{"complete":true}`)
	act2 := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		if task == "review" {
			write(t, filepath.Join(f.o.Worktrees, f.o.ID), "api/x", "tampered")
		}
		return act2(ctx, task, attempt, r)
	}
	f.run(Verified)
	if r := f.outcome(1, ReviewFailed); !strings.Contains(r.Reason, "changed during the review") {
		t.Errorf("reason = %q", r.Reason)
	}
}

func TestFindingsAreFixedTestedAndReviewedAgain(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 2, defect, `{"complete":true}`)
	f.run(Verified)
	first := f.o.Head
	if _, err := f.o.Fix([]string{"F9"}, ""); err == nil {
		t.Error("a finding that does not exist was accepted")
	}
	fix, err := f.o.Fix(nil, "")
	if err != nil || fix.Agent != "codex" || !slices.Equal(fix.Fixes, []string{"F1"}) {
		t.Fatalf("fix = %+v, %v", fix, err)
	}
	tests := f.tests
	f.run(Verified)
	if f.tests == tests || f.o.Head == first || f.o.VerifiedCommit != f.o.Head {
		t.Error("the fix was not tested")
	}
	if prompt := f.agents.prompts("fix-1")[0]; !strings.Contains(prompt, "stock can go below zero") || !strings.Contains(prompt, "a test with two sales") {
		t.Error("the fixing agent was not given the finding")
	}
	saved := f.outcome(1, ReviewFindings).Findings[0]
	if saved.Status != FindingAddressed || saved.Fix != fix.ID {
		t.Errorf("finding = %+v", saved)
	}
	second := f.outcome(2, ReviewPassed)
	if second.Commit != f.o.Head || second.Attempt.TaskID == f.o.Reviews[0].Attempt.TaskID {
		t.Error("the second review was not a fresh one of the new work")
	}
	if _, err := f.o.Fix([]string{"F1"}, ""); err == nil {
		t.Error("a settled finding was fixed again")
	}
}

func TestAutomaticReviewsAndFixesAreBounded(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.run(Verified)
	if _, err := f.o.Fix(nil, "claude"); err != nil {
		t.Fatal(err)
	}
	f.run(Verified)
	if len(f.o.Reviews) != 1 || f.o.ReviewState() != "NOT reviewed since the last change" {
		t.Errorf("%d reviews, %q", len(f.o.Reviews), f.o.ReviewState())
	}
	for i := range maxFixes - 1 {
		f.o.Tasks = append(f.o.Tasks, &Task{PlannedTask: PlannedTask{ID: strings.Repeat("y", i+1)}, Status: TaskIntegrated, Fixes: []string{"F1"}})
	}
	f.o.Reviews[0].Findings[0].Status = FindingOpen
	if _, err := f.o.Fix(nil, ""); err == nil {
		t.Error("there is no limit to rounds of fixes")
	}
}

func TestFixThatFailsLeavesTheVerifiedWork(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 2, defect)
	f.run(Verified)
	head := f.o.Head
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		if strings.HasPrefix(task, "fix") {
			write(t, r.Dir, reportFile, `{"status":"blocked","reason":"the finding is wrong"}`)
			return Result{}
		}
		return act(ctx, task, attempt, r)
	}
	if _, err := f.o.Fix(nil, ""); err != nil {
		t.Fatal(err)
	}
	f.run(Verified)
	got := f.o.Finding("f1")
	if f.o.Head != head || got.Status != FindingOpen || !strings.Contains(got.Answer, "the finding is wrong") || len(f.o.Reviews) != 1 {
		t.Errorf("finding = %+v, %d reviews", got, len(f.o.Reviews))
	}
	if err := f.o.Dismiss("F1", "it is wrong"); err != nil || got.Status != FindingDismissed {
		t.Errorf("dismiss: %v, %+v", err, got)
	}
}

func TestCancelledFixLeavesTheVerifiedWork(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.run(Verified)
	head := f.o.Head
	f.agents.act = func(ctx context.Context, _ string, _ int, r Request) Result {
		write(t, r.Dir, "api/x", "half a fix")
		_ = f.store.RequestCancel(context.Background(), f.o.ID)
		<-ctx.Done()
		return Result{Outcome: "interrupted", Stopped: true}
	}
	if _, err := f.o.Fix(nil, ""); err != nil {
		t.Fatal(err)
	}
	f.run(Verified)
	if f.o.Head != head || f.o.VerifiedCommit != head || f.o.Finding("F1").Status != FindingOpen {
		t.Errorf("head %s, finding %+v", f.o.Head, f.o.Finding("F1"))
	}
	if _, err := f.o.Fix(nil, ""); err != nil { // It can be tried again.
		t.Error(err)
	}
}

func TestBudgetAppliesToReviews(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1)
	f.o.Options.Budget = 100 // The task alone uses it up.
	f.run(Verified)
	if r := f.outcome(1, ReviewNotRun); !strings.Contains(r.Reason, "budget is used up") {
		t.Errorf("reason = %q", r.Reason)
	}
	if len(f.agents.prompts("review")) != 0 {
		t.Error("tokens were spent after the budget was used up")
	}

	f = reviewed(t, 1, `{"complete":true}`)
	f.o.Options.Budget = 150
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		result := act(ctx, task, attempt, r)
		if task == "review" {
			if !r.Used(domain.TokenUsage{InputTokens: 60, Estimated: true}) {
				t.Error("the running reviewer was not stopped at the budget")
			}
			return Result{Outcome: "interrupted", Stopped: true}
		}
		return result
	}
	f.run(Verified)
	if r := f.outcome(1, ReviewInconclusive); !strings.Contains(r.Reason, "the token budget is used up (estimated 160 of 150)") {
		t.Errorf("reason = %q", r.Reason)
	}
}

func TestReviewIsStoppedBeforeARequestThatDoesNotFit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		next int64
		stop bool
	}{{0, false}, {40, false}, {41, true}} {
		f := reviewed(t, 1, defect)
		f.o.Options.Budget = 200 // The task uses 100 and the review 60 so far.
		act := f.agents.act
		f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
			result := act(ctx, task, attempt, r)
			usage := domain.TokenUsage{InputTokens: 60, Estimated: true, NextRequestTokens: c.next}
			if task != "review" {
				if r.Used(domain.TokenUsage{InputTokens: 60, NextRequestTokens: 1000}) {
					t.Error("a coding agent was stopped before the budget was used up")
				}
			} else if stop := r.Used(usage); stop != c.stop {
				t.Errorf("next request of %d: stopped = %t", c.next, stop)
			} else if stop {
				return Result{Outcome: "interrupted", Stopped: true, Usage: &usage}
			}
			return result
		}
		f.run(Verified)
		if !c.stop {
			f.outcome(1, ReviewFindings)
			continue
		}
		r := f.outcome(1, ReviewInconclusive)
		if len(r.Findings) != 1 || !strings.Contains(r.Reason, "would pass the token budget (estimated 160 of 200 used)") {
			t.Errorf("%d findings, %q", len(r.Findings), r.Reason)
		}
		if _, known := f.o.Usage(); known {
			t.Error("an estimate counts as reported by the agent")
		}
	}
}

func TestFindingsAreSavedWhileTheReviewerWorks(t *testing.T) {
	t.Parallel()
	const second = `{"kind":"concern","severity":"low","description":"a second thing"}`
	f := reviewed(t, 1, "")
	f.engine.Poll = 5 * time.Millisecond
	saved := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			o, err := f.store.Load(context.Background(), f.o.ID)
			if err == nil && len(o.Reviews) == 1 && len(o.Reviews[0].Findings) == want {
				if o.Reviews[0].Outcome != "" {
					t.Errorf("a running review is %s", o.Reviews[0].Outcome)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d findings were not saved: %v", want, err)
			}
		}
	}
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		if task != "review" {
			return act(ctx, task, attempt, r)
		}
		partial := strings.Replace(defect, `"complete":true`, `"complete":false,"reason":"api/y was not opened"`, 1)
		write(t, r.Dir, reviewFile, partial)
		saved(1)
		write(t, r.Dir, reviewFile, strings.TrimSuffix(partial, "]}")+","+second+"]}")
		saved(2)
		write(t, r.Dir, reviewFile, partial[:100]) // Stopped in the middle of writing.
		return Result{Outcome: "unknown", Err: errors.New("lost")}
	}
	f.run(Verified)
	r := f.outcome(1, ReviewUnknown)
	if len(r.Findings) != 2 || r.Findings[0].ID != "F1" || r.Findings[0].Kind != KindDefect || r.Findings[1].ID != "F2" || r.Answer == "" {
		t.Errorf("kept %d findings, answer %q", len(r.Findings), r.Answer)
	}
	if _, err := os.Stat(filepath.Join(r.dir(f.o), reviewFile)); err != nil {
		t.Errorf("the file of a reviewer that may still work was removed: %v", err)
	}
	if state := f.o.ReviewState(); !strings.Contains(state, "NOT reviewed") || !strings.Contains(state, "2 finding(s) were kept") {
		t.Errorf("state = %q", state)
	}
}

func TestStoppingDoesNotSpoilTheCheckOfAFinding(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.engine.Poll = time.Millisecond
	f.run(Verified)
	r, checked := f.o.Reviews[0], 0
	if err := os.MkdirAll(r.dir(f.o), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, r.dir(f.o), reviewFile, defect)
	for i := range 40 {
		r.Findings = nil
		stop := f.engine.saveAnswers(context.Background(), r)
		time.Sleep(time.Duration(i) * time.Millisecond)
		stop()
		if len(r.Findings) > 0 {
			if checked++; r.Findings[0].Kind != KindDefect {
				t.Fatalf("finding = %+v", r.Findings[0])
			}
		}
	}
	if checked == 0 {
		t.Error("nothing was checked")
	}
}

func TestStoppedReviewStillNoticesChangedWork(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, `{"complete":true}`)
	act := f.agents.act
	f.agents.act = func(ctx context.Context, task string, attempt int, r Request) Result {
		act(ctx, task, attempt, r)
		if task != "review" {
			return Result{}
		}
		write(t, filepath.Join(f.o.Worktrees, f.o.ID), "api/x", "tampered")
		return Result{Outcome: "interrupted", Stopped: true}
	}
	f.run(Verified)
	if r := f.outcome(1, ReviewFailed); !strings.Contains(r.Reason, "changed during the review") {
		t.Errorf("reason = %q", r.Reason)
	}
}

// The fixed part of the prompt must not tell the reviewer which kind of defect to
// expect. Change this copy only after checking that.
func TestReviewInstructionsGiveNoHints(t *testing.T) {
	t.Parallel()
	o := &Objective{Description: "OBJECTIVE", Repository: t.TempDir(), Base: "HEAD", Head: "HEAD",
		Tasks: []*Task{{Status: TaskIntegrated, PlannedTask: PlannedTask{ID: "a", Objective: "TASK", Acceptance: []string{"CRITERION"}}}}}
	mustGit(t, o.Repository, "init", "-q")
	mustGit(t, o.Repository, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "seed")
	got, err := o.reviewPrompt(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/review_prompt.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("the instructions changed:\n%s", got)
	}
}

func TestAReviewAloneNeedsOnlyTheReviewer(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.o.Reviewer = "gemini"
	all := []domain.AgentProvider{"codex", "claude", "gemini"}
	if got := f.o.AgentsNeeded(); !slices.Equal(got, all) {
		t.Errorf("before the work: %v", got)
	}
	f.run(Verified)
	f.o.ReviewAsked = true
	if got := f.o.AgentsNeeded(); !slices.Equal(got, all[2:]) {
		t.Errorf("for a review: %v", got)
	}
	if _, err := f.o.Fix(nil, ""); err != nil {
		t.Fatal(err)
	}
	if got := f.o.AgentsNeeded(); !slices.Equal(got, all) {
		t.Errorf("for a fix: %v", got)
	}
	f.o.SkipReview("test")
	f.o.Ask("something else")
	if got := f.o.AgentsNeeded(); !slices.Equal(got, all) {
		t.Errorf("for a new plan: %v", got)
	}
}

func TestReviewSurvivesARestart(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.run(Verified)
	// As if the coordinator had died while the reviewer worked: the review is
	// open, and the server knows how its session ended.
	r := f.o.Reviews[0]
	dir := r.dir(f.o)
	mustGit(t, f.o.Worktrees, "clone", "-q", f.o.Repository, dir)
	mustGit(t, dir, "checkout", "-q", r.Commit)
	write(t, dir, reviewFile, defect)
	r.Outcome, r.Findings, r.Attempt.Outcome, r.Attempt.EndedAt = "", nil, "", nil
	f.o.Status = Reviewing
	if err := f.store.Save(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.run(Verified)
	f.outcome(1, ReviewFindings)
	if n := len(f.agents.prompts("review")); n != 1 || len(f.o.Reviews) != 1 {
		t.Errorf("%d reviewers were started for %d reviews", n, len(f.o.Reviews))
	}

	// A server that restarted does not know what the reviewer found.
	r = f.o.Reviews[0]
	r.Outcome, r.Findings, r.Attempt.Outcome = "", nil, ""
	f.agents.sessions[r.Attempt.TaskID] = Result{Outcome: "interrupted"}
	f.o.Status = Reviewing
	if err := f.store.Save(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.run(Verified)
	f.outcome(1, ReviewUnknown)
}

func TestStoppingAndCancellingAReview(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		f := reviewed(t, 1, "", `{"complete":true}`)
		ctx, stop := context.WithCancel(context.Background())
		act := f.agents.act
		f.agents.act = func(work context.Context, task string, attempt int, r Request) Result {
			if task == "review" && attempt == 1 {
				if cancelled {
					_ = f.store.RequestCancel(context.Background(), f.o.ID)
				} else {
					stop()
				}
				<-work.Done()
				return Result{Outcome: "interrupted", Stopped: true}
			}
			return act(work, task, attempt, r)
		}
		if err := f.engine.Run(ctx, f.o); err != nil {
			t.Fatal(err)
		}
		stop()
		f.outcome(1, ReviewFailed)
		if cancelled {
			f.expect(Verified) // The work was finished before.
			continue
		}
		f.expect(Paused)
		if !f.o.OnlyReviewLeft() {
			t.Error("only the review should be left")
		}
		f.restart()
		f.run(Verified)
		f.outcome(2, ReviewPassed)
	}
}
