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
	"unicode/utf8"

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
		fmt.Println("helper says broken")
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
				if r.URL.Path == "/health" {
					fmt.Fprint(w, `{"status":"ok"}`)
					return
				}
				if r.URL.Path == "/api/v1/providers" {
					fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
					return
				}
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
			err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"--server", server.URL, "run", "--description", "fix it", "--repo", repo, "--attempts", "1", "--", os.Args[0], "-test.run=^TestRunGateHelper$"})
			if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("run error = %v, want %q\n%s", err, test.wantErr, out.String())
			}
			if passed := strings.Contains(out.String(), "Result    PASSED"); passed != (test.wantErr == "") {
				t.Fatalf("output = %s", out.String())
			}
			if !strings.Contains(out.String(), "Tokens    120 (new input 100") {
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
		if r.URL.Path == "/health" {
			fmt.Fprint(w, `{"status":"ok"}`)
			return
		}
		if r.URL.Path == "/api/v1/providers" {
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
			return
		}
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

func TestRunRetries(t *testing.T) {
	previous := runPollInterval
	runPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { runPollInterval = previous })
	for _, test := range []struct {
		name         string
		continuation bool
		writes       []string // code.txt content written by each attempt
		flags        []string
		wantModels   []string
		wantErr      string
		wantTokens   string
	}{
		{"continues the session", true, []string{"bad", "fixed"}, nil, []string{"", ""}, "", "Tokens    240 "},
		{"starts again without continuation", false, []string{"bad", "fixed"}, nil, []string{"", ""}, "", "Tokens    240 "},
		{"last attempt uses the strong model", true, []string{"bad", "bad", "fixed"}, []string{"--model", "cheap", "--strong-model", "strong"}, []string{"cheap", "cheap", "strong"}, "", "Tokens    360 "},
		{"stops after the last attempt", true, []string{"bad", "bad"}, []string{"--attempts", "2"}, []string{"", ""}, "tests failed", "Tokens    240 "},
		{"stops at the budget", true, []string{"bad", "bad"}, []string{"--budget", "240"}, []string{"", ""}, "token budget (240 of 240 used)", "Tokens    240 "},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := runTestRepository(t)
			var tasks []map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					fmt.Fprint(w, `{"status":"ok"}`)
					return
				}
				if r.URL.Path == "/api/v1/providers" {
					fmt.Fprintf(w, `{"providers":[{"name":"codex","available":true,"capabilities":{"continuation":%t}}]}`, test.continuation)
					return
				}
				if r.Method != http.MethodPost {
					writeRunSession(w, domain.SessionCompleted)
					return
				}
				var body struct{ Task map[string]string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				tasks = append(tasks, body.Task)
				if len(tasks) > len(test.writes) {
					t.Error("too many attempts")
					http.Error(w, "{}", http.StatusBadRequest)
					return
				}
				if _, err := os.Stat(filepath.Join(body.Task["working_directory"], "artifact.txt")); err == nil {
					t.Error("a file created by the previous tests was left for the agent")
				}
				if err := os.WriteFile(filepath.Join(body.Task["working_directory"], "code.txt"), []byte(test.writes[len(tasks)-1]), 0o600); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusAccepted)
				writeRunSession(w, domain.SessionRunning)
			}))
			defer server.Close()
			var out strings.Builder
			args := append([]string{"--server", server.URL, "run", "--description", "fix it", "--repo", repo}, test.flags...)
			err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append(args, "--", os.Args[0], "-test.run=^TestRunGateHelper$"))
			if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("run error = %v, want %q\n%s", err, test.wantErr, out.String())
			}
			if len(tasks) != len(test.wantModels) || !strings.Contains(out.String(), test.wantTokens) {
				t.Fatalf("attempts = %d, want %d\n%s", len(tasks), len(test.wantModels), out.String())
			}
			for i, task := range tasks {
				if task["model"] != test.wantModels[i] {
					t.Errorf("attempt %d model = %q, want %q", i+1, task["model"], test.wantModels[i])
				}
				if i == 0 {
					continue
				}
				if !strings.Contains(task["description"], "helper says broken") {
					t.Errorf("retry did not include the test output: %q", task["description"])
				}
				if (task["continue_session_id"] == "s1") != test.continuation || strings.Contains(task["description"], "Task: fix it") == test.continuation {
					t.Errorf("retry task = %v", task)
				}
			}
		})
	}
}

func TestClipKeepsStartAndEnd(t *testing.T) {
	got := clip("START"+strings.Repeat("é", 5000)+"END", 300)
	if !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "END") || len(got) > 350 || !utf8.ValidString(got) {
		t.Fatalf("clip = %q", got)
	}
	if clip("short", 300) != "short" {
		t.Fatal("short output changed")
	}
}

func TestTestPathDetection(t *testing.T) {
	for path, want := range map[string]bool{
		"sum_test.go": true, "tests/api.py": true, "test_api.py": true, "src/app.spec.ts": true, "src/FooTest.java": true, "pkg/testdata/a.json": true,
		"latest.go": false, "internal/workspace/inspect.go": false, "contest.py": false, "src/spectrum.ts": false,
	} {
		if testPath.MatchString(path) != want {
			t.Errorf("testPath(%q) = %v, want %v", path, !want, want)
		}
	}
}

