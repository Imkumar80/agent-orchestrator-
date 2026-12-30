package objective

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// git runs one Git command. Once started it is not interrupted, because a killed
// command can leave a lock or a half-written worktree behind.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	command := exec.Command("git", args...)
	command.Dir = dir
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}

// dropUnstaged removes what a test command left behind.
func dropUnstaged(ctx context.Context, dir string) error {
	if _, err := git(ctx, dir, "checkout", "--", "."); err != nil {
		return err
	}
	_, err := git(ctx, dir, "clean", "-fdq")
	return err
}

// changedFiles lists the staged and committed changes since base.
func changedFiles(ctx context.Context, dir, base string) ([]string, error) {
	out, err := git(ctx, dir, "diff", "--cached", "--name-only", "--no-renames", "-z", base)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

func merging(ctx context.Context, dir string) bool {
	_, err := git(ctx, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return err == nil
}

// addWorktree creates dir on branch, starting at commit, or attaches a branch
// that an interrupted call left behind.
func addWorktree(ctx context.Context, repo, dir, branch, commit string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if _, err := git(ctx, repo, "worktree", "prune"); err != nil {
		return err
	}
	args := []string{"worktree", "add", "-b", branch, dir, commit}
	if _, err := git(ctx, repo, "rev-parse", "-q", "--verify", "refs/heads/"+branch); err == nil {
		args = []string{"worktree", "add", dir, branch}
	}
	_, err := git(ctx, repo, args...)
	return err
}

// Clean removes the objective's worktrees and branches, with any work in them
// that was not merged. keepIntegration leaves the integration branch alone.
func (o *Objective) Clean(ctx context.Context, keepIntegration bool) error {
	list, err := git(ctx, o.Repository, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	ours := func(name string) bool {
		return strings.HasPrefix(name, o.ID+"-") || name == o.ID && !keepIntegration
	}
	var failed error
	for _, line := range strings.Split(list, "\n") {
		if dir, ok := strings.CutPrefix(line, "worktree "); ok && ours(filepath.Base(filepath.FromSlash(dir))) {
			_, err := git(ctx, o.Repository, "worktree", "remove", "--force", dir)
			failed = errors.Join(failed, err)
		}
	}
	copies, err := filepath.Glob(filepath.Join(o.Worktrees, o.ID+"-review.*"))
	failed = errors.Join(failed, err)
	for _, dir := range copies {
		failed = errors.Join(failed, os.RemoveAll(dir))
	}
	branches, err := git(ctx, o.Repository, "for-each-ref", "--format=%(refname:short)", "refs/heads/agent/")
	if err != nil {
		return errors.Join(failed, err)
	}
	for _, branch := range strings.Split(branches, "\n") {
		if ours(strings.TrimPrefix(branch, "agent/")) {
			_, err := git(ctx, o.Repository, "branch", "-D", branch)
			failed = errors.Join(failed, err)
		}
	}
	return failed
}
