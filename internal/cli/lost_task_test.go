package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
)

// lostTaskServer loses the connection of the first task that it receives.
type lostTaskServer struct {
	*httptest.Server
	mu        sync.Mutex
	posts     int
	taskID    string
	cancelled bool
}

// newLostTaskServer calls lose for the first task. After that, a server that is
// still there knows a session for the task if known is set.
func newLostTaskServer(t *testing.T, known bool, retry int, lose func(*lostTaskServer)) *lostTaskServer {
	s := &lostTaskServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.URL.Path == "/health":
			fmt.Fprint(w, `{"status":"ok"}`)
		case r.URL.Path == "/api/v1/providers":
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			var body struct{ Task struct{ ID string } }
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.posts, s.taskID = s.posts+1, body.Task.ID
			if s.posts > 1 && retry != 0 {
				w.WriteHeader(retry)
				fmt.Fprint(w, `{"error":{"code":"busy","message":"try later"}}`)
				return
			}
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = connection.(*net.TCPConn).SetLinger(0)
			lose(s)
			connection.Close()
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			s.cancelled = true
			fmt.Fprint(w, `{"accepted":true}`)
		case known:
			fmt.Fprint(w, `{"sessions":[{"id":"ses_lost"}]}`)
		default:
			fmt.Fprint(w, `{"sessions":[]}`)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// startCommands start a task in both ways.
func startCommands(t *testing.T) map[string][]string {
	repo := runTestRepository(t)
	return map[string][]string{
		"task create": {"task", "create", "--description", "x", "--workdir", repo},
		"run":         {"run", "--description", "x", "--repo", repo, "--", os.Args[0], "-test.run=^$"},
	}
}

func runLost(url string, args []string) error {
	return Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"--server", url}, args...))
}

func TestLostTaskWarnsThatTheAgentMayStillRun(t *testing.T) {
	for name, args := range startCommands(t) {
		t.Run(name, func(t *testing.T) {
			s := newLostTaskServer(t, true, 0, func(s *lostTaskServer) { _ = s.Config.Close() })
			err := runLost(s.URL, args)
			s.mu.Lock()
			defer s.mu.Unlock()
			if err == nil || errors.Is(err, client.ErrUnreachable) {
				t.Fatalf("error = %v", err)
			}
			for _, want := range []string{"may still be running and using tokens", s.taskID, "agent-orchestrator session list --json", "unreachable"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q is missing in: %v", want, err)
				}
			}
			if s.posts != 1 || s.taskID == "" {
				t.Errorf("the server received %d tasks", s.posts)
			}
		})
	}
}

func TestLostTaskIsStoppedOnceTheServerAnswers(t *testing.T) {
	for name, args := range startCommands(t) {
		for state, known := range map[string]bool{"started": true, "never started": false} {
			for _, retry := range []int{0, http.StatusTooManyRequests} {
				t.Run(fmt.Sprintf("%s/%s/%d", name, state, retry), func(t *testing.T) {
					s := newLostTaskServer(t, known, retry, func(*lostTaskServer) {})
					err := runLost(s.URL, args)
					s.mu.Lock()
					defer s.mu.Unlock()
					if err == nil || strings.Contains(err.Error(), "may still be running") {
						t.Fatalf("error = %v", err)
					}
					if s.cancelled != known {
						t.Errorf("cancelled = %t, want %t: %v", s.cancelled, known, err)
					}
				})
			}
		}
	}
}

func TestRefusedTaskHasNoFalseWarning(t *testing.T) {
	var gone *httptest.Server
	gone = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			fmt.Fprint(w, `{"status":"ok"}`)
			return
		}
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, `{"providers":[{"name":"codex","available":true}]}`)
		_ = gone.Listener.Close()
	}))
	defer gone.Close()
	commands := startCommands(t)
	// run first, because its preliminary requests need the server.
	for _, name := range []string{"run", "task create"} {
		err := runLost(gone.URL, commands[name])
		if !errors.Is(err, client.ErrUnreachable) || !strings.Contains(err.Error(), "agent-orchestrator serve") || strings.Contains(err.Error(), "may still be running") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestSessionListJSONNamesTheTask(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"sessions":[{"id":"ses_1","task_id":"task_lost","status":"running"}]}`)
	}))
	defer server.Close()
	var out bytes.Buffer
	if err := (Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}).Run(context.Background(), []string{"--server", server.URL, "session", "list", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "task_lost") || !strings.Contains(out.String(), "ses_1") {
		t.Errorf("output = %s", &out)
	}
}
