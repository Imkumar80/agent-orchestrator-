package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const acceptID = "task_1"

// acceptFixture creates a repository with a finished run whose work is staged.
func acceptFixture(t *testing.T, passed bool) (repo, worktree string) {
	t.Helper()
	repo = runTestRepository(t)
	mustGit(t, repo, "config", "user.name", "t")
	mustGit(t, repo, "config", "user.email", "t@example.invalid")
	mustGit(t, repo, "config", "commit.gpgsign", "false")
	worktree = filepath.Join(t.TempDir(), "worktree")
	mustGit(t, repo, "worktree", "add", "-q", "-b", "agent/"+acceptID, worktree)
	writeFile(t, filepath.Join(worktree, "code.txt"), "fixed")
	mustGit(t, worktree, "add", "-A")
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := appendRunRecord(filepath.Join(cache, "agent-orchestrator", "runs.jsonl"), runRecord{TaskID: acceptID, Description: "Fix the code", Passed: passed, Error: "tests failed"}); err != nil {
		t.Fatal(err)
	}
	return repo, worktree
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runAccept(repo string, args ...string) (string, error) {
	var out strings.Builder
	err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"accept", "--repo", repo}, args...))
	return out.String(), err
}

func TestAcceptMergesAndCleansUp(t *testing.T) {
	for _, moved := range []bool{false, true} {
		repo, worktree := acceptFixture(t, true)
		if moved { // The branch gained unrelated work since the run started.
			writeFile(t, filepath.Join(repo, "other.txt"), "mine")
			mustGit(t, repo, "add", "-A")
			mustGit(t, repo, "commit", "-qm", "other work")
		}
		writeFile(t, filepath.Join(repo, "untracked.txt"), "keep me")
		out, err := runAccept(repo, acceptID)
		if err != nil {
			t.Fatalf("moved=%v: %v", moved, err)
		}
		if !strings.Contains(out, "Fix the code") {
			t.Errorf("output = %s", out)
		}
		if data, _ := os.ReadFile(filepath.Join(repo, "code.txt")); string(data) != "fixed" {
			t.Errorf("code.txt = %q", data)
		}
		if log := mustGit(t, repo, "log", "--format=%B"); !strings.Contains(log, "Task: "+acceptID) {
			t.Errorf("log = %s", log)
		}
		if status := mustGit(t, repo, "status", "--porcelain"); status != "?? untracked.txt" {
			t.Errorf("status = %q", status)
		}
		if branches := mustGit(t, repo, "branch", "--list", "agent/*"); branches != "" {
			t.Errorf("branch left behind: %s", branches)
		}
		if _, err := os.Stat(worktree); !os.IsNotExist(err) {
			t.Errorf("worktree left behind: %v", err)
		}
	}
}

func TestAcceptRefusesWithoutChangingAnything(t *testing.T) {
	for _, test := range []struct {
		name, id string
		passed   bool
		prepare  func(t *testing.T, repo, worktree string)
		wantErr  string
	}{
		{"failed run", acceptID, false, nil, "did not pass (tests failed)"},
		{"unknown task", "task_2", true, nil, "use the task ID that 'run' printed"},
		{"own uncommitted changes", acceptID, true, func(t *testing.T, repo, _ string) {
			writeFile(t, filepath.Join(repo, "code.txt"), "my edit")
		}, "commit or stash your own changes"},
		{"edited after the run", acceptID, true, func(t *testing.T, _, worktree string) {
			writeFile(t, filepath.Join(worktree, "code.txt"), "my improvement")
		}, "not staged"},
		{"file added after the run", acceptID, true, func(t *testing.T, _, worktree string) {
			writeFile(t, filepath.Join(worktree, "note.txt"), "note")
		}, "note.txt"},
		{"conflict", acceptID, true, func(t *testing.T, repo, _ string) {
			writeFile(t, filepath.Join(repo, "code.txt"), "different fix")
			mustGit(t, repo, "commit", "-qam", "different fix")
		}, "conflicts with"},
		{"detached checkout", acceptID, true, func(t *testing.T, repo, _ string) {
			mustGit(t, repo, "checkout", "-q", "--detach")
		}, "check out the branch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, worktree := acceptFixture(t, test.passed)
			if test.prepare != nil {
				test.prepare(t, repo, worktree)
			}
			head, status := mustGit(t, repo, "rev-parse", "HEAD"), mustGit(t, repo, "status", "--porcelain")
			before, _ := os.ReadFile(filepath.Join(repo, "code.txt"))
			work, _ := os.ReadFile(filepath.Join(worktree, "code.txt"))
			if _, err := runAccept(repo, test.id); err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
			if mustGit(t, repo, "rev-parse", "HEAD") != head || mustGit(t, repo, "status", "--porcelain") != status {
				t.Error("the caller's checkout changed")
			}
			if merge, err := git(context.Background(), repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
				t.Errorf("an unfinished merge of %s was left behind", merge)
			}
			if after, _ := os.ReadFile(filepath.Join(repo, "code.txt")); string(after) != string(before) {
				t.Errorf("code.txt changed from %q to %q", before, after)
			}
			if kept, err := os.ReadFile(filepath.Join(worktree, "code.txt")); err != nil || string(kept) != string(work) {
				t.Errorf("the run's work changed: %q, %v", kept, err)
			}
		})
	}
}

