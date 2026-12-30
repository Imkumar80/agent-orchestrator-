package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

const acceptUsage = "usage: agent-orchestrator accept [--repo DIR] [--message TEXT] [--force] TASK_ID"

// accept commits a run's staged work, merges it into the current branch and
// removes the run's worktree and branch. It stops before changing the caller's
// branch whenever work could be lost or the merge conflicts.
func (r Runner) accept(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("accept", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() {
		fmt.Fprintln(r.Out, acceptUsage)
		fmt.Fprintln(r.Out, "Merge the result of a run into the current branch and remove its worktree.")
	}
	repo := fs.String("repo", ".", "git repository")
	message := fs.String("message", "", "commit message (default: the task description)")
	force := fs.Bool("force", false, "accept a run that is not recorded as passed")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(acceptUsage)
	}
	id := strings.TrimPrefix(fs.Arg(0), "agent/")
	branch := "agent/" + id

	root, err := git(ctx, *repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("use this command inside a Git repository, or name one with --repo: %w", err)
	}
	// Two merges into one checkout at the same time can undo each other's work.
	common, err := git(ctx, root, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(root, common)
	}
	lock, err := sqlite.LockDatabase(filepath.Join(common, "agent-orchestrator-accept"))
	if errors.Is(err, sqlite.ErrDatabaseLocked) {
		return errors.New("another accept is running in this repository; nothing was changed, so try again when it has finished")
	}
	if err != nil {
		return fmt.Errorf("lock the repository: %w", err)
	}
	defer lock.Close()
	worktree, err := branchWorktree(ctx, root, branch)
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	record, recorded, err := findRunRecord(filepath.Join(cache, "agent-orchestrator", "runs.jsonl"), id)
	if err != nil {
		return err
	}
	if !*force && !recorded {
		return fmt.Errorf("no finished run is recorded for %s; use --force to accept it anyway", id)
	}
	if !*force && !record.Passed {
		return fmt.Errorf("run %s did not pass (%s); use --force to accept it anyway", id, record.Error)
	}
	target, err := git(ctx, root, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("check out the branch to merge into first: %w", err)
	}
	if target == branch {
		return errors.New("run accept from your own checkout, not from the run's worktree")
	}
	// A resolved merge can look clean, and a failed merge below is aborted.
	if _, err := git(ctx, root, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return errors.New("finish or abort your own merge first; if an interrupted accept left it, `git merge --abort` clears it")
	}
	dirty, err := git(ctx, root, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("commit or stash your own changes first:\n%s", dirty)
	}
	// The run leaves only staged work behind, so anything else was added later
	// and would be lost with the worktree.
	unstaged, err := git(ctx, worktree, "diff", "--name-only")
	if err != nil {
		return err
	}
	untracked, err := git(ctx, worktree, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	if extra := strings.TrimSpace(unstaged + "\n" + untracked); extra != "" {
		return fmt.Errorf("the worktree has changes that are not staged; in %s, `git add` them to include them or remove them:\n%s", worktree, extra)
	}

	staged, err := git(ctx, worktree, "diff", "--cached", "--name-only")
	if err != nil {
		return err
	}
	if staged != "" {
		if *message == "" {
			*message = commitMessage(record.Description, id)
		}
		if _, err := git(ctx, worktree, "commit", "-q", "-m", *message); err != nil {
			return err
		}
	}
	ahead, err := git(ctx, root, "rev-list", "--count", "HEAD.."+branch)
	if err != nil {
		return err
	}
	if ahead == "0" {
		return fmt.Errorf("%s has nothing to merge into %s", branch, target)
	}
	if _, err := git(ctx, root, "merge", "--no-edit", branch); err != nil {
		conflicts, _ := git(ctx, root, "diff", "--name-only", "--diff-filter=U")
		if _, headErr := git(ctx, root, "rev-parse", "-q", "--verify", "MERGE_HEAD"); headErr == nil {
			// Safe because the checkout had no uncommitted changes.
			if _, abortErr := git(context.WithoutCancel(ctx), root, "merge", "--abort"); abortErr != nil {
				return errors.Join(err, abortErr)
			}
		}
		if conflicts != "" {
			return fmt.Errorf("%s conflicts with %s, so nothing was merged. The work is kept in %s. Conflicting files:\n%s", branch, target, worktree, conflicts)
		}
		return fmt.Errorf("nothing was merged; the work is kept in %s: %w", worktree, err)
	}
	merged, err := git(ctx, root, "log", "-1", "--format=%h %s", branch)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Merged into %s: %s\n", target, merged)
	if _, err := git(ctx, root, "worktree", "remove", worktree); err != nil {
		return fmt.Errorf("the work was merged, but its worktree could not be removed: %w", err)
	}
	if _, err := git(ctx, root, "branch", "-d", branch); err != nil {
		return fmt.Errorf("the work was merged, but its branch could not be deleted: %w", err)
	}
	fmt.Fprintln(r.Out, "Removed the run's worktree and branch. Nothing was pushed.")
	return nil
}

func branchWorktree(ctx context.Context, root, branch string) (string, error) {
	list, err := git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	path := ""
	for _, line := range strings.Split(list, "\n") {
		if value, ok := strings.CutPrefix(line, "worktree "); ok {
			path = value
		} else if line == "branch refs/heads/"+branch {
			return path, nil
		}
	}
	return "", fmt.Errorf("this repository has no worktree for %s; use the task ID that 'run' printed, in the repository where you ran it", branch)
}

func findRunRecord(path, id string) (runRecord, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return runRecord{}, false, nil
	}
	if err != nil {
		return runRecord{}, false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		var record runRecord
		if json.Unmarshal([]byte(line), &record) == nil && string(record.TaskID) == id {
			return record, true, nil
		}
	}
	return runRecord{}, false, nil
}

// commitMessage uses the first line of the description as the subject.
func commitMessage(description, id string) string {
	subject, _, _ := strings.Cut(strings.TrimSpace(description), "\n")
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "Accept agent work\n\nTask: " + id
	}
	if short := []rune(subject); len(short) > 72 {
		return string(short[:69]) + "...\n\n" + strings.TrimSpace(description) + "\n\nTask: " + id
	}
	return subject + "\n\nTask: " + id
}
