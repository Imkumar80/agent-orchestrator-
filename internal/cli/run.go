package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/codecontext"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const runUsage = "usage: agent-orchestrator run --description TEXT [--provider NAME] [--repo DIR] [--model NAME] [--strong-model NAME] [--attempts N] [--budget TOKENS] [--test-timeout DURATION] [--context] [-- TEST_COMMAND [ARGS...]]"

// maxFailureBytes limits how much test output is sent back to the agent.
const maxFailureBytes = 4000

// maxReasonBytes limits the reason recorded for one attempt.
const maxReasonBytes = 500

var (
	runPollInterval = 500 * time.Millisecond
	// runPollPatience is how long the server may fail to report on a session.
	runPollPatience = 30 * time.Second
	// testOutputGrace is how long to wait for output from programs that outlive the test command.
	testOutputGrace = 5 * time.Second
)

// testPath matches common names of test files and directories.
var testPath = regexp.MustCompile(`(^|[/._-])([Tt]ests?|[Ss]pecs?|testdata|__tests__|conftest)([/._-]|$)|[a-z0-9](Tests?|Spec)\.`)

// run executes one task in a new git worktree and then runs the caller's test
// command there, sending failures back to the agent until the tests pass or the
// attempts or token budget run out. It never commits, merges or changes the caller's checkout.
func (r Runner) run(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() {
		fmt.Fprintln(r.Out, runUsage)
		fmt.Fprintln(r.Out, "Run a task in a separate git worktree, then test the result. Nothing is merged.")
		fmt.Fprintln(r.Out, "Without TEST_COMMAND, the one that setup saved for this repository is used.")
		fmt.Fprintln(r.Out, "TEST_COMMAND runs the agent's code with your own permissions, outside any sandbox.")
	}
	description := fs.String("description", "", "task description")
	provider := fs.String("provider", "codex", "agent provider")
	repo := fs.String("repo", ".", "git repository")
	model := fs.String("model", "", "model for the task (default: the provider's setting)")
	strongModel := fs.String("strong-model", "", "model for the last attempt")
	attempts := fs.Int("attempts", 3, "maximum attempts")
	budget := fs.Int64("budget", 0, "stop the agent once this many tokens are used (0: no limit)")
	testTimeout := fs.Duration("test-timeout", 30*time.Minute, "stop the test command after this long (0: no limit)")
	withContext := fs.Bool("context", false, "search the code for names in the task and give the matches to the agent")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	test := fs.Args()
	if strings.TrimSpace(*description) == "" || len(test) == 0 && (r.project == nil || len(r.project.TestCommand) == 0) {
		return errors.New(runUsage)
	}
	if *attempts < 1 || *budget < 0 || *testTimeout < 0 {
		return errors.New("--attempts must be at least 1; --budget and --test-timeout must not be negative")
	}
	name, err := domain.ParseAgentProvider(*provider)
	if err != nil {
		return err
	}
	healthCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := c.Health(healthCtx); err != nil {
		return fmt.Errorf("server at %s is unreachable; start it with 'agent-orchestrator serve'", c.BaseURL())
	}
	// A mistyped name is well-formed, so ask before a worktree is created for it.
	available, canContinue, err := lookUp(ctx, c, name)
	if err != nil {
		return err
	}
	if !available {
		return fmt.Errorf("provider %q is not enabled on the server; see 'agent-orchestrator provider list'", name)
	}
	root, err := git(ctx, *repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("use this command inside a Git repository, or name one with --repo: %w", err)
	}
	base, err := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("the repository needs at least one commit: %w", err)
	}
	if len(test) == 0 {
		if test = r.projectTest(root); test == nil {
			return fmt.Errorf("setup saved a test command only for %s; name one for this repository after --", r.project.Workspace)
		}
	}
	if err := checkTestCommand(ctx, root, base, test); err != nil {
		return notStarted("The run", err)
	}
	dirty, err := git(ctx, root, "status", "--porcelain")
	if err != nil {
		return err
	}
	if dirty != "" {
		fmt.Fprintln(r.Err, "warning: uncommitted changes are not included; the agent starts from the last commit")
	}
	id, err := client.NewTaskID()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	worktrees, err := config.WorktreeRoot()
	if err != nil {
		return err
	}
	worktree := filepath.Join(worktrees, string(id))
	branch := "agent/" + string(id)
	if err := os.MkdirAll(filepath.Dir(worktree), 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, root, "worktree", "add", "-b", branch, worktree, base); err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Worktree  %s\nBranch    %s\n", worktree, branch)
	started := time.Now()
	record := runRecord{Time: started.UTC(), TaskID: id, Repository: root, Commit: base, Description: *description, Provider: name, Model: *model, StrongModel: *strongModel, Context: *withContext}
	var found codecontext.Result
	if *withContext {
		if found, err = codecontext.Find(ctx, worktree, base, *description); err != nil {
			return fmt.Errorf("find context (worktree kept at %s): %w", worktree, err)
		}
		record.ContextFiles, record.ContextTokens = found.Files, len(found.Text)/4
		if found.Text == "" {
			fmt.Fprintln(r.Out, "Context   none added; naming the function or type to change helps, because large files are not added whole")
		} else {
			fmt.Fprintf(r.Out, "Context   about %d tokens from %s\n", record.ContextTokens, strings.Join(found.Files, ", "))
		}
	}

	var failure error
	var used domain.TokenUsage
	usageKnown := true
	// closeAttempt records why the latest attempt did not pass, if it did not.
	closeAttempt := func() {
		if failure != nil {
			latest := &record.AttemptResults[len(record.AttemptResults)-1]
			latest.Reason = clip(failure.Error(), maxReasonBytes)
			fmt.Fprintf(r.Out, "Attempt %d: NOT PASSED — %v\n", latest.Attempt, failure)
		}
	}
	finish := func() {
		closeAttempt()
		record.Seconds = int(time.Since(started).Seconds())
		record.TotalTokens, record.OutputTokens = used.Total(), used.OutputTokens
		record.NewInput, record.CachedInput = used.InputTokens-used.CachedInputTokens, used.CachedInputTokens
		record.TokensKnown, record.Passed = usageKnown, failure == nil
		if failure != nil {
			record.Error = failure.Error()
		}
		if err := appendRunRecord(filepath.Join(cache, "agent-orchestrator", "runs.jsonl"), record); err != nil {
			fmt.Fprintf(r.Err, "warning: could not record this run: %v\n", err)
		}
	}
	task := domain.Task{ID: id, Description: *description, Provider: name, WorkingDirectory: worktree, Model: *model, Context: found.Text}
	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			if task.ID, err = client.NewTaskID(); err != nil {
				return err
			}
		}
		if attempt == *attempts && attempt > 1 && *strongModel != "" {
			task.Model = *strongModel
		}
		record.Attempts = attempt
		record.AttemptResults = append(record.AttemptResults, attemptRecord{Attempt: attempt, TaskID: task.ID, AgentOutcome: "unknown", Verification: "not_run"})
		current := &record.AttemptResults[attempt-1]
		task.CreatedAt = time.Now().UTC()
		response, err := c.CreateTask(ctx, task)
		if err != nil {
			failure = fmt.Errorf("start attempt %d (worktree kept at %s): %w", attempt, worktree, startFailure(ctx, c, task.ID, err))
			var answered *client.APIError
			if errors.As(err, &answered) {
				current.AgentOutcome = "not_started"
				if answered.SessionID != "" {
					current.SessionID = &answered.SessionID
				}
			}
			usageKnown = false
			finish()
			return failure
		}
		current.SessionID = &response.Session.ID
		label := string(name)
		if task.Model != "" {
			label += " (" + task.Model + ")"
		}
		fmt.Fprintf(r.Out, "\nAttempt %d of %d: %s, session %s\n", attempt, *attempts, label, response.Session.ID)
		limit := int64(0)
		if *budget > 0 {
			limit = *budget - used.Total()
		}
		refusals := countRefusals(ctx, c, response.Session.ID, func(json.RawMessage) {})
		session, stopped, live, err := waitForSession(ctx, c, response.Session.ID, func(usage domain.TokenUsage) bool { return limit > 0 && usage.Total() >= limit })
		if err != nil {
			failure = fmt.Errorf("wait for session (worktree kept at %s): %w", worktree, err)
			usageKnown = false
			finish()
			return failure
		}
		current.AgentOutcome, current.Usage = string(session.Status), session.Usage
		if session.Usage != nil {
			used = used.Add(*session.Usage)
			fmt.Fprintf(r.Out, "Tokens: %s\n", session.Usage.Text())
		}
		if session.Usage == nil || session.Usage.Estimated {
			usageKnown = false
		}
		if count := refusals(); count > 0 {
			fmt.Fprintf(r.Err, "note: %d permission request(s) from %s were not granted; see permission_policy and mode in its configuration\n", count, name)
		}
		if limit > 0 && !live {
			fmt.Fprintf(r.Err, "warning: %s did not report tokens while running, so the budget was not enforced during this attempt\n", name)
		}

		// Stage the change before testing, so files the tests create are not in it.
		if _, err := git(ctx, worktree, "add", "-A"); err != nil {
			return err
		}
		changed, err := git(ctx, worktree, "diff", "--cached", "--name-only", base)
		if err != nil {
			return err
		}
		if stopped && session.Status == domain.SessionInterrupted {
			failure = fmt.Errorf("stopped at the token budget (%s of %d used); the work may be unfinished and was not tested", used.TotalText(), *budget)
			break
		}
		if session.Status != domain.SessionCompleted {
			failure = fmt.Errorf("agent session ended as %s; tests were not run", session.Status)
			if session.Error != nil {
				failure = fmt.Errorf("%w: %s", failure, session.Error.Message)
			}
			break
		}
		if changed == "" {
			failure = errors.New("the agent changed nothing; tests were not run")
			break
		}
		if attempt == 1 {
			fmt.Fprintln(r.Err, "note: the test command runs the agent's code with your permissions, outside any sandbox")
		}
		fmt.Fprintf(r.Out, "Testing: %s\n", strings.Join(test, " "))
		output, timedOut, testErr := runTest(ctx, r.Out, worktree, test, *testTimeout)
		if testErr == nil {
			failure = nil
			current.Verification = "passed"
			// Leave only the agent's work, so accept can tell later edits apart.
			if err := dropUnstaged(ctx, worktree); err != nil {
				return err
			}
			break
		}
		if timedOut {
			failure = fmt.Errorf("the test command did not finish within %s; --test-timeout changes the limit", *testTimeout)
			break // It may only need more time, so do not spend tokens on another attempt.
		}
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(testErr, &exit) {
			failure = fmt.Errorf("the test command did not finish: %w", testErr)
			break // Another attempt cannot fix a command that did not run.
		}
		failure = fmt.Errorf("tests failed: %w", testErr)
		current.Verification = "failed"
		if attempt == *attempts {
			break
		}
		if *budget > 0 && !usageKnown {
			failure = fmt.Errorf("%w; stopped because %s did not report its total tokens, so the budget cannot be enforced", failure, name)
			break
		}
		if *budget > 0 && used.Total() >= *budget {
			failure = fmt.Errorf("%w; stopped at the token budget (%s of %d used)", failure, used.TotalText(), *budget)
			break
		}
		// Drop what the tests changed, returning to the staged agent work.
		if err := dropUnstaged(ctx, worktree); err != nil {
			return err
		}
		closeAttempt()
		task.Context = "" // Out of date once the agent has changed the code.
		task.Description = "The tests failed. Fix the code so they pass; do not edit the tests.\n\nOutput of `" + strings.Join(test, " ") + "`:\n" + clip(dropProgress(output), maxFailureBytes)
		if canContinue {
			task.ContinueSessionID = session.ID
		} else {
			task.Description = "Task: " + *description + "\n\nA previous attempt is already in the working directory. " + task.Description
		}
	}

	finish()

	diff, err := git(ctx, worktree, "diff", "--cached", base)
	if err != nil {
		return errors.Join(failure, err)
	}
	if diff != "" {
		fmt.Fprintf(r.Out, "\n%s\n", diff)
	}
	names, err := git(ctx, worktree, "diff", "--cached", "--name-only", base)
	if err != nil {
		return errors.Join(failure, err)
	}
	for _, path := range strings.Split(names, "\n") {
		if testPath.MatchString(path) {
			fmt.Fprintf(r.Out, "\nWARNING: the agent changed a test file: %s", path)
		}
	}
	result, keep := "PASSED", fmt.Sprintf("To keep:    agent-orchestrator accept %s\n", id)
	if failure != nil {
		result, keep = "NOT PASSED", ""
	}
	tokens := used.Text()
	if used.Total() == 0 && !usageKnown {
		tokens = "not reported"
	} else if !usageKnown {
		tokens += ", some attempts not reported"
	}
	fmt.Fprintf(r.Out, "\nResult    %s\nTokens    %s\nWorktree  %s\nBranch    %s (changes staged, not committed or merged)\n%sTo discard: git worktree remove --force \"%s\", then git branch -D %s\n", result, tokens, worktree, branch, keep, worktree, branch)
	return failure
}

