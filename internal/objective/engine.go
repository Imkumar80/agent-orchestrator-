package objective

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

// Agents runs one agent session. It is the only way the engine reaches an agent.
type Agents interface {
	// Run starts the session and waits for it. Repeating a request with the same
	// TaskID must return to the same session instead of starting another one.
	Run(ctx context.Context, request Request) Result
	// Continues reports whether the agent can continue an ended conversation.
	Continues(name domain.AgentProvider) bool
}

// Request is one agent execution.
type Request struct {
	TaskID    domain.TaskID
	Agent     domain.AgentProvider
	Dir       string
	Prompt    string
	Continue  domain.SessionID
	CreatedAt time.Time
	// Started is called once the session exists.
	Started func(domain.SessionID)
	// Used is called with the usage so far; true means the agent must be stopped.
	Used func(domain.TokenUsage) bool
	// Seen is called with what the agent did, such as commands it ran.
	Seen func(kind, text string)
}

// Result is how an execution ended.
type Result struct {
	SessionID domain.SessionID
	// Outcome is the final session status, "not_started", or "unknown" when the
	// agent may still be running.
	Outcome  string
	Usage    *domain.TokenUsage
	Refusals int
	// Stopped means that this program stopped the agent: ctx ended or Used said so.
	Stopped bool
	Err     error
	// TimedOut is set by the engine: the stop came from the time limit.
	TimedOut bool
}

// TestResult is the result of a test command. Err means that it did not finish,
// which says nothing about the code.
type TestResult struct {
	Passed bool
	Output string
	Err    error
}

// Engine drives one objective. Its caller must hold the objective's lock.
type Engine struct {
	Store  *Store
	Agents Agents
	Test   func(ctx context.Context, dir string, command []string, timeout time.Duration) TestResult
	Log    func(Event) // Called with one event at a time.
	Poll   time.Duration

	o  *Objective
	mu sync.Mutex // Guards o and the fields below.
	// live is the usage of running sessions, which is not in o yet.
	live    map[domain.TaskID]domain.TokenUsage
	hold    string // Why no more work may start.
	budget  bool   // hold is about the budget, so running agents stop too.
	fatal   error
	trees   sync.Mutex    // One worktree command at a time.
	gate    chan struct{} // One test or integration at a time.
	stopAll context.CancelCauseFunc
}

// ErrNoServer means that a request never reached the server, so nothing started.
var ErrNoServer = errors.New("no server")

var errCancelled = errors.New("cancelled")

// change applies one state change and saves it with the events that describe it.
func (e *Engine) change(events []Event, apply func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if apply != nil {
		apply()
	}
	for i := range events {
		events[i].Time = time.Now().UTC()
		if events[i].Kind == "" {
			events[i].Kind = KindState
		}
		events[i].Message = redact.Error(events[i].Message)
	}
	if err := e.Store.Save(context.Background(), e.o, events...); err != nil && e.fatal == nil {
		// Work that cannot be recorded must not go on.
		e.fatal = err
		if e.stopAll != nil {
			e.stopAll(err)
		}
	}
	if e.Log != nil {
		for _, event := range events {
			e.Log(event)
		}
	}
}

func say(task, format string, args ...any) []Event {
	return []Event{{Task: task, Message: fmt.Sprintf(format, args...)}}
}

func (o *Objective) dir(name string) string { return filepath.Join(o.Worktrees, o.ID+"-"+name) }

func (t *Task) worktree() string {
	if t.Generation > 0 {
		return fmt.Sprintf("%s.%d", t.ID, t.Generation)
	}
	return t.ID
}

func (t *Task) unfinished() bool {
	return !slices.Contains([]TaskStatus{TaskIntegrated, TaskFailed, TaskBlocked, TaskSuperseded}, t.Status)
}

func (o *Objective) command(t *Task) []string {
	if len(t.Verify) > 0 {
		return t.Verify
	}
	return o.Test
}

// after reports whether t needs other to be finished first, directly or not.
func (o *Objective) after(t *Task, other string) bool {
	return slices.ContainsFunc(t.DependsOn, func(id string) bool {
		d := o.task(id)
		return id == other || d != nil && o.after(d, other)
	})
}

// testable reports whether failing tests would be this task's fault. They are
// not when an unrelated task left them to be fixed later.
func (o *Objective) testable(t *Task) bool {
	if len(t.Verify) > 0 {
		return true
	}
	return t.Check == CheckTests && !slices.ContainsFunc(o.Tasks, func(other *Task) bool {
		return other.Status == TaskIntegrated && other.Check == CheckFinal && !o.after(t, other.ID)
	})
}