func TestRunRequiresTestCommand(t *testing.T) {
	err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"run", "--description", "x"})
	if err == nil || !strings.Contains(err.Error(), "TEST_COMMAND") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunUnreachableServerCreatesNoWorktree(t *testing.T) {
	repo := runTestRepository(t)
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"--server", server.URL, "run", "--description", "x", "--repo", repo, "--", "true"})
	if err == nil || !strings.Contains(err.Error(), server.URL) || !strings.Contains(err.Error(), "agent-orchestrator serve") {
		t.Fatalf("error = %v", err)
	}
	cache, cacheErr := os.UserCacheDir()
	if cacheErr != nil {
		t.Fatal(cacheErr)
	}
	if _, statErr := os.Stat(filepath.Join(cache, "agent-orchestrator", "worktrees")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree directory exists after failed preflight: %v", statErr)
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

func TestRunStopsAgentAtBudget(t *testing.T) {
	previous := runPollInterval
	runPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { runPollInterval = previous })
	repo := runTestRepository(t)
	polls, cancels := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			fmt.Fprint(w, `{"status":"ok"}`)
		case r.URL.Path == "/api/v1/providers":
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
		case strings.HasSuffix(r.URL.Path, "/events"):
			http.NotFound(w, r) // Requested alongside the polls counted below.
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			cancels++
			fmt.Fprint(w, `{"accepted":true}`)
		case r.Method == http.MethodPost:
			var body struct{ Task domain.Task }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if err := os.WriteFile(filepath.Join(body.Task.WorkingDirectory, "code.txt"), []byte("fixed"), 0o600); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
			writeRunSession(w, domain.SessionRunning)
		default:
			polls++
			status := domain.SessionRunning
			if cancels > 0 {
				status = domain.SessionInterrupted
			}
			// 40 tokens per poll: 40, 80, 120, ...
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(map[string]any{"session": domain.Session{ID: "s1", TaskID: "t1", Provider: domain.ProviderCodex, Status: status, CreatedAt: now, UpdatedAt: now, Usage: &domain.TokenUsage{InputTokens: int64(40 * min(polls, 3))}}})
		}
	}))
	defer server.Close()
	var out strings.Builder
	err := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), []string{"--server", server.URL, "run", "--description", "x", "--repo", repo, "--budget", "100", "--", os.Args[0], "-test.run=^TestRunGateHelper$"})
	if err == nil || !strings.Contains(err.Error(), "stopped at the token budget (120 of 100 used)") {
		t.Fatalf("error = %v", err)
	}
	if cancels != 1 || strings.Contains(out.String(), "Testing:") || !strings.Contains(out.String(), "+fixed") || !strings.Contains(out.String(), "NOT PASSED") {
		t.Fatalf("cancels = %d, output = %s", cancels, out.String())
	}
}

func TestRunContextIsOptionalAndRecorded(t *testing.T) {
	previous := runPollInterval
	runPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { runPollInterval = previous })
	for _, test := range []struct {
		name, description string
		flags             []string
		wantFile          bool
	}{
		{"off by default", "fix code.txt", nil, false},
		{"on", "fix code.txt", []string{"--context"}, true},
		{"on, nothing found", "fix it", []string{"--context"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := runTestRepository(t)
			var tasks []map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/health":
					fmt.Fprint(w, `{"status":"ok"}`)
				case r.URL.Path == "/api/v1/providers":
					fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
				case r.Method == http.MethodPost:
					var body struct{ Task map[string]string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					tasks = append(tasks, body.Task)
					content := []string{"bad", "fixed"}[min(len(tasks)-1, 1)]
					if err := os.WriteFile(filepath.Join(body.Task["working_directory"], "code.txt"), []byte(content), 0o600); err != nil {
						t.Error(err)
					}
					w.WriteHeader(http.StatusAccepted)
					writeRunSession(w, domain.SessionRunning)
				default:
					writeRunSession(w, domain.SessionCompleted)
				}
			}))
			defer server.Close()
			var out strings.Builder
			args := append([]string{"--server", server.URL, "run", "--description", test.description, "--repo", repo}, test.flags...)
			if err := (Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}).Run(context.Background(), append(args, "--", os.Args[0], "-test.run=^TestRunGateHelper$")); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if len(tasks) != 2 || strings.Contains(tasks[0]["context"], "--- code.txt lines 1-1\nbroken") != test.wantFile || tasks[1]["context"] != "" {
				t.Fatalf("tasks = %v", tasks)
			}
			if tasks[0]["description"] != test.description {
				t.Errorf("description changed: %q", tasks[0]["description"])
			}
			cache, err := os.UserCacheDir()
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(cache, "agent-orchestrator", "runs.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var record runRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatalf("log is not one JSON line: %v: %s", err, data)
			}
			if record.Context != (test.flags != nil) || (record.ContextTokens > 0) != test.wantFile || (len(record.ContextFiles) == 1) != test.wantFile ||
				!record.Passed || record.Attempts != 2 || record.TotalTokens != 240 || record.NewInput != 200 || record.OutputTokens != 40 || !record.TokensKnown {
				t.Errorf("record = %+v", record)
			}
		})
	}
}