// runTest runs the test command in dir. An exec.ExitError means that the tests
// failed; any other error means that the command did not finish.
func runTest(ctx context.Context, out io.Writer, dir string, test []string, timeout time.Duration) (output string, timedOut bool, err error) {
	var buffer bytes.Buffer
	testCtx, stopTest := ctx, context.CancelFunc(func() {})
	if timeout > 0 {
		testCtx, stopTest = context.WithTimeout(ctx, timeout)
	}
	defer stopTest()
	command := exec.CommandContext(testCtx, test[0], test[1:]...)
	stopTreeOnCancel(command)
	command.WaitDelay = testOutputGrace
	command.Dir = dir
	// One writer for both streams: os/exec then never writes concurrently.
	both := io.MultiWriter(out, &buffer)
	command.Stdout, command.Stderr = both, both
	err = command.Run()
	timedOut = ctx.Err() == nil && testCtx.Err() != nil
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // The command succeeded, but a program it left running kept its output open.
	}
	return buffer.String(), timedOut, err
}

// dropUnstaged returns the run's worktree to the staged agent work.
func dropUnstaged(ctx context.Context, worktree string) error {
	if _, err := git(ctx, worktree, "checkout", "--", "."); err != nil {
		return err
	}
	_, err := git(ctx, worktree, "clean", "-fdq")
	return err
}