func TestAcceptLeavesTheUsersMergeAlone(t *testing.T) {
	repo, worktree := acceptFixture(t, true)
	// The user's branches conflict in mine.txt. Keeping their own version
	// resolves that, and leaves a merge that `git status --porcelain` hides.
	main := mustGit(t, repo, "symbolic-ref", "--short", "HEAD")
	mustGit(t, repo, "checkout", "-qb", "topic")
	writeFile(t, filepath.Join(repo, "mine.txt"), "topic")
	mustGit(t, repo, "add", "-A")
	mustGit(t, repo, "commit", "-qm", "topic")
	mustGit(t, repo, "checkout", "-q", main)
	writeFile(t, filepath.Join(repo, "mine.txt"), "main")
	mustGit(t, repo, "add", "-A")
	mustGit(t, repo, "commit", "-qm", "main")
	if _, err := git(context.Background(), repo, "merge", "topic"); err == nil {
		t.Fatal("the user's merge did not conflict")
	}
	refused := func(state string) {
		t.Helper()
		merge, work := mustGit(t, repo, "rev-parse", "MERGE_HEAD"), mustGit(t, worktree, "rev-parse", "HEAD")
		if _, err := runAccept(repo, acceptID); err == nil || !strings.Contains(err.Error(), "finish or abort your own merge first") {
			t.Errorf("%s: error = %v", state, err)
		}
		if after, err := git(context.Background(), repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); after != merge {
			t.Fatalf("%s: the user's merge changed from %s to %q, %v", state, merge, after, err)
		}
		if after := mustGit(t, worktree, "rev-parse", "HEAD"); after != work {
			t.Errorf("%s: the run's work was committed", state)
		}
	}
	refused("conflict")
	writeFile(t, filepath.Join(repo, "mine.txt"), "main")
	mustGit(t, repo, "add", "-A")
	if status := mustGit(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("status = %q, so this test would prove nothing", status)
	}
	refused("resolved")
	mustGit(t, repo, "commit", "-qm", "merge topic")
	if _, err := runAccept(repo, acceptID); err != nil {
		t.Fatalf("after the merge: %v", err)
	}
	if log := mustGit(t, repo, "log", "--format=%s"); !strings.Contains(log, "merge topic") || !strings.Contains(log, "Fix the code") {
		t.Errorf("log = %s", log)
	}
}

func TestAcceptForceTakesFailedRun(t *testing.T) {
	repo, _ := acceptFixture(t, false)
	if _, err := runAccept(repo, "--force", "--message", "My message", acceptID); err != nil {
		t.Fatal(err)
	}
	if subject := mustGit(t, repo, "log", "-1", "--format=%s"); subject != "My message" {
		t.Errorf("subject = %q", subject)
	}
}

func TestCommitMessage(t *testing.T) {
	if got := commitMessage("Fix it\nmore", "t1"); got != "Fix it\n\nTask: t1" {
		t.Errorf("message = %q", got)
	}
	long := strings.Repeat("é", 100)
	if got := commitMessage(long, "t1"); !strings.HasPrefix(got, strings.Repeat("é", 69)+"...\n\n"+long) {
		t.Errorf("message = %q", got)
	}
}
