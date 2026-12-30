package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHelpVersionAndServerURLConfiguration(t *testing.T) {
	var out strings.Builder
	r := Runner{Out: &out, Err: io.Discard, LookupEnv: func(key string) (string, bool) {
		if key == "ORCHESTRATOR_SERVER_URL" {
			return "http://example.invalid", true
		}
		return "", false
	}}
	if err := r.Run(context.Background(), nil); err != nil || !strings.Contains(out.String(), "session logs") || !strings.Contains(out.String(), "tui") {
		t.Fatalf("help = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := r.Run(context.Background(), []string{"version"}); err != nil || !strings.Contains(out.String(), Version) {
		t.Fatalf("version=%q err=%v", out.String(), err)
	}
	out.Reset()
	if err := r.Run(context.Background(), []string{"doctor"}); err == nil || !strings.Contains(err.Error(), "example.invalid") {
		t.Fatalf("doctor should use environment URL, got %v", err)
	}
}

func TestServeHelpDoesNotStartServer(t *testing.T) {
	for _, helpArg := range []string{"--help", "-h"} {
		t.Run(helpArg, func(t *testing.T) {
			var out strings.Builder
			started := false
			r := Runner{
				Out: &out, Err: io.Discard,
				runServer: func(context.Context) error { started = true; return nil },
			}
			if err := r.Run(context.Background(), []string{"serve", helpArg}); err != nil {
				t.Fatalf("serve help error = %v", err)
			}
			if started {
				t.Fatal("serve help invoked server startup")
			}
			if !strings.Contains(out.String(), "Usage: agent-orchestrator serve") {
				t.Fatalf("serve help output = %q", out.String())
			}
		})
	}
}

func TestServeWithoutHelpInvokesServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := false
	r := Runner{runServer: func(got context.Context) error {
		called = got == ctx
		return nil
	}}
	if err := r.Run(ctx, []string{"serve"}); err != nil {
		t.Fatalf("serve error = %v", err)
	}
	if !called {
		t.Fatal("normal serve did not invoke server startup with its context")
	}
}

