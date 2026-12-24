package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const runUsage = "usage: agent-orchestrator run --description TEXT [--provider NAME] [--repo DIR] -- TEST_COMMAND [ARGS...]"

var runPollInterval = 500 * time.Millisecond

// run executes one task in a new git worktree and then runs the caller's test
// command there. It never commits, merges or changes the caller's checkout.
func (r Runner) run(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() {
		fmt.Fprintln(r.Out, runUsage)
		fmt.Fprintln(r.Out, "Run a task in a separate git worktree, then test the result. Nothing is merged.")
	}
	description := fs.String("description", "", "task description")
	provider := fs.String("provider", "codex", "agent provider")
	repo := fs.String("repo", ".", "git repository")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	test := fs.Args()
	if strings.TrimSpace(*description) == "" || len(test) == 0 {
		return errors.New(runUsage)
	}
	name := domain.AgentProvider(*provider)
	if err := name.Validate(); err != nil {
		return err
	}
	root, err := git(ctx, *repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	base, err := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("the repository needs at least one commit: %w", err)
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
	worktree := filepath.Join(cache, "agent-orchestrator", "worktrees", string(id))
	branch := "agent/" + string(id)
	if err := os.MkdirAll(filepath.Dir(worktree), 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, root, "worktree", "add", "-b", branch, worktree, base); err != nil {
		return err
	}
	task := domain.Task{ID: id, Description: *description, Provider: name, WorkingDirectory: worktree, CreatedAt: time.Now().UTC()}
	response, err := c.CreateTask(ctx, task)
	if err != nil {
		// The request may have started an agent before failing, so keep the worktree.
		return fmt.Errorf("start task (worktree kept at %s): %w", worktree, err)
	}
	fmt.Fprintf(r.Out, "Session   %s\nWorktree  %s\nBranch    %s\nWaiting for %s...\n", response.Session.ID, worktree, branch, name)
	session, err := waitForSession(ctx, c, response.Session.ID)
	if err != nil {
		return fmt.Errorf("wait for session (worktree kept at %s): %w", worktree, err)
	}

	// Record the change before testing, so files the tests create are not in it.
	if _, err := git(ctx, worktree, "add", "-A"); err != nil {
		return err
	}
	diff, err := git(ctx, worktree, "diff", "--cached", base)
	if err != nil {
		return err
	}
	if diff != "" {
		fmt.Fprintf(r.Out, "\n%s\n", diff)
	}
	var failure error
	switch {
	case session.Status != domain.SessionCompleted:
		failure = fmt.Errorf("agent session ended as %s; tests were not run", session.Status)
		if session.Error != nil {
			failure = fmt.Errorf("%w: %s", failure, session.Error.Message)
		}
	case diff == "":
		failure = errors.New("the agent changed nothing; tests were not run")
	default:
		fmt.Fprintf(r.Out, "\nTesting: %s\n", strings.Join(test, " "))
		command := exec.CommandContext(ctx, test[0], test[1:]...)
		command.Dir = worktree
		command.Stdout, command.Stderr = r.Out, r.Err
		if err := command.Run(); err != nil {
			failure = fmt.Errorf("tests failed: %w", err)
		}
	}
	result := "PASSED"
	if failure != nil {
		result = "NOT PASSED"
	}
	tokens := "not reported"
	if session.Usage != nil {
		tokens = usageText(*session.Usage)
	}
	fmt.Fprintf(r.Out, "\nResult    %s\nTokens    %s\nWorktree  %s\nBranch    %s (changes staged, not committed or merged)\nTo discard: git worktree remove --force \"%s\", then git branch -D %s\n", result, tokens, worktree, branch, worktree, branch)
	return failure
}

func usageText(u domain.TokenUsage) string {
	return fmt.Sprintf("%d (input %d, of which cached %d; output %d)", u.Total(), u.InputTokens, u.CachedInputTokens, u.OutputTokens)
}

// waitForSession polls until the session ends. Cancelling the command also
// cancels the session, so an agent is not left spending tokens unattended.
func waitForSession(ctx context.Context, c *client.Client, id domain.SessionID) (domain.Session, error) {
	ticker := time.NewTicker(runPollInterval)
	defer ticker.Stop()
	for {
		session, err := c.GetSession(ctx, id)
		if err == nil && session.Status.Terminal() {
			return session, nil
		}
		if err != nil && ctx.Err() == nil {
			return session, err
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if _, err := c.CancelSession(cancelCtx, id); err != nil {
				return session, fmt.Errorf("could not cancel session %s, it may still be running: %w", id, err)
			}
			return session, ctx.Err()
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
