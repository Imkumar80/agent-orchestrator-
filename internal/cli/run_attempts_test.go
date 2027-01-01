package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// fakeAttempt is what the fake server's agent does for one attempt.
type fakeAttempt struct {
	write   string
	status  domain.SessionStatus // How the session ends; empty means completed.
	noUsage bool
	refuse  string // Answer to the start request instead of a session.
}

// runAttempts runs a task against scripted attempts. It returns the output, the
// logged record and the task IDs that the server received.
func runAttempts(t *testing.T, repo string, attempts []fakeAttempt, test []string, flags ...string) (string, runRecord, []domain.TaskID, error) {
	t.Helper()
	previous := runPollInterval
	runPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { runPollInterval = previous })
	var tasks []domain.TaskID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			fmt.Fprint(w, `{"status":"ok"}`)
			return
		case r.URL.Path == "/api/v1/providers":
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
			return
		case strings.HasSuffix(r.URL.Path, "/events"):
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var body struct{ Task domain.Task }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			tasks = append(tasks, body.Task.ID)
			if len(tasks) > len(attempts) {
				t.Error("too many attempts")
				http.Error(w, "{}", http.StatusBadRequest)
				return
			}
			attempt := attempts[len(tasks)-1]
			if attempt.refuse != "" {
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, attempt.refuse)
				return
			}
			if attempt.write != "" {
				writeFile(t, filepath.Join(body.Task.WorkingDirectory, "code.txt"), attempt.write)
			}
			w.WriteHeader(http.StatusAccepted)
		}
		attempt := attempts[len(tasks)-1]
		now := time.Now().UTC()
		session := domain.Session{ID: domain.SessionID(fmt.Sprintf("s%d", len(tasks))), TaskID: tasks[len(tasks)-1], Provider: domain.ProviderCodex, Status: domain.SessionRunning, CreatedAt: now, UpdatedAt: now}
		if r.Method != http.MethodPost {
			session.Status = domain.SessionCompleted
			if attempt.status != "" {
				session.Status = attempt.status
			}
			if !attempt.noUsage {
				session.Usage = &domain.TokenUsage{InputTokens: int64(100 * len(tasks)), OutputTokens: 20}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true, "session": session})
	}))
	defer server.Close()
	var out strings.Builder
	args := append([]string{"--server", server.URL, "run", "--description", "fix it", "--repo", repo}, flags...)
	runErr := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append(append(args, "--"), test...))
	lines := strings.Split(strings.TrimSpace(readRunLog(t)), "\n")
	var record runRecord
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &record); err != nil {
		t.Fatalf("%v: %q", err, lines)
	}
	return out.String(), record, tasks, runErr
}

func runLogPath(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cache, "agent-orchestrator", "runs.jsonl")
}

func readRunLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(runLogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunRecordsEachAttempt(t *testing.T) {
	gate := []string{os.Args[0], "-test.run=^TestRunGateHelper$"}
	broken := filepath.Join(t.TempDir(), "broken.exe") // Found, but not a program.
	if err := os.WriteFile(broken, []byte("no program"), 0o700); err != nil {
		t.Fatal(err)
	}
	const notStarted = `{"error":{"code":"provider_start_failed","message":"no start","session_id":"failed-1"}}`
	for _, test := range []struct {
		name     string
		attempts []fakeAttempt
		command  []string
		flags    []string
		want     []string // session, agent outcome, verification, input tokens, start of the reason
		passed   bool
		known    bool
	}{
		{"second attempt passes", []fakeAttempt{{write: "bad"}, {write: "fixed"}}, gate, nil,
			[]string{"s1 completed failed 100 tests failed: exit status 1", "s2 completed passed 200 "}, true, true},
		{"both attempts fail", []fakeAttempt{{write: "bad"}, {write: "worse"}}, gate, nil,
			[]string{"s1 completed failed 100 tests failed", "s2 completed failed 200 tests failed"}, false, true},
		{"agent fails", []fakeAttempt{{write: "fixed", status: domain.SessionFailed}}, gate, nil,
			[]string{"s1 failed not_run 100 agent session ended as failed"}, false, true},
		{"agent changes nothing", []fakeAttempt{{}}, gate, nil,
			[]string{"s1 completed not_run 100 the agent changed nothing"}, false, true},
		{"test command cannot start", []fakeAttempt{{write: "fixed"}}, []string{broken}, nil,
			[]string{"s1 completed not_run 100 the test command did not finish"}, false, true},
		{"usage not reported", []fakeAttempt{{write: "bad", noUsage: true}, {write: "fixed"}}, gate, nil,
			[]string{"s1 completed failed null tests failed", "s2 completed passed 200 "}, true, false},
		{"budget used up", []fakeAttempt{{write: "bad"}}, gate, []string{"--budget", "120"},
			[]string{"s1 completed failed 100 tests failed: exit status 1; stopped at the token budget"}, false, true},
		{"start refused with a session", []fakeAttempt{{refuse: notStarted}}, gate, nil,
			[]string{"failed-1 not_started not_run null start attempt 1"}, false, false},
		{"retry refused without a session", []fakeAttempt{{write: "bad"}, {refuse: `{"error":{"code":"x","message":"no"}}`}}, gate, nil,
			[]string{"s1 completed failed 100 tests failed", "null not_started not_run null start attempt 2"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, record, tasks, err := runAttempts(t, runTestRepository(t), test.attempts, test.command, append([]string{"--attempts", "2"}, test.flags...)...)
			if (err == nil) != test.passed || record.Passed != test.passed || record.TokensKnown != test.known {
				t.Fatalf("error = %v, record = %+v\n%s", err, record, out)
			}
			if record.Attempts != len(test.want) || len(record.AttemptResults) != len(test.want) || len(tasks) != len(test.want) || record.TaskID != tasks[0] {
				t.Fatalf("tasks = %v, record = %+v", tasks, record)
			}
			for i, got := range record.AttemptResults {
				session, tokens := "null", "null"
				if got.SessionID != nil {
					session = string(*got.SessionID)
				}
				if got.Usage != nil {
					tokens = fmt.Sprint(got.Usage.InputTokens)
				}
				if text := strings.Join([]string{session, got.AgentOutcome, got.Verification, tokens, got.Reason}, " "); !strings.HasPrefix(text, test.want[i]) {
					t.Errorf("attempt %d = %q, want %q", i+1, text, test.want[i])
				}
				if got.Attempt != i+1 || got.TaskID != tasks[i] || (got.Verification == "passed") != (got.Reason == "") {
					t.Errorf("attempt %d = %+v, tasks %v", i+1, got, tasks)
				}
				if line := fmt.Sprintf("Attempt %d: NOT PASSED — %s", i+1, got.Reason); strings.Contains(out, line) != (got.Verification != "passed") {
					t.Errorf("output for attempt %d:\n%s", i+1, out)
				}
			}
			if last := record.AttemptResults[len(record.AttemptResults)-1]; last.Reason != record.Error {
				t.Errorf("run error = %q, last attempt = %q", record.Error, last.Reason)
			}
			// Unavailable values are written as null, not left out.
			if log := readRunLog(t); strings.Count(log, `"session_id":`) != len(tasks) || strings.Count(log, `"usage":`) != len(tasks) {
				t.Errorf("log = %s", log)
			}
		})
	}
}

func TestRunRecordsAnAttemptWhoseEndIsUnknown(t *testing.T) {
	repo := runTestRepository(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			fmt.Fprint(w, `{"status":"ok"}`)
		case r.URL.Path == "/api/v1/providers":
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			fmt.Fprint(w, `{"accepted":true}`)
		default:
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusAccepted)
			} else {
				cancel()
			}
			writeRunSession(w, domain.SessionRunning)
		}
	}))
	defer server.Close()
	if err := (Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}).Run(ctx, []string{"--server", server.URL, "run", "--description", "x", "--repo", repo, "--", os.Args[0]}); err == nil {
		t.Fatal("no error")
	}
	var record runRecord
	if err := json.Unmarshal([]byte(readRunLog(t)), &record); err != nil {
		t.Fatal(err)
	}
	if len(record.AttemptResults) != 1 || record.Passed || record.TokensKnown {
		t.Fatalf("record = %+v", record)
	}
	// The usage seen while running is not final, so it is not recorded.
	if got := record.AttemptResults[0]; *got.SessionID != "s1" || got.AgentOutcome != "unknown" || got.Verification != "not_run" || got.Usage != nil {
		t.Errorf("attempt = %+v", got)
	}
}

