package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/orchestrator"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
)

func TestHealthEndpoint(t *testing.T) {
	handler, _, _, _ := newTestHandler(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("health response status/header = %d/%q", response.Code, response.Header().Get("Content-Type"))
	}
	if response.Body.String() != "{\"status\":\"ok\"}\n" {
		t.Fatalf("health response = %q", response.Body.String())
	}
}

func TestCreateTaskAcceptedAndUsesApplicationContext(t *testing.T) {
	handler, coordinator, _, _ := newTestHandler(t)
	request := taskRequest(t, map[string]any{
		"id": "task-123", "description": "Analyze this codebase", "provider": "codex",
		"working_directory": filepath.Clean(t.TempDir()),
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("POST status = %d, body %s", response.Code, response.Body)
	}
	var body taskResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Accepted || body.Session.ID == "" || body.Session.Status != domain.SessionRunning {
		t.Fatalf("task response = %#v", body)
	}
	coordinator.mu.Lock()
	defer coordinator.mu.Unlock()
	if coordinator.task.ID != "task-123" || coordinator.task.CreatedAt.IsZero() {
		t.Fatalf("coordinator received task = %#v", coordinator.task)
	}
	if coordinator.ctx != context.Background() {
		t.Fatal("expected app execution context, not the short-lived HTTP request context")
	}
}

func TestCreateTaskRejectsMalformedAndInvalidRequests(t *testing.T) {
	handler, _, _, _ := newTestHandler(t)
	cases := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantCode    string
	}{
		{"invalid JSON", "application/json", `{"task":`, http.StatusBadRequest, "invalid_request"},
		{"unknown field", "application/json", `{"task":{"id":"x","extra":true}}`, http.StatusBadRequest, "invalid_request"},
		{"wrong content type", "text/plain", `{}`, http.StatusBadRequest, "invalid_request"},
		{"invalid task", "application/json", `{"task":{"id":"x","description":" ","provider":"codex","working_directory":"C:/repo"}}`, http.StatusBadRequest, "invalid_request"},
		{"unsupported provider", "application/json", `{"task":{"id":"x","description":"do work","provider":"Not valid","working_directory":"C:/repo"}}`, http.StatusUnprocessableEntity, "unsupported_provider"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.contentType)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.wantStatus, response.Body)
			}
			assertErrorCode(t, response, test.wantCode)
		})
	}
}

func TestCreateTaskProviderAndStartupFailures(t *testing.T) {
	handler, coordinator, _, _ := newTestHandler(t)
	coordinator.err = providers.ErrProviderNotFound
	coordinator.session = domain.Session{ID: "ses-failed", Status: domain.SessionFailed}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, taskRequest(t, validTaskInput(t)))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing provider status = %d, want 503", response.Code)
	}
	assertErrorCode(t, response, "provider_unavailable")

	coordinator.err = errors.New("provider failure includes secret details")
	coordinator.session = domain.Session{ID: "ses-failed", Status: domain.SessionFailed}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, taskRequest(t, validTaskInput(t)))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("startup failure status = %d, want 502", response.Code)
	}
	var body errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "provider_start_failed" || body.Error.SessionID != "ses-failed" || strings.Contains(response.Body.String(), "secret details") {
		t.Fatalf("startup error response = %s", response.Body)
	}
}

// The server, not the agent, may have failed. Only the log can tell them apart.
func TestCreateTaskLogsWhyTheStartFailed(t *testing.T) {
	var logged bytes.Buffer
	handler, coordinator, _, _ := newTestHandlerWithLogger(t, slog.New(slog.NewJSONHandler(&logged, nil)))
	coordinator.session = domain.Session{ID: "ses-1", Status: domain.SessionFailed, Error: &domain.ErrorInfo{Code: "session_persist_failed", Message: "could not persist the session"}}
	coordinator.err = errors.New("update SQLite session: disk is full, api_key=SECRETSENTINEL123")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, taskRequest(t, validTaskInput(t)))
	if response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "disk is full") {
		t.Fatalf("response = %d %s", response.Code, response.Body)
	}
	for _, want := range []string{"disk is full", `"error_code":"session_persist_failed"`, `"reason":"could not persist the session"`} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log lacks %s: %s", want, &logged)
		}
	}
	if strings.Contains(logged.String(), "SECRETSENTINEL123") {
		t.Errorf("log contains a key: %s", &logged)
	}
}