// lookUp reports whether the server has the provider and whether that can
// continue an ended conversation. Otherwise retries start a new one.
func lookUp(ctx context.Context, c *client.Client, name domain.AgentProvider) (available, continues bool, err error) {
	providers, err := c.ListProviders(ctx)
	if err != nil {
		return false, false, err
	}
	for _, p := range providers {
		if p.Name == name {
			return p.Available, p.Capabilities != nil && p.Capabilities.Continuation, nil
		}
	}
	return false, false, nil
}

// dropProgress keeps only the last state of lines that a program redrew with
// carriage returns, such as progress bars.
func dropProgress(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		lines[i] = line[strings.LastIndexByte(line, '\r')+1:]
	}
	return strings.Join(lines, "\n")
}

// clip keeps the start and the end of long output, where failures usually are.
func clip(text string, limit int) string {
	if len(text) <= limit {
		return strings.ToValidUTF8(text, "")
	}
	head := limit / 3
	tail := limit - head
	return strings.ToValidUTF8(text[:head], "") + fmt.Sprintf("\n[... %d bytes left out ...]\n", len(text)-limit) + strings.ToValidUTF8(text[len(text)-tail:], "")
}

// startFailure explains a task that could not be started. If the server did not
// answer, an agent may be running for it, so that is stopped first.
func startFailure(ctx context.Context, c *client.Client, id domain.TaskID, err error) error {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var answered *client.APIError
	if errors.Is(err, client.ErrUnreachable) {
		return err // The request never reached a server.
	}
	if !errors.As(err, &answered) {
		if stopErr := c.StopTask(stopCtx, id); stopErr != nil {
			return fmt.Errorf("%w\nwarning: the agent may still be running and using tokens for task %s, because the server could not confirm its state (%v); when the server is reachable, find the task with 'agent-orchestrator session list --json' and stop it with 'agent-orchestrator session cancel SESSION_ID'", err, id, stopErr)
		}
		return err
	}
	if answered.SessionID != "" {
		if session, getErr := c.GetSession(stopCtx, answered.SessionID); getErr == nil && session.Error != nil {
			return fmt.Errorf("%w: %s", err, session.Error.Message)
		}
	}
	return err
}