// Run works on an approved objective until it is verified or needs a person. The
// state after it returns says which; an error means that it could not work at all.
func (e *Engine) Run(ctx context.Context, o *Objective) error {
	ctx, finish := e.begin(ctx, o)
	defer finish()
	if err := e.recover(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	e.change(nil, func() { o.Status, o.Reason = Running, "" })
	for {
		e.schedule(ctx)
		if again, err := e.conclude(ctx); err != nil || !again {
			return err
		}
	}
}

func (e *Engine) begin(ctx context.Context, o *Objective) (context.Context, func()) {
	e.o, e.live, e.gate = o, map[domain.TaskID]domain.TokenUsage{}, make(chan struct{}, 1)
	e.hold, e.budget, e.fatal = "", false, nil
	if o.Project == "" {
		o.Project = Project(ctx, o.Repository)
	}
	if e.Poll == 0 {
		e.Poll = time.Second
	}
	ctx, e.stopAll = context.WithCancelCause(ctx)
	started, done := time.Now(), make(chan struct{})
	watch := time.NewTicker(e.Poll)
	go func() {
		defer close(done)
		for {
			select {
			case <-watch.C:
				if e.Store.cancelRequested(ctx, o.ID) {
					e.stopAll(errCancelled)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return ctx, func() {
		watch.Stop()
		e.stopAll(nil)
		<-done
		e.change(nil, func() { o.Worked += time.Since(started) })
	}
}

// recover brings the state in line with what an interrupted process left behind.
func (e *Engine) recover(ctx context.Context) error {
	o := e.o
	main := filepath.Join(o.Worktrees, o.ID)
	if err := addWorktree(ctx, o.Repository, main, o.Branch(), o.Head); err != nil {
		return err
	}
	// Only tests write here, and an interrupted checkout would look like deletions.
	if _, err := git(ctx, main, "reset", "-q", "--hard"); err != nil {
		return err
	}
	if err := dropUnstaged(ctx, main); err != nil {
		return err
	}
	head, err := git(ctx, o.Repository, "rev-parse", "--verify", "refs/heads/"+o.Branch())
	if err != nil {
		return err
	}
	if head != o.Head {
		// The process ended between integrating a task and recording that.
		i := slices.IndexFunc(o.Tasks, func(t *Task) bool { return t.Status == TaskReady && t.Commit == head })
		if i < 0 {
			return fmt.Errorf("%s was changed outside the orchestrator: it is at %.12s instead of %.12s", o.Branch(), head, o.Head)
		}
		e.integrated(ctx, o.Tasks[i])
	}
	for _, t := range o.Tasks {
		if t.Status == TaskRunning || t.Status == TaskReady {
			e.change(say(t.ID, "continuing after an interruption"), func() { t.Status = TaskStopped })
		}
	}
	return nil
}

// schedule runs every task that can run now, until none is left.
func (e *Engine) schedule(ctx context.Context) {
	done := make(chan struct{})
	running := 0
	for {
		for _, t := range e.startable(ctx) {
			running++
			go func() {
				e.work(ctx, t)
				done <- struct{}{}
			}()
		}
		if running == 0 {
			return
		}
		<-done
		running--
	}
}

func (e *Engine) startable(ctx context.Context) []*Task {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil || e.fatal != nil || e.o.Revise != "" || e.hold != "" || e.overBudget() {
		return nil
	}
	var active, start []*Task
	for _, t := range e.o.Tasks {
		if t.Status == TaskRunning || t.Status == TaskReady {
			active = append(active, t)
		}
	}
	for _, t := range e.o.Tasks {
		if len(active) >= e.o.Options.Parallel {
			break
		}
		if t.Status != TaskPending && t.Status != TaskStopped {
			continue
		}
		if slices.ContainsFunc(t.DependsOn, func(id string) bool { d := e.o.task(id); return d == nil || d.Status != TaskIntegrated }) {
			continue
		}
		// Tasks that may change the same file take turns.
		if slices.ContainsFunc(active, func(other *Task) bool { return overlap(t, other) }) {
			continue
		}
		t.Status = TaskRunning
		active, start = append(active, t), append(start, t)
	}
	return start
}

// spent is the usage of all attempts, including those that are running.
func (e *Engine) spent() (domain.TokenUsage, bool) {
	total, known := e.o.Usage()
	for _, usage := range e.live {
		total = total.Add(usage)
	}
	return total, known
}

// reserve ends the budget early if a request of the expected size does not fit.
// Reviews use it, because what they found is saved as they work. It must be
// called with e.mu held.
func (e *Engine) reserve(next int64) {
	total, _ := e.spent()
	if limit := e.o.Options.Budget; limit > 0 && next > 0 && total.Total()+next > limit {
		e.budget, e.hold = true, fmt.Sprintf("its next request of about %d tokens would pass the token budget (%s of %d used)", next, total.TotalText(), limit)
	}
}

// overBudget must be called with e.mu held.
func (e *Engine) overBudget() bool {
	if e.budget || e.o.Options.Budget == 0 {
		return e.budget
	}
	total, known := e.spent()
	if total.Total() >= e.o.Options.Budget {
		e.budget, e.hold = true, fmt.Sprintf("the token budget is used up (%s of %d); resume with a higher --budget", total.TotalText(), e.o.Options.Budget)
	} else if !known {
		e.budget, e.hold = true, "an agent did not report its total tokens, so the budget cannot be enforced; resume with --budget 0 to go on without one"
	}
	return e.budget
}

// work takes one task through its attempts.
func (e *Engine) work(ctx context.Context, t *Task) {
	dir := e.o.dir(t.worktree())
	e.trees.Lock()
	e.mu.Lock()
	head := e.o.Head
	e.mu.Unlock()
	err := addWorktree(ctx, e.o.Repository, dir, "agent/"+filepath.Base(dir), head)
	e.trees.Unlock()
	if err == nil && len(t.Attempts) == 0 {
		_, err = git(ctx, dir, "reset", "-q", "--hard") // In case creating it was interrupted.
	}
	for again := err == nil; again; {
		again, err = e.attempt(ctx, t, dir)
	}
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		// The attempt stays open, so resuming picks it up where it was.
		e.change(say(t.ID, "stopped; its work is kept"), func() { t.Status = TaskStopped })
		return
	}
	e.fail(t, err.Error())
}

func (e *Engine) fail(t *Task, reason string) {
	events := say(t.ID, "FAILED: %s", reason)
	e.change(events, func() {
		t.Status, t.Error = TaskFailed, redact.Error(reason)
		if n := len(t.Attempts); n > 0 && t.Attempts[n-1].EndedAt == nil {
			t.Attempts[n-1].close(t.Error)
		}
		for _, other := range e.o.Tasks {
			if other.unfinished() && e.o.after(other, t.ID) {
				other.Status, other.Error = TaskBlocked, "it needs "+t.ID+", which failed"
			}
		}
		e.o.settle(t, FindingOpen, t.ID+" did not fix it: "+t.Error)
	})
}

func (a *Attempt) close(reason string) {
	now := time.Now().UTC()
	a.EndedAt, a.Reason = &now, reason
}

// attempt runs or continues one attempt. It reports whether to try again; an
// error fails the task.
func (e *Engine) attempt(ctx context.Context, t *Task, dir string) (bool, error) {
	if n := len(t.Attempts); n == 0 || t.Attempts[n-1].EndedAt != nil {
		id, err := newTaskID()
		if err != nil {
			return false, err
		}
		e.mu.Lock()
		stop := ctx.Err() != nil || e.fatal != nil || e.overBudget()
		next := Attempt{TaskID: id, Agent: t.Agent, StartedAt: time.Now().UTC(), Verification: "not_run", Integration: "not_run"}
		if n > 0 && t.Feedback != "" && t.Attempts[n-1].Agent == t.Agent && t.Attempts[n-1].Outcome == string(domain.SessionCompleted) && e.Agents.Continues(t.Agent) {
			next.Continues, next.Prompt = t.Attempts[n-1].SessionID, t.Feedback+"\n\nThen update "+reportFile+" as before."
		} else {
			next.Prompt = e.o.prompt(t)
		}
		about, files := t.Objective+"\n"+t.Description, slices.Clone(t.Files)
		e.mu.Unlock()
		if next.Continues == "" {
			if next.Prompt, next.Context, err = e.assemble(ctx, next.Prompt, about, files); err != nil {
				return false, err
			}
		} else {
			next.Context = []Part{{Name: "feedback; the conversation has the rest", Level: LevelRecent, Bytes: len(next.Prompt)}}
		}
		if stop {
			e.change(say(t.ID, "stopped before another attempt"), func() { t.Status = TaskStopped })
			return false, nil
		}
		// Saved before the agent starts, so a crash cannot hide or repeat it.
		e.change(say(t.ID, "attempt %d started with %s", n+1, t.Agent), func() { t.Attempts = append(t.Attempts, next) })
	}
	a := &t.Attempts[len(t.Attempts)-1]
	if a.Outcome == "" {
		if proceed, again := e.execute(ctx, t, a, dir); !proceed {
			return again, nil
		}
	}
	return e.collect(ctx, t, a, dir)
}

// run executes a's request and records the result in it.
func (e *Engine) run(ctx context.Context, name string, a *Attempt, dir string) Result {
	outside := ctx
	if limit := e.o.AgentTimeout; limit > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, limit)
		defer stop()
	}
	result := e.Agents.Run(ctx, Request{
		TaskID: a.TaskID, Agent: a.Agent, Dir: dir, Prompt: a.Prompt, Continue: a.Continues, CreatedAt: a.StartedAt,
		Started: func(id domain.SessionID) {
			e.change(say(name, "%s is working in session %s", a.Agent, id), func() { a.SessionID = id })
		},
		Used: func(usage domain.TokenUsage) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.live[a.TaskID] = usage
			if r := e.o.openReview(); r != nil && a == &r.Attempt && !e.overBudget() {
				e.reserve(usage.NextRequestTokens)
			}
			return e.overBudget()
		},
		Seen: func(kind, text string) {
			// The history is useful but not needed to go on.
			_ = e.Store.SaveTrace(ctx, e.o.ID, a.TaskID, kind, clip(redact.Event(text), maxTraceBytes))
		},
	})
	result.TimedOut = result.Stopped && outside.Err() == nil && ctx.Err() != nil
	tokens := "tokens not reported"
	if result.Usage != nil {
		tokens = result.Usage.TotalText() + " tokens"
	}
	events := say(name, "the agent ended: %s (%s)", result.Outcome, tokens)
	if result.Refusals > 0 {
		events = append(events, say(name, "%d permission request(s) of %s were refused by its permission_policy", result.Refusals, a.Agent)...)
	}
	e.change(events, func() {
		delete(e.live, a.TaskID)
		if result.SessionID != "" {
			a.SessionID = result.SessionID
		}
		a.Outcome, a.Usage, a.Refusals = result.Outcome, result.Usage, result.Refusals
	})
	return result
}

// execute runs the agent. proceed means that it completed; otherwise again says
// whether another agent gets the task.
func (e *Engine) execute(ctx context.Context, t *Task, a *Attempt, dir string) (proceed, again bool) {
	result := e.run(ctx, t.ID, a, dir)
	reason := "the agent session ended as " + result.Outcome
	if result.Err != nil {
		reason += ": " + result.Err.Error()
	}
	switch {
	case result.Outcome == string(domain.SessionCompleted):
		return true, false
	case errors.Is(result.Err, ErrNoServer):
		e.change(say(t.ID, "not started: %s", reason), func() {
			a.close(redact.Error(reason))
			t.Status = TaskStopped
			e.hold = "the server cannot be reached; start it and resume"
		})
		return false, false
	case result.TimedOut && (result.Outcome == string(domain.SessionInterrupted) || result.Outcome == string(domain.SessionFailed)):
		return false, e.reject(t, a, fmt.Sprintf("it was stopped after %s; --agent-timeout sets the limit", e.o.AgentTimeout),
			"You ran out of time and were stopped. Check what is already in the directory and complete the task.")
	case result.Stopped && (result.Outcome == string(domain.SessionInterrupted) || result.Outcome == string(domain.SessionFailed)):
		e.change(say(t.ID, "stopped; its work is kept"), func() {
			a.close("stopped by the orchestrator")
			t.Status, t.Feedback = TaskStopped, "You were stopped before you finished. Check what is already in the directory and complete the task."
		})
		return false, false
	case result.Outcome == "not_started" || result.Outcome == string(domain.SessionFailed):
		return false, e.reassign(t, a, reason)
	default:
		// A restart or somebody else ended it, or nobody can tell. Starting it
		// again could put two agents on the same work.
		e.change(say(t.ID, "UNCERTAIN: %s", reason), func() {
			a.close(redact.Error(reason))
			t.Status, t.Error = TaskUncertain, redact.Error(reason)
		})
		return false, false
	}
}

// reassign gives the task to an allowed agent that has not tried it yet.
func (e *Engine) reassign(t *Task, a *Attempt, reason string) bool {
	for _, name := range e.o.Agents {
		if slices.ContainsFunc(t.Attempts, func(tried Attempt) bool { return tried.Agent == name }) || t.Tries+1 >= e.o.Options.Attempts {
			continue
		}
		e.change(say(t.ID, "reassigned from %s to %s: %s", a.Agent, name, reason), func() {
			a.close(redact.Error(reason))
			t.Tries++
			t.Agent = name
		})
		return true
	}
	e.fail(t, reason)
	return false
}

// reject sends feedback to the next attempt, or fails the task after the last one.
func (e *Engine) reject(t *Task, a *Attempt, reason, feedback string) bool {
	last := t.Tries+1 >= e.o.Options.Attempts
	e.change(say(t.ID, "attempt %d NOT ACCEPTED: %s", len(t.Attempts), reason), func() {
		a.close(redact.Error(reason))
		t.Tries++
		t.Feedback = redact.Event(feedback)
	})
	if last {
		e.fail(t, reason)
	}
	return !last
}

// collect checks, commits and integrates what a completed agent left in dir. It
// can be repeated after an interruption.
func (e *Engine) collect(ctx context.Context, t *Task, a *Attempt, dir string) (bool, error) {
	o := e.o
	if branch, err := git(ctx, dir, "symbolic-ref", "--short", "HEAD"); err != nil || branch != "agent/"+filepath.Base(dir) {
		return false, errors.Join(errors.New("the agent left its branch, so its work was not used"), err)
	}
	if !a.Staged {
		said, err := readReport(dir)
		if err != nil {
			e.change(say(t.ID, "note: no usable report from %s: %v", a.Agent, err), nil)
		}
		if said.Status == "blocked" {
			return false, e.blocked(t, a, said.Reason)
		}
		if _, err := git(ctx, dir, "add", "-A"); err != nil {
			return false, err
		}
		e.change(nil, func() { a.Staged, t.Summary, t.Remember = true, said.Summary, said.Remember })
	} else {
		if merging(ctx, dir) {
			if _, err := git(ctx, dir, "merge", "--abort"); err != nil {
				return false, err
			}
		}
		if err := dropUnstaged(ctx, dir); err != nil {
			return false, err
		}
	}
	base, err := git(ctx, dir, "merge-base", o.Branch(), "HEAD")
	if err != nil {
		return false, err
	}
	changed, err := changedFiles(ctx, dir, base)
	if err != nil {
		return false, err
	}
	if len(changed) == 0 {
		return e.reassign(t, a, "the agent changed nothing"), nil
	}
	if taken := e.claim(t, changed); taken != "" {
		return e.reject(t, a, "it changed files of another task: "+taken,
			"You changed files that belong to another task: "+taken+". Undo those changes and solve your task without them."), nil
	}

	// From here one task at a time: tests may share ports or caches, and each
	// integration builds on the one before.
	select {
	case e.gate <- struct{}{}:
		defer func() { <-e.gate }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	command := o.command(t)
	test := func() (TestResult, error) {
		result := e.Test(ctx, dir, command, o.TestTimeout)
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if result.Err != nil {
			return result, fmt.Errorf("the test command did not finish: %w", result.Err)
		}
		return result, dropUnstaged(ctx, dir)
	}
	e.mu.Lock()
	testable := o.testable(t)
	e.mu.Unlock()
	if testable {
		e.change(say(t.ID, "testing %d changed file(s) with %s", len(changed), quoted(command)), nil)
		result, err := test()
		if err != nil {
			return false, err
		}
		if !result.Passed {
			e.change(nil, func() { a.Verification = "failed" })
			return e.reject(t, a, "the tests failed", "The tests failed. Fix the code so they pass; do not weaken the tests.\n\nOutput of "+quoted(command)+":\n"+clip(result.Output, maxFailureBytes)), nil
		}
		e.change(say(t.ID, "its tests passed"), func() { a.Verification, t.TestOutput = "passed", clip(redact.Event(result.Output), maxSummary) })
	} else {
		e.change(say(t.ID, "NOT TESTED yet: the plan leaves this to the final test"), func() { a.Verification = "deferred" })
	}
	if _, err := git(ctx, dir, "diff", "--cached", "--quiet"); err != nil {
		if _, err := git(ctx, dir, "commit", "-q", "-m", t.Objective+"\n\nObjective: "+o.ID+"\nTask: "+t.ID); err != nil {
			return false, err
		}
	}

	if base != o.Head { // Only the holder of the gate changes Head.
		if _, err := git(ctx, dir, "merge", "--no-edit", o.Head); err != nil {
			if ctx.Err() != nil || !merging(ctx, dir) {
				return false, err
			}
			return e.conflict(ctx, t, a, dir, base)
		}
		if testable {
			e.change(say(t.ID, "testing it together with the work integrated meanwhile"), nil)
			result, err := test()
			if err != nil {
				return false, err
			}
			if !result.Passed {
				e.change(nil, func() { a.Integration = "tests_failed" })
				return e.reject(t, a, "the tests failed together with "+e.others(t),
					"Your change passed the tests alone, but not together with other tasks that were integrated meanwhile ("+e.others(t)+"). Their changes are now in the directory. Make your change work with them.\n\nOutput of "+quoted(command)+":\n"+clip(result.Output, maxFailureBytes)), nil
			}
		}
	}
	commit, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	// Saved first: recover uses it if the process ends during the next step.
	e.change(nil, func() { t.Commit, t.Tested, t.Status = commit, testable, TaskReady })
	main := filepath.Join(o.Worktrees, o.ID)
	if head, err := git(ctx, main, "rev-parse", "HEAD"); err != nil || head != o.Head {
		return false, errors.Join(fmt.Errorf("%s was changed outside the orchestrator", o.Branch()), err)
	}
	if _, err := git(ctx, main, "merge", "--ff-only", "-q", commit); err != nil {
		return false, err
	}
	e.integrated(ctx, t)
	return false, nil
}

// claim records the changed files and returns those that belong to a task which
// is not finished.
func (e *Engine) claim(t *Task, changed []string) string {
	var taken, unowned []string
	e.change(nil, func() {
		for _, file := range changed {
			if len(t.Files) == 0 || owns(t.Files, file) {
				continue
			}
			unowned = append(unowned, file)
			if slices.ContainsFunc(e.o.Tasks, func(other *Task) bool { return other != t && other.unfinished() && owns(other.Files, file) }) {
				taken = append(taken, file)
			}
		}
		t.Changed, t.Unowned = changed, unowned
	})
	if len(taken) == 0 && len(unowned) > 0 {
		e.change(say(t.ID, "note: it also changed files outside its plan: %s", clip(strings.Join(unowned, ", "), 500)), nil)
	}
	return strings.Join(taken, ", ")
}

func (e *Engine) others(t *Task) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var names []string
	for _, other := range e.o.Tasks {
		if other.Status == TaskIntegrated && !e.o.after(t, other.ID) {
			names = append(names, other.ID)
		}
	}
	return strings.Join(names, ", ")
}

// conflict starts the task again on the integrated work, with its earlier change
// as text. Nobody but the agent resolves the conflict, and its result is tested.
func (e *Engine) conflict(ctx context.Context, t *Task, a *Attempt, dir, base string) (bool, error) {
	files, err := git(ctx, dir, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return false, err
	}
	if _, err := git(ctx, dir, "merge", "--abort"); err != nil {
		return false, err
	}
	commit, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	diff, err := git(ctx, dir, "diff", base, commit)
	if err != nil {
		return false, err
	}
	if _, err := git(ctx, dir, "reset", "-q", "--hard", e.o.Head); err != nil {
		return false, err
	}
	files = strings.ReplaceAll(files, "\n", ", ")
	e.change(say(t.ID, "CONFLICT with %s in %s; the earlier work is commit %.12s", e.others(t), files, commit), func() { a.Integration = "conflict" })
	return e.reject(t, a, "it conflicts with integrated work in "+files,
		"Your change conflicted with work of other tasks ("+e.others(t)+") in: "+files+". The directory now has their work and not yours. Make your change again on top of it, without undoing theirs. Your earlier change was:\n"+clip(diff, maxDiffBytes)), nil
}

func (e *Engine) integrated(ctx context.Context, t *Task) {
	e.change(say(t.ID, "INTEGRATED as %.12s", t.Commit), func() {
		o := e.o
		o.Head, t.Status, t.Error, t.Feedback = t.Commit, TaskIntegrated, "", ""
		if t.Tested && len(t.Verify) == 0 {
			o.VerifiedCommit = t.Commit
			o.LastTest = &TestRecord{Commit: t.Commit, Command: strings.Join(o.Test, " "), Output: t.TestOutput}
		}
		o.settle(t, FindingAddressed, "")
		if a := &t.Attempts[len(t.Attempts)-1]; a.EndedAt == nil {
			a.Integration = "integrated"
			a.close("")
		}
	})
	e.propose(ctx, t.ID, t.Attempts[len(t.Attempts)-1].TaskID, t.Commit, t.Remember)
	e.change(nil, func() { t.Remember = nil })
	e.trees.Lock()
	defer e.trees.Unlock()
	dir := e.o.dir(t.worktree())
	if _, err := git(ctx, e.o.Repository, "worktree", "remove", "--force", dir); err != nil {
		e.change(say(t.ID, "note: its worktree could not be removed yet: %v", err), nil)
		return
	}
	if _, err := git(ctx, e.o.Repository, "branch", "-D", "agent/"+filepath.Base(dir)); err != nil {
		e.change(say(t.ID, "note: %v", err), nil)
	}
}

// blocked handles an agent that says its task cannot be done as planned.
func (e *Engine) blocked(t *Task, a *Attempt, reason string) error {
	if reason == "" {
		reason = "no reason given"
	}
	reason = fmt.Sprintf("task %s is not possible as planned: %s", t.ID, reason)
	if e.o.Replans >= e.o.Options.Replans || len(t.Fixes) > 0 {
		return errors.New(reason)
	}
	e.change(say(t.ID, "BLOCKED: %s", reason), func() {
		a.close(reason)
		t.Status, t.Error = TaskStopped, reason
		if e.o.Revise == "" {
			e.o.Revise = reason
			e.o.Replans++
		}
	})
	return nil
}

// conclude decides what happens once no task is running. It reports whether
// there is more to schedule.
func (e *Engine) conclude(ctx context.Context) (bool, error) {
	o := e.o
	if e.fatal != nil {
		return false, e.fatal
	}
	pause := func(status Status, reason string) {
		e.change(say("", "%s: %s", strings.ToUpper(string(status)), reason), func() { o.Status, o.Reason = status, redact.Error(reason) })
	}
	names := func(statuses ...TaskStatus) string {
		var found []string
		for _, t := range o.Tasks {
			if slices.Contains(statuses, t.Status) {
				found = append(found, t.ID)
			}
		}
		return strings.Join(found, ", ")
	}
	uncertain := names(TaskUncertain)
	switch {
	case context.Cause(ctx) == errCancelled && o.OnlyReviewLeft():
		e.change(say("", "VERIFIED as before; the fix was cancelled"), func() { o.SkipReview("you cancelled it") })
		return false, e.Store.ClearCancel(ctx, o.ID)
	case context.Cause(ctx) == errCancelled:
		pause(Cancelled, "you cancelled it; its work is kept until you reject it")
	case ctx.Err() != nil:
		pause(Paused, "it was stopped")
	case uncertain != "":
		pause(Paused, "it is not known what happened to "+uncertain+"; check its session, then resume with --retry to start it again")
	case o.Revise != "":
		return false, e.plan(ctx)
	case e.hold != "" && (names(TaskPending, TaskStopped) != "" || names(TaskFailed) != "" && !o.onlyFixesFailed()):
		pause(Paused, e.hold)
	case names(TaskFailed) != "" && !o.onlyFixesFailed():
		reason := "failed: " + names(TaskFailed)
		if blocked := names(TaskBlocked); blocked != "" {
			reason += "; not started because of that: " + blocked
		}
		pause(Failed, reason)
	case names(TaskPending, TaskStopped, TaskBlocked) != "":
		return false, fmt.Errorf("nothing can run, but these tasks are left: %s", names(TaskPending, TaskStopped, TaskBlocked))
	default:
		return e.final(ctx)
	}
	return false, nil
}

// final tests everything together, unless exactly that was already tested.
func (e *Engine) final(ctx context.Context) (bool, error) {
	o, dir := e.o, filepath.Join(e.o.Worktrees, e.o.ID)
	set := func(status Status, format string, args ...any) {
		reason := fmt.Sprintf(format, args...)
		e.change(say("", "%s: %s", strings.ToUpper(string(status)), reason), func() {
			o.Status, o.Reason = status, ""
			if status != Verified {
				o.Reason = reason
			}
		})
	}
	if o.VerifiedCommit != o.Head {
		e.change(say("", "final test of the combined work with %s", quoted(o.Test)), nil)
		result := e.Test(ctx, dir, o.Test, o.TestTimeout)
		if ctx.Err() != nil {
			return true, nil // conclude says why it stopped.
		}
		if result.Err != nil {
			set(Paused, "the final test did not finish: %v", result.Err)
			return false, nil
		}
		if err := dropUnstaged(ctx, dir); err != nil {
			return false, err
		}
		if !result.Passed {
			var suspects, untested []string
			agent := o.Agents[0]
			for _, t := range o.Tasks {
				if t.Status == TaskIntegrated {
					suspects = append(suspects, t.ID)
					if !t.Tested {
						untested = append(untested, t.ID)
						agent = t.Agent
					}
				}
			}
			if len(untested) == 0 {
				untested = suspects
			}
			blame := strings.Join(untested, ", ")
			if o.Repairs >= o.Options.Repairs {
				set(Failed, "the final test failed; the cause is probably in %s, whose work was not tested alone", blame)
				return false, nil
			}
			e.change(say("", "the final test FAILED; asking %s for a repair (suspects: %s)", agent, blame), func() {
				o.Repairs++
				id := fmt.Sprintf("repair-%d", o.Repairs)
				for o.task(id) != nil {
					id += "x"
				}
				o.Tasks = append(o.Tasks, &Task{Status: TaskPending, PlannedTask: PlannedTask{
					ID: id, Agent: agent, DependsOn: suspects, Check: CheckTests,
					Objective:   "Fix the tests that fail now that all parts are combined",
					Description: redact.Event("The cause is probably in the work of: " + blame + ". Fix the code; do not weaken the tests.\n\nOutput of " + quoted(o.Test) + ":\n" + clip(result.Output, maxFailureBytes)),
				}})
			})
			return true, nil
		}
		e.change(nil, func() {
			o.VerifiedCommit = o.Head
			o.LastTest = &TestRecord{Commit: o.Head, Command: strings.Join(o.Test, " "), Output: clip(redact.Event(result.Output), maxSummary)}
		})
	}
	if o.reviewDue() {
		e.review(ctx)
		if e.fatal != nil {
			return false, e.fatal
		}
		if ctx.Err() != nil {
			if context.Cause(ctx) != errCancelled {
				return true, nil // conclude says why it stopped.
			}
			// Cancelling a review does not throw away verified work.
			if err := e.Store.ClearCancel(ctx, o.ID); err != nil {
				return false, err
			}
			e.change(nil, func() { o.ReviewAsked = false })
		}
	}
	set(Verified, "all tasks are integrated and the tests passed on %.12s; %s; it waits for your decision", o.Head, o.ReviewState())
	return false, nil
}

// Plan asks an agent for a plan, or for a revised one if o.Revise says why, and
// leaves it for a person to approve.
func (e *Engine) Plan(ctx context.Context, o *Objective) error {
	ctx, finish := e.begin(ctx, o)
	defer finish()
	return e.plan(ctx)
}

func (e *Engine) plan(ctx context.Context) error {
	o := e.o
	stop := func(status Status, why string) error {
		e.change(say("", "planning stopped: %s", why), func() { o.Status, o.Reason = status, redact.Error(why) })
		return nil
	}
	e.change(nil, func() { o.Status, o.Reason = Planning, o.Revise })
	problem, rejected := "", ""
	for range 2 {
		n := len(o.Planning)
		e.mu.Lock()
		over := e.overBudget()
		e.mu.Unlock()
		if over {
			return stop(Paused, e.hold)
		}
		// A new directory each time, because an earlier planner may still run.
		dir := o.dir(fmt.Sprintf("plan.%d", n+1))
		if _, err := git(ctx, o.Repository, "worktree", "add", "--detach", dir, o.Head); err != nil {
			if context.Cause(ctx) == errCancelled {
				return stop(Cancelled, "you cancelled it")
			} else if ctx.Err() != nil {
				return stop(Paused, "it was stopped")
			}
			return err
		}
		id, err := newTaskID()
		if err != nil {
			return err
		}
		next := Attempt{TaskID: id, Agent: o.Agents[0], StartedAt: time.Now().UTC(), Verification: "not_run", Integration: "not_run"}
		if next.Prompt, next.Context, err = e.assemble(ctx, o.planPrompt(ctx, dir, o.Revise, problem, rejected), o.Description, nil); err != nil {
			return stop(Paused, err.Error())
		}
		e.change(say("", "asking %s for a plan", next.Agent), func() { o.Planning = append(o.Planning, next) })
		a := &o.Planning[n]
		result := e.run(ctx, "", a, dir)
		if e.fatal != nil {
			return e.fatal
		}
		if result.Outcome != string(domain.SessionCompleted) {
			why := "the planner ended as " + result.Outcome
			if result.TimedOut {
				why += fmt.Sprintf(" after %s; --agent-timeout sets the limit", o.AgentTimeout)
			}
			if result.Err != nil {
				why += ": " + result.Err.Error()
			}
			e.change(nil, func() { a.close(redact.Error(why)) })
			if context.Cause(ctx) == errCancelled {
				return stop(Cancelled, "you cancelled it")
			}
			return stop(Paused, why+"; resume to plan again")
		}
		data, err := takeAnswer(dir, planFile)
		if err == nil && data == nil {
			err = fmt.Errorf("the agent did not write %s", planFile)
		}
		var refusal struct{ Impossible string }
		if err == nil && json.Unmarshal(data, &refusal) == nil && strings.TrimSpace(refusal.Impossible) != "" {
			why := clip(redact.Error(refusal.Impossible), maxSummary)
			e.change(nil, func() { a.close(why) })
			_, _ = git(ctx, o.Repository, "worktree", "remove", "--force", dir)
			return stop(Paused, string(o.Agents[0])+" says that it cannot be done as described: "+why+" (answer with replan --reason, or reject it)")
		}
		var plan Plan
		if err == nil {
			var done, used []string
			for _, t := range o.Tasks {
				used = append(used, t.ID)
				if t.Status == TaskIntegrated {
					done = append(done, t.ID)
				}
			}
			plan, err = ParsePlan(data, o.Agents, done, used, true)
		}
		if _, removeErr := git(ctx, o.Repository, "worktree", "remove", "--force", dir); removeErr != nil {
			e.change(say("", "note: the planning worktree could not be removed yet: %v", removeErr), nil)
		}
		if err == nil {
			e.change(nil, func() { a.close("") })
			e.Adopt(o, plan)
			return nil
		}
		problem, rejected = err.Error(), clip(redact.Error(string(data)), maxDiffBytes)
		e.change(say("", "the plan could not be used: %v", err), func() { a.close(redact.Error(problem)) })
	}
	return stop(Paused, problem+"; resume to plan again, or write a plan yourself and use --plan")
}

// Adopt replaces the unfinished tasks with plan, which then needs approval.
func (e *Engine) Adopt(o *Objective, plan Plan) {
	e.o = o
	e.change(say("", "a plan with %d task(s) waits for approval", len(plan.Tasks)), func() {
		for _, t := range o.Tasks {
			if t.Status != TaskIntegrated {
				t.Status = TaskSuperseded
			}
		}
		for _, planned := range plan.Tasks {
			o.Tasks = append(o.Tasks, &Task{PlannedTask: planned, Status: TaskPending})
		}
		o.Status, o.Reason, o.Revise = AwaitingApproval, "", ""
	})
}

// Ask adds what a person wants to the objective, so that every agent sees it,
// and requires a new plan for it. Integrated work stays.
func (o *Objective) Ask(request string) {
	o.Description += "\n\nAdded later by the person who gave this objective:\n" + request
	o.Revise = "The person asked for changes; see the end of the objective."
}

// Assign gives a task that has not started to another allowed agent.
func (o *Objective) Assign(id string, agent domain.AgentProvider) error {
	t := o.task(id)
	if t == nil || t.Status != TaskPending {
		return fmt.Errorf("task %q is not waiting to start", id)
	}
	if !slices.Contains(o.Agents, agent) {
		return fmt.Errorf("agent %q was not allowed for this objective", agent)
	}
	t.Agent = agent
	return nil
}

// Retry lets a failed or uncertain task start again, with its attempts reset, and
// unblocks the tasks that waited for it.
func (o *Objective) Retry(id string) error {
	t := o.task(id)
	if t == nil || t.Status != TaskFailed && t.Status != TaskUncertain {
		return fmt.Errorf("task %q is not failed or uncertain", id)
	}
	if t.Status == TaskUncertain {
		t.Generation++
	}
	t.Status, t.Tries, t.Error = TaskPending, 0, ""
	for _, other := range o.Tasks {
		if other.Status == TaskBlocked && !slices.ContainsFunc(o.Tasks, func(f *Task) bool {
			return (f.Status == TaskFailed || f.Status == TaskUncertain) && o.after(other, f.ID)
		}) {
			other.Status, other.Error = TaskPending, ""
		}
	}
	return nil
}