func TestCreateTaskLogsSanitizedProviderStartupDiagnostic(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logOutput, nil))
	handler, coordinator, _, _ := newTestHandlerWithLogger(t, logger)
	coordinator.session = domain.Session{ID: "ses-diagnostic", Status: domain.SessionFailed}
	coordinator.err = errors.Join(
		errors.New("PROMPT_SENTINEL CREDENTIAL_SENTINEL RAW_STDERR_SENTINEL"),
		&ports.ProviderStartupError{
			Stage: "process_start", Category: "process_creation_failed",
			ProcessCreated: false, ThreadStarted: false, OSErrorSummary: "Access is denied",
		},
	)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, taskRequest(t, map[string]any{
		"id": "task-diagnostic", "description": "PROMPT_SENTINEL task text", "provider": "codex",
		"working_directory": filepath.Clean(t.TempDir()),
	}))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusBadGateway, response.Body)
	}
	var body errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "provider_start_failed" || body.Error.Message != "The provider failed to start the task." || body.Error.SessionID != "ses-diagnostic" {
		t.Fatalf("HTTP startup error changed: %#v", body.Error)
	}
	for _, secret := range []string{"PROMPT_SENTINEL", "CREDENTIAL_SENTINEL", "RAW_STDERR_SENTINEL"} {
		if strings.Contains(response.Body.String(), secret) || strings.Contains(logOutput.String(), secret) {
			t.Fatalf("sensitive sentinel %q appeared in response or logs", secret)
		}
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logOutput.Bytes()), &record); err != nil {
		t.Fatalf("unmarshal structured diagnostic log: %v; log=%q", err, logOutput.String())
	}
	wantFields := map[string]any{
		"msg": "provider startup failed", "task_id": "task-diagnostic", "session_id": "ses-diagnostic", "provider": "codex",
		"startup_stage": "process_start", "diagnostic_category": "process_creation_failed",
		"process_created": false, "thread_started": false, "os_error": "Access is denied",
	}
	for key, want := range wantFields {
		if got := record[key]; got != want {
			t.Errorf("log field %q = %#v, want %#v", key, got, want)
		}
	}
	if _, exists := record["process_exit_code"]; exists {
		t.Fatalf("log unexpectedly included an unavailable process exit code: %#v", record)
	}
}

func TestCreateTaskLogsWrappedStartupErrorAndKeepsResponseGeneric(t *testing.T) {
	var logOutput bytes.Buffer
	handler, coordinator, _, _ := newTestHandlerWithLogger(t, slog.New(slog.NewJSONHandler(&logOutput, nil)))
	coordinator.session = domain.Session{ID: "ses-wrapped", Status: domain.SessionFailed}
	exitCode := 7
	diagnostic := &ports.ProviderStartupError{
		Stage: "await_thread_started", Category: "process_exited_before_thread_started",
		ProcessCreated: true, ThreadStarted: false, ExitCode: &exitCode,
		Cause: errors.New("private diagnostic cause"),
	}
	coordinator.err = errors.Join(errors.New("wrapper detail"), diagnostic)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, taskRequest(t, validTaskInput(t)))
	if response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "private diagnostic cause") {
		t.Fatalf("HTTP response = %d %s", response.Code, response.Body)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logOutput.Bytes()), &record); err != nil {
		t.Fatalf("unmarshal structured log: %v; log=%q", err, logOutput.String())
	}
	if record["diagnostic_category"] != "process_exited_before_thread_started" || record["process_exit_code"] != float64(7) || record["process_created"] != true {
		t.Fatalf("wrapped startup diagnostic not logged: %#v", record)
	}
	if strings.Contains(logOutput.String(), "private diagnostic cause") || strings.Contains(logOutput.String(), "wrapper detail") {
		t.Fatalf("raw wrapped error was logged: %s", logOutput.String())
	}
}