// countRefusals follows a session's events until the returned function is called.
// The count only helps to explain a result, so a stream that fails is ignored.
func countRefusals(ctx context.Context, c *client.Client, id domain.SessionID, seen func(json.RawMessage)) func() int {
	ctx, cancel := context.WithCancel(ctx)
	count, done := 0, make(chan struct{})
	go func() {
		defer close(done)
		_ = c.StreamEvents(ctx, id, func(event client.Event) error {
			seen(event.Payload)
			var request struct{ Kind, Decision string }
			if json.Unmarshal(event.Payload, &request) == nil && request.Kind == "permission_request" && !strings.HasPrefix(request.Decision, "allow_") {
				count++
			}
			return nil
		})
	}()
	return func() int {
		select {
		case <-done: // The server ends the stream of a finished session.
		case <-time.After(2 * time.Second):
		}
		cancel()
		<-done
		return count
	}
}

// waitForSession polls until the session ends. Cancelling the command also
// cancels the session, so an agent is not left spending tokens unattended. The
// session is also cancelled once overBudget says so about its reported tokens.
// The results say whether that happened and whether usage was seen while running.
func waitForSession(ctx context.Context, c *client.Client, id domain.SessionID, overBudget func(domain.TokenUsage) bool) (session domain.Session, stopped, live bool, err error) {
	ticker := time.NewTicker(runPollInterval)
	defer ticker.Stop()
	var failingSince time.Time
	for {
		session, err = c.GetSession(ctx, id)
		if err == nil && session.Status.Terminal() {
			return session, stopped, live, nil
		}
		var answered *client.APIError
		switch {
		case err == nil || ctx.Err() != nil:
			failingSince = time.Time{}
		case errors.As(err, &answered) && answered.Status < 500:
			return session, stopped, live, err
		case failingSince.IsZero():
			failingSince = time.Now()
		case time.Since(failingSince) > runPollPatience:
			// Nobody would enforce the budget any more, so try to stop the agent.
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if _, stopErr := c.CancelSession(stopCtx, id); stopErr != nil {
				return session, stopped, live, fmt.Errorf("session %s may still be running: %w", id, err)
			}
			return session, stopped, live, err
		}
		if err == nil && session.Usage != nil {
			live = true
			if !stopped && overBudget(*session.Usage) {
				if _, err := c.CancelSession(ctx, id); err != nil && ctx.Err() == nil {
					return session, stopped, live, fmt.Errorf("could not stop session %s at the token budget, it may still be running: %w", id, err)
				}
				stopped = true
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if _, err := c.CancelSession(cancelCtx, id); err != nil {
				return session, stopped, live, fmt.Errorf("could not cancel session %s, it may still be running: %w", id, err)
			}
			return session, stopped, live, ctx.Err()
		}
	}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = dir
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}
