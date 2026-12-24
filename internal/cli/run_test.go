package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestRunGateHelper is the test command used by the run tests. It passes only
// when the agent wrote "fixed", and leaves an artifact behind either way.
func TestRunGateHelper(t *testing.T) {
	if os.Getenv("RUN_GATE_HELPER") != "1" {
		return
	}
	_ = os.WriteFile("artifact.txt", []byte("from tests"), 0o600)
	data, _ := os.ReadFile("code.txt")
	if string(data) != "fixed" {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestRunTestsAgentChangesInSeparateWorktree(t *testing.T) {
	previous := runPollInterval
	runPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { runPollInterval = previous })
	for _, test := range []struct {
		name, write string
		status      domain.SessionStatus
		wantErr     string
	}{
		{"passing change", "fixed", domain.SessionCompleted, ""},
		{"failing change", "still broken", domain.SessionCompleted, "tests failed"},
		{"no change", "", domain.SessionCompleted, "changed nothing"},
		{"failed agent", "fixed", domain.SessionFailed, "agent session ended as failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := runTestRepository(t)
			var worktree string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := domain.SessionRunning
				if r.Method == http.MethodPost {
					var body struct{ Task domain.Task }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					worktree = body.Task.WorkingDirectory
					if test.write != "" {
						if err := os.WriteFile(filepath.Join(worktree, "code.txt"), []byte(test.write), 0o600); err != nil {
							t.Error(err)
						}
					}
					w.WriteHeader(http.StatusAccepted)
				} else {
					status = test.status
				}
				writeRunSession(w, status)
			}))
			defer server.Close()
			var out strings.Builder
			err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"--server", server.URL, "run", "--description", "fix it", "--repo", repo, "--", os.Args[0], "-test.run=^TestRunGateHelper$"})
			if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("run error = %v, want %q\n%s", err, test.wantErr, out.String())
			}
			if passed := strings.Contains(out.String(), "Result    PASSED"); passed != (test.wantErr == "") {
				t.Fatalf("output = %s", out.String())
			}
			if !strings.Contains(out.String(), "Tokens    120 (input 100") {
				t.Fatalf("tokens missing: %s", out.String())
			}
			if strings.Contains(out.String(), "artifact.txt") {
				t.Fatal("a file created by the tests was reported as the agent's change")
			}
			if data, err := os.ReadFile(filepath.Join(repo, "code.txt")); err != nil || string(data) != "broken" {
				t.Fatalf("the caller's checkout changed: %q, %v", data, err)
			}
			if status, err := git(context.Background(), repo, "status", "--porcelain"); err != nil || status != "" {
				t.Fatalf("the caller's repository is dirty: %q, %v", status, err)
			}
			if _, err := os.Stat(worktree); err != nil {
				t.Fatalf("worktree was not kept for review: %v", err)
			}
		})
	}
}

func TestRunCancellationCancelsSession(t *testing.T) {
	repo := runTestRepository(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			cancelled = true
			fmt.Fprint(w, `{"accepted":true}`)
			return
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
		} else {
			cancel()
		}
		writeRunSession(w, domain.SessionRunning)
	}))
	defer server.Close()
	err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, []string{"--server", server.URL, "run", "--description", "x", "--repo", repo, "--", os.Args[0]})
	if !errors.Is(err, context.Canceled) || !cancelled {
		t.Fatalf("error = %v, session cancelled = %v", err, cancelled)
	}
}

func TestRunRequiresTestCommand(t *testing.T) {
	err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"run", "--description", "x"})
	if err == nil || !strings.Contains(err.Error(), "TEST_COMMAND") {
		t.Fatalf("error = %v", err)
	}
}

func writeRunSession(w http.ResponseWriter, status domain.SessionStatus) {
	now := time.Now().UTC()
	_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true, "session": domain.Session{ID: "s1", TaskID: "t1", Provider: domain.ProviderCodex, Status: status, CreatedAt: now, UpdatedAt: now, Usage: &domain.TokenUsage{InputTokens: 100, OutputTokens: 20}}})
}

func runTestRepository(t *testing.T) string {
	t.Helper()
	cache := t.TempDir()
	for _, key := range []string{"LocalAppData", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(key, cache)
	}
	t.Setenv("RUN_GATE_HELPER", "1")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "code.txt"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "seed"}} {
		command := exec.Command("git", args...)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return repo
}