func TestGetSessionAndMissingSession(t *testing.T) {
	handler, _, sessions, _ := newTestHandler(t)
	sessions.values["ses-1"] = validSession("ses-1", domain.SessionRunning)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/ses-1", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET status = %d: %s", response.Code, response.Body)
	}
	var body sessionResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Session.ID != "ses-1" || body.Session.Status != domain.SessionRunning {
		t.Fatalf("GET session = %#v", body.Session)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/missing", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing GET status = %d", response.Code)
	}
	assertErrorCode(t, response, "session_not_found")
}

func TestCancelRunningAndTerminalSession(t *testing.T) {
	handler, _, sessions, _ := newTestHandler(t)
	sessions.values["running"] = validSession("running", domain.SessionRunning)
	sessions.values["done"] = validSession("done", domain.SessionCompleted)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/running/cancel", nil))
	if response.Code != http.StatusAccepted {
		t.Fatalf("cancel status = %d: %s", response.Code, response.Body)
	}
	var canceled cancelResponse
	if err := json.Unmarshal(response.Body.Bytes(), &canceled); err != nil {
		t.Fatal(err)
	}
	if !canceled.Accepted || canceled.AlreadyTerminal || canceled.Session.Status != domain.SessionInterrupted {
		t.Fatalf("cancel response = %#v", canceled)
	}
	if !strings.Contains(response.Body.String(), `"provider_acknowledged":null`) || !strings.Contains(response.Body.String(), `"provider_acknowledgment_status":"unknown"`) {
		t.Fatalf("cancel response must distinguish unset provider ack: %s", response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/done/cancel", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("terminal cancel status = %d", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &canceled); err != nil {
		t.Fatal(err)
	}
	if canceled.Accepted || !canceled.AlreadyTerminal {
		t.Fatalf("terminal cancel response = %#v", canceled)
	}
}

func TestSessionListAndProviderAvailabilityEndpoints(t *testing.T) {
	handler, _, _, _ := newTestHandler(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"sessions":[]`) {
		t.Fatalf("GET sessions response = %d %s", response.Code, response.Body)
	}
	serverProviderResponse := httptest.NewRecorder()
	handler.ServeHTTP(serverProviderResponse, httptest.NewRequest(http.MethodGet, "/api/v1/providers", nil))
	if serverProviderResponse.Code != http.StatusOK || !strings.Contains(serverProviderResponse.Body.String(), `"name":"codex","available":true`) || !strings.Contains(serverProviderResponse.Body.String(), `"name":"opencode","available":false`) {
		t.Fatalf("GET providers response = %d %s", serverProviderResponse.Code, serverProviderResponse.Body)
	}
}

func TestRequestBodyLimit(t *testing.T) {
	_, coordinator, sessions, publisher := newTestHandler(t)
	configured, err := NewServer(Config{MaxRequestBodySize: 16}, Dependencies{
		Coordinator: mustCoordinator(t, coordinator), Sessions: sessions, Events: publisher, ExecutionContext: context.Background(),
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(`{"task":{"id":"this-is-too-long"}}`))
	request.Header.Set("Content-Type", "application/json")
	configured.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d", response.Code)
	}
	assertErrorCode(t, response, "request_too_large")
}

func newTestHandler(t *testing.T) (http.Handler, *fakeCoordinator, *fakeSessions, *fakeEvents) {
	t.Helper()
	sessions := &fakeSessions{values: make(map[domain.SessionID]domain.Session)}
	coordinator := &fakeCoordinator{session: validSession("ses-new", domain.SessionRunning)}
	publisher := newFakeEvents()
	plannerCoordinator := mustCoordinator(t, coordinator)
	server, err := NewServer(Config{}, Dependencies{
		Coordinator: plannerCoordinator, Sessions: sessions, Events: publisher,
		ExecutionContext: context.Background(), Providers: staticProviderCatalog{domain.ProviderCodex: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler(), coordinator, sessions, publisher
}

func mustCoordinator(t *testing.T, starter *fakeCoordinator) *orchestrator.Coordinator {
	t.Helper()
	coordinator, err := orchestrator.NewCoordinator(nil, starter)
	if err != nil {
		t.Fatal(err)
	}
	return coordinator
}

func taskRequest(t *testing.T, task map[string]any) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{"task": task})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func validTaskInput(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"id": "task-1", "description": "do work", "provider": "codex",
		"working_directory": filepath.Clean(t.TempDir()),
	}
}

func validSession(id domain.SessionID, status domain.SessionStatus) domain.Session {
	now := time.Now().UTC()
	return domain.Session{
		ID: id, TaskID: "task-1", Provider: domain.ProviderCodex,
		Status: status, CreatedAt: now, UpdatedAt: now,
	}
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	var body errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if body.Error.Code != want || body.Error.Message == "" {
		t.Fatalf("error response = %#v, want code %q", body.Error, want)
	}
}

type fakeCoordinator struct {
	mu      sync.Mutex
	task    domain.Task
	ctx     context.Context
	session domain.Session
	err     error
}

func (f *fakeCoordinator) CreateAndStart(ctx context.Context, task domain.Task) (domain.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.task, f.ctx = task, ctx
	if err := task.Validate(); err != nil {
		return domain.Session{}, err
	}
	return f.session, f.err
}

type fakeSessions struct {
	mu     sync.Mutex
	values map[domain.SessionID]domain.Session
	getErr error
}

func (f *fakeSessions) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return domain.Session{}, f.getErr
	}
	session, ok := f.values[id]
	if !ok {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	return session, nil
}

func (f *fakeSessions) List(_ context.Context) ([]domain.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := make([]domain.Session, 0, len(f.values))
	for _, value := range f.values {
		items = append(items, value)
	}
	return items, nil
}

type staticProviderCatalog map[domain.AgentProvider]bool

func (s staticProviderCatalog) Has(name domain.AgentProvider) bool { return s[name] }

func (f *fakeSessions) Interrupt(_ context.Context, id domain.SessionID) (domain.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.values[id]
	if !ok {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	session.Status = domain.SessionInterrupted
	session.UpdatedAt = session.UpdatedAt.Add(time.Second)
	f.values[id] = session
	return session, nil
}

type fakeEvents struct {
	mu           sync.Mutex
	channel      chan domain.AgentEvent
	requested    chan context.Context
	stream       *fakeSubscription
	subscribeErr error
	calls        int
}

func newFakeEvents() *fakeEvents {
	return &fakeEvents{
		channel: make(chan domain.AgentEvent, 4), requested: make(chan context.Context, 1),
		stream: &fakeSubscription{events: make(chan domain.AgentEvent, 4), done: make(chan struct{})},
	}
}

func (f *fakeEvents) Publish(context.Context, domain.AgentEvent) error { return nil }

func (f *fakeEvents) Subscribe(ctx context.Context, _ domain.SessionID) (<-chan domain.AgentEvent, error) {
	f.mu.Lock()
	f.calls++
	defer f.mu.Unlock()
	f.requested <- ctx
	return f.channel, f.subscribeErr
}

func (f *fakeEvents) SubscribeStream(ctx context.Context, _ domain.SessionID) (ports.EventSubscription, error) {
	f.mu.Lock()
	f.calls++
	defer f.mu.Unlock()
	f.requested <- ctx
	return f.stream, f.subscribeErr
}

type fakeSubscription struct {
	mu        sync.Mutex
	events    chan domain.AgentEvent
	done      chan struct{}
	err       error
	cancelled bool
}

func (f *fakeSubscription) Events() <-chan domain.AgentEvent { return f.events }
func (f *fakeSubscription) Done() <-chan struct{}            { return f.done }
func (f *fakeSubscription) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}
func (f *fakeSubscription) Cancel() {
	f.mu.Lock()
	if !f.cancelled {
		f.cancelled = true
		close(f.done)
		close(f.events)
	}
	f.mu.Unlock()
}
func (f *fakeSubscription) finish(err error) {
	f.mu.Lock()
	f.err = err
	if !f.cancelled {
		f.cancelled = true
		close(f.done)
		close(f.events)
	}
	f.mu.Unlock()
}

var _ ports.EventPublisher = (*fakeEvents)(nil)