func TestAcceptFollowsTheFinalResultOfARun(t *testing.T) {
	for _, passes := range []bool{true, false} {
		repo := runTestRepository(t)
		for _, setting := range [][]string{{"user.name", "t"}, {"user.email", "t@example.invalid"}, {"commit.gpgsign", "false"}} {
			mustGit(t, repo, "config", setting[0], setting[1])
		}
		second := map[bool]string{true: "fixed", false: "worse"}[passes]
		_, record, tasks, _ := runAttempts(t, repo, []fakeAttempt{{write: "bad"}, {write: second}}, []string{os.Args[0], "-test.run=^TestRunGateHelper$"}, "--attempts", "2")
		// A retry's own task ID does not name a run.
		if _, err := runAccept(repo, string(tasks[1])); err == nil {
			t.Error("accepted a retry's task ID")
		}
		if _, err := runAccept(repo, string(record.TaskID)); (err == nil) != passes || !passes && !strings.Contains(err.Error(), "did not pass (tests failed") {
			t.Errorf("passes = %t: accept error = %v", passes, err)
		}
	}
}

// The first two lines are what versions without attempt results wrote.
func TestOldRunLogLinesRemainReadable(t *testing.T) {
	const old = `{"time":"2026-12-24T23:45:29Z","task_id":"task_1","repository":"C:/r","commit":"c","description":"Fix the code","provider":"codex","context":false,"context_tokens_estimate":0,"attempts":2,"seconds":38,"total_tokens":120,"new_input_tokens":100,"cached_input_tokens":0,"output_tokens":20,"tokens_known":true,"passed":true}
{"time":"2026-12-24T23:46:29Z","task_id":"task_0","repository":"C:/r","commit":"c","description":"d","provider":"codex","context":false,"context_tokens_estimate":0,"attempts":1,"seconds":1,"total_tokens":0,"new_input_tokens":0,"cached_input_tokens":0,"output_tokens":0,"tokens_known":true,"passed":false,"error":"tests failed: exit status 1"}
`
	repo, _ := acceptFixture(t, true)
	writeFile(t, runLogPath(t), old)
	if err := appendRunRecord(runLogPath(t), runRecord{TaskID: "task_new", Attempts: 1, AttemptResults: []attemptRecord{{Attempt: 1, TaskID: "task_new"}}}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][3]any{"task_1": {2, true, 0}, "task_0": {1, false, 0}, "task_new": {1, false, 1}} {
		record, found, err := findRunRecord(runLogPath(t), id)
		if err != nil || !found || [3]any{record.Attempts, record.Passed, len(record.AttemptResults)} != want {
			t.Errorf("%s: %+v, %t, %v", id, record, found, err)
		}
	}
	if _, err := runAccept(repo, acceptID); err != nil {
		t.Errorf("a run recorded by an older version was refused: %v", err)
	}
}