func TestTaskCreateAndValidation(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/tasks" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		requestTask := received["task"].(map[string]any)
		if requestTask["provider"] == "opencode" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"provider_unavailable","message":"The requested provider is not enabled."}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"accepted":true,"session":{"id":"sess_1","task_id":"task_1","provider":"codex","status":"running","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}`)
	}))
	defer server.Close()
	var out strings.Builder
	r := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}
	if err := r.Run(context.Background(), []string{"--server", server.URL, "task", "create", "--description", "Analyze", "--workdir", ".", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"accepted": true`) || !strings.Contains(out.String(), "sess_1") {
		t.Fatalf("output=%q", out.String())
	}
	task := received["task"].(map[string]any)
	if task["working_directory"] == "." || task["created_at"] != nil {
		t.Fatalf("request task=%#v", task)
	}
	if err := r.Run(context.Background(), []string{"task", "create", "--provider", "codex"}); err == nil {
		t.Fatal("missing description should fail")
	}
	if err := r.Run(context.Background(), []string{"--server", server.URL, "task", "create", "--description", "x", "--provider", "opencode"}); err == nil || !strings.Contains(err.Error(), "provider is not enabled") {
		t.Fatalf("unsupported provider error=%v", err)
	}
}

func TestSessionProviderDoctorCommands(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/diagnostics", "/api/v1/diagnostics/probe":
			_, _ = io.WriteString(w, `{"server":{"state":"healthy"},"database":{"state":"accessible"},"workspace":{"state":"accessible"},"daemon":{"state":"running"},"ready":true}`)
		case "/health":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/api/v1/sessions":
			_, _ = io.WriteString(w, `{"sessions":[]}`)
		case "/api/v1/providers":
			_, _ = io.WriteString(w, `{"providers":[{"name":"codex","available":true},{"name":"hermes","available":false}]}`)
		case "/api/v1/sessions/s1":
			_, _ = io.WriteString(w, `{"session":{"id":"s1","task_id":"t1","provider":"codex","status":"failed","error":{"code":"provider_execution_failed","message":"provider execution failed: The model is not supported"},"created_at":"`+now+`","updated_at":"`+now+`"}}`)
		case "/api/v1/sessions/s1/cancel":
			_, _ = io.WriteString(w, `{"already_terminal":true,"session":{"id":"s1","status":"completed"}}`)
		case "/api/v1/sessions/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"session_not_found","message":"The session was not found."}}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, args := range [][]string{{"session", "get", "s1"}, {"session", "cancel", "s1"}, {"session", "list"}, {"provider", "list"}, {"doctor"}} {
		var out strings.Builder
		r := Runner{Out: &out, Err: io.Discard, LookupEnv: func(key string) (string, bool) {
			if key == "ORCHESTRATOR_SERVER_URL" {
				return server.URL, true
			}
			return "", false
		}}
		if err := r.Run(context.Background(), args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
		if len(args) == 3 && args[0] == "session" && args[1] == "get" && !strings.Contains(out.String(), "Error        provider execution failed: The model is not supported") {
			t.Errorf("session get output=%q", out.String())
		}
	}
	var out strings.Builder
	r := Runner{Out: &out, Err: io.Discard, LookupEnv: func(key string) (string, bool) {
		if key == "ORCHESTRATOR_SERVER_URL" {
			return server.URL, true
		}
		return "", false
	}}
	if err := r.Run(context.Background(), []string{"session", "get", "missing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing session error=%v", err)
	}
}

func TestMemoryCommandsUseHTTPAPI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/memories":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["content"] != "shared fact" {
				t.Errorf("create request=%#v", body)
			}
			_, _ = io.WriteString(w, `{"memory":{"id":"mem_1","scope":"global","type":"semantic","content":"shared fact","source":"user","confidence":1,"importance":3,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}`)
		case "POST /api/v1/memories/search":
			_, _ = io.WriteString(w, `{"results":[]}`)
		case "GET /api/v1/memories/mem_1":
			_, _ = io.WriteString(w, `{"memory":{"id":"mem_1","scope":"global","type":"semantic","content":"shared fact","source":"user","confidence":1,"importance":3,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}`)
		case "POST /api/v1/memories/mem_1/archive":
			_, _ = io.WriteString(w, `{"memory":{"id":"mem_1","scope":"global","type":"semantic","content":"shared fact","source":"user","confidence":1,"importance":3,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}`)
		case "DELETE /api/v1/memories/mem_1":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected memory API request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	r := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	for _, args := range [][]string{{"memory", "create", "--content", "shared fact"}, {"memory", "get", "mem_1"}, {"memory", "search", "--query", "fact"}, {"memory", "archive", "mem_1"}, {"memory", "delete", "mem_1"}} {
		if err := r.Run(context.Background(), append([]string{"--server", server.URL}, args...)); err != nil {
			t.Fatalf("Run(%v): %v", args, err)
		}
	}
}

func TestLogsStreamsMultipleEventsAndStopsOnDisconnect(t *testing.T) {
	streamClosed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, event := range []string{"event: provider.output\ndata: {\"id\":\"1\",\"type\":\"provider.output\",\"payload\":{\"n\":1}}\n\n", "event: process.completed\ndata: {\"id\":\"2\",\"type\":\"process.completed\",\"payload\":{\"status\":\"completed\"}}\n\n"} {
			if _, err := io.WriteString(w, event); err != nil {
				return
			}
			flusher.Flush()
		}
		<-r.Context().Done()
		close(streamClosed)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	out := &signalWriter{changed: make(chan struct{}, 8)}
	r := Runner{Out: out, Err: io.Discard, LookupEnv: func(key string) (string, bool) {
		if key == "ORCHESTRATOR_SERVER_URL" {
			return server.URL, true
		}
		return "", false
	}}
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, []string{"session", "logs", "s1"}) }()
	deadline := time.After(3 * time.Second)
	for !strings.Contains(out.String(), "process.completed") {
		select {
		case <-deadline:
			t.Fatalf("events not displayed: %s", out.String())
		case <-out.changed:
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("logs result=%v", err)
	}
	select {
	case <-streamClosed:
	case <-time.After(time.Second):
		t.Fatal("event response did not close after cancellation")
	}
}

func TestLogsEscapeTerminalControls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: provider.output\ndata: {\"id\":\"1\",\"type\":\"provider.output\",\"payload\":{\"text\":\"\u009b2J \u009d0;x \u202e \u007f नमस्ते é 你好 🙂\"}}\n\n")
	}))
	defer server.Close()
	var out strings.Builder
	r := Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}
	_ = r.Run(context.Background(), []string{"--server", server.URL, "session", "logs", "s1"})
	if want := `{"text":"\u009b2J \u009d0;x \u202e \u007f नमस्ते é 你好 🙂"}`; !strings.Contains(out.String(), want) {
		t.Errorf("logs = %+q, want %+q in them", out.String(), want)
	}
}

func emptyEnv(string) (string, bool) { return "", false }

type signalWriter struct {
	mu      sync.Mutex
	value   strings.Builder
	changed chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.value.Write(p)
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
	return n, err
}
func (w *signalWriter) String() string { w.mu.Lock(); defer w.mu.Unlock(); return w.value.String() }
