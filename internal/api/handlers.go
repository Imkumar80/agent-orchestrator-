package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

type Handler struct {
	maxBodyBytes    int64
	coordinator     TaskCoordinator
	sessions        SessionManager
	events          ports.EventPublisher
	execContext     context.Context
	providerCatalog ProviderCatalog
	memories        MemoryManager
	logger          *slog.Logger
	streamShutdown  chan struct{}
	streamStopOnce  sync.Once
	operations      Dependencies
	modelTests      sync.Map
	modelTestMu     sync.Mutex
}

func newHandler(maxBodyBytes int64, dependencies Dependencies, logger *slog.Logger) *Handler {
	return &Handler{
		maxBodyBytes:    maxBodyBytes,
		coordinator:     dependencies.Coordinator,
		sessions:        dependencies.Sessions,
		events:          dependencies.Events,
		execContext:     dependencies.ExecutionContext,
		providerCatalog: dependencies.Providers,
		memories:        dependencies.Memories,
		logger:          logger,
		streamShutdown:  make(chan struct{}),
		operations:      dependencies,
	}
}

func (h *Handler) stopEventStreams() {
	h.streamStopOnce.Do(func() { close(h.streamShutdown) })
}

func (h *Handler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("GET /api/v1/diagnostics", h.diagnostics)
	mux.HandleFunc("POST /api/v1/diagnostics/probe", h.diagnosticsProbe)
	mux.HandleFunc("POST /api/v1/diagnostics/model-test", h.modelTest)
	mux.HandleFunc("POST /api/v1/diagnostics/model-test/{session_id}/confirm", h.modelTestResult)
	mux.HandleFunc("GET /api/v1/workspace", h.workspaceResult)
	mux.HandleFunc("POST /api/v1/tasks", h.createTask)
	mux.HandleFunc("GET /api/v1/sessions/{session_id}", h.getSession)
	mux.HandleFunc("GET /api/v1/sessions", h.listSessions)
	mux.HandleFunc("GET /api/v1/providers", h.listProviders)
	mux.HandleFunc("POST /api/v1/memories", h.createMemory)
	mux.HandleFunc("GET /api/v1/memories/{memory_id}", h.getMemory)
	mux.HandleFunc("POST /api/v1/memories/search", h.searchMemories)
	mux.HandleFunc("PATCH /api/v1/memories/{memory_id}", h.updateMemory)
	mux.HandleFunc("POST /api/v1/memories/{memory_id}/archive", h.archiveMemory)
	mux.HandleFunc("DELETE /api/v1/memories/{memory_id}", h.deleteMemory)
	mux.HandleFunc("POST /api/v1/sessions/{session_id}/cancel", h.cancelSession)
	mux.HandleFunc("GET /api/v1/sessions/{session_id}/events", h.streamEvents)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "The requested endpoint was not found.")
	})
	return mux
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Status string `json:"status"`
	}{Status: "ok"})
}

type createTaskRequest struct {
	Task taskInput `json:"task"`
}

type taskInput struct {
	ID               domain.TaskID        `json:"id"`
	Description      string               `json:"description"`
	Provider         domain.AgentProvider `json:"provider"`
	WorkingDirectory string               `json:"working_directory"`
	Context          string               `json:"context"`
	Model            string               `json:"model"`
	ContinueSession  domain.SessionID     `json:"continue_session_id"`
}

type taskResponse struct {
	Accepted bool           `json:"accepted"`
	Session  domain.Session `json:"session"`
}

func (h *Handler) createTask(w http.ResponseWriter, r *http.Request) {
	var request createTaskRequest
	if err := h.decodeJSON(w, r, &request); err != nil {
		writeMappedError(w, err)
		return
	}
	if err := r.Context().Err(); err != nil {
		return
	}
	if err := h.execContext.Err(); err != nil {
		writeMappedError(w, err)
		return
	}
	task := domain.Task{
		ID: request.Task.ID, Description: request.Task.Description,
		Provider: request.Task.Provider, WorkingDirectory: request.Task.WorkingDirectory,
		CreatedAt: time.Now().UTC(), Context: request.Task.Context, Model: request.Task.Model, ContinueSessionID: request.Task.ContinueSession,
	}
	if err := h.confine(&task); err != nil {
		writeMappedError(w, err)
		return
	}
	// Provider processes outlive the HTTP request. The application execution
	// context owns accepted work; request cancellation is checked before dispatch.
	session, err := h.coordinator.Execute(h.execContext, task)
	if err != nil {
		if session.ID != "" && session.Status == domain.SessionFailed && !errors.Is(err, providers.ErrProviderNotFound) {
			h.logProviderStartupFailure(task, session, err)
			writeJSON(w, http.StatusBadGateway, errorEnvelope{Error: apiError{
				Code: "provider_start_failed", Message: "The provider failed to start the task.", SessionID: string(session.ID),
			}})
			return
		}
		if status, _, _ := mapError(err); status == http.StatusInternalServerError && h.logger != nil {
			h.logger.Error("task could not be started", "task_id", task.ID, "provider", task.Provider, "error", redact.Error(err.Error()))
		}
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, taskResponse{Accepted: true, Session: session})
}

// confine replaces the task's directory with its real path in the workspace.
func (h *Handler) confine(task *domain.Task) error {
	if h.operations.ResolveWorkspace == nil {
		return nil
	}
	if err := task.Validate(); err != nil {
		return err
	}
	directory, err := h.operations.ResolveWorkspace(task.WorkingDirectory)
	if err != nil {
		return err
	}
	task.WorkingDirectory = directory
	return nil
}

func (h *Handler) logProviderStartupFailure(task domain.Task, session domain.Session, err error) {
	if h.logger == nil {
		return
	}
	attrs := []any{"task_id", task.ID, "session_id", session.ID, "provider", task.Provider}
	var diagnostic *ports.ProviderStartupError
	if errors.As(err, &diagnostic) {
		attrs = append(attrs,
			"startup_stage", diagnostic.Stage,
			"diagnostic_category", diagnostic.Category,
			"process_created", diagnostic.ProcessCreated,
			"thread_started", diagnostic.ThreadStarted,
		)
		if diagnostic.ExitCode != nil {
			attrs = append(attrs, "process_exit_code", *diagnostic.ExitCode)
		}
		if diagnostic.OSErrorSummary != "" {
			attrs = append(attrs, "os_error", diagnostic.OSErrorSummary)
		}
	} else {
		// Not reported by the agent's adapter. The server itself may have failed,
		// for example to save the session, so the error is needed to tell.
		attrs = append(attrs,
			"startup_stage", "unknown",
			"diagnostic_category", "unclassified",
			"error", redact.Error(err.Error()),
		)
	}
	if session.Error != nil { // Already redacted and bounded for its stored session.
		attrs = append(attrs, "error_code", session.Error.Code, "reason", session.Error.Message)
	}
	h.logger.Error("provider startup failed", attrs...)
}

type sessionResponse struct {
	Session domain.Session `json:"session"`
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	lister, ok := h.sessions.(interface {
		List(context.Context) ([]domain.Session, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "session_listing_unavailable", "Session listing is not available.")
		return
	}
	items, err := lister.List(r.Context())
	if err != nil {
		writeMappedError(w, err)
		return
	}
	if taskID := domain.TaskID(r.URL.Query().Get("task_id")); taskID != "" {
		items = slices.DeleteFunc(items, func(s domain.Session) bool { return s.TaskID != taskID })
	}
	writeJSON(w, http.StatusOK, struct {
		Sessions []domain.Session `json:"sessions"`
	}{Sessions: items})
}

func (h *Handler) listProviders(w http.ResponseWriter, r *http.Request) {
	type providerItem struct {
		Name         domain.AgentProvider      `json:"name"`
		Available    bool                      `json:"available"`
		Readiness    any                       `json:"readiness,omitempty"`
		Capabilities *domain.AgentCapabilities `json:"capabilities,omitempty"`
	}
	var configured []domain.AgentProvider
	states := map[domain.AgentProvider]any{}
	if h.operations.Diagnostics != nil {
		for _, v := range h.operations.Diagnostics.Report(r.Context(), false).Providers {
			states[v.Name] = v
			configured = append(configured, v.Name)
		}
	}
	slices.Sort(configured)
	names := domain.KnownProviders()
	for _, name := range configured {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	items := make([]providerItem, 0, len(names))
	for _, name := range names {
		available := h.providerCatalog != nil && h.providerCatalog.Has(name)
		var capabilities *domain.AgentCapabilities
		if catalog, ok := h.providerCatalog.(interface {
			Get(domain.AgentProvider) (ports.AgentProvider, error)
		}); ok && available {
			if provider, err := catalog.Get(name); err == nil {
				c := provider.Capabilities()
				capabilities = &c
			}
		}
		items = append(items, providerItem{Name: name, Available: available, Readiness: states[name], Capabilities: capabilities})
	}
	writeJSON(w, http.StatusOK, struct {
		Providers []providerItem `json:"providers"`
	}{Providers: items})
}

func (h *Handler) getSession(w http.ResponseWriter, r *http.Request) {
	session, err := h.sessions.Get(r.Context(), domain.SessionID(r.PathValue("session_id")))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sessionResponse{Session: session})
}

type cancelResponse struct {
	Accepted                     bool           `json:"accepted"`
	ProviderAcknowledged         *bool          `json:"provider_acknowledged"`
	ProviderAcknowledgmentStatus string         `json:"provider_acknowledgment_status,omitempty"`
	AlreadyTerminal              bool           `json:"already_terminal"`
	Session                      domain.Session `json:"session"`
}

func (h *Handler) cancelSession(w http.ResponseWriter, r *http.Request) {
	id := domain.SessionID(r.PathValue("session_id"))
	current, err := h.sessions.Get(r.Context(), id)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	if current.Status.Terminal() {
		writeJSON(w, http.StatusOK, cancelResponse{AlreadyTerminal: true, Session: current})
		return
	}
	details, supportsDetails := h.sessions.(interface {
		InterruptWithDetails(context.Context, domain.SessionID) (domain.Session, *bool, string, error)
	})
	if current.Status == domain.SessionCancelling && !supportsDetails {
		writeJSON(w, http.StatusAccepted, cancelResponse{Accepted: true, ProviderAcknowledgmentStatus: "unknown", Session: current})
		return
	}
	var updated domain.Session
	var acknowledged *bool
	ackStatus := "unknown"
	if supportsDetails {
		updated, acknowledged, ackStatus, err = details.InterruptWithDetails(r.Context(), id)
	} else if detailed, ok := h.sessions.(interface {
		InterruptWithAcknowledgement(context.Context, domain.SessionID) (domain.Session, *bool, error)
	}); ok {
		updated, acknowledged, err = detailed.InterruptWithAcknowledgement(r.Context(), id)
	} else {
		updated, err = h.sessions.Interrupt(r.Context(), id)
	}
	if err != nil {
		if errors.Is(err, domain.ErrInvalidTransition) {
			latest, getErr := h.sessions.Get(r.Context(), id)
			if getErr == nil && latest.Status.Terminal() {
				writeJSON(w, http.StatusOK, cancelResponse{AlreadyTerminal: true, Session: latest})
				return
			}
		}
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, cancelResponse{Accepted: true, ProviderAcknowledged: acknowledged, ProviderAcknowledgmentStatus: ackStatus, Session: updated})
}

func (h *Handler) streamEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := domain.SessionID(r.PathValue("session_id"))
	if _, err := h.sessions.Get(r.Context(), sessionID); err != nil {
		writeMappedError(w, err)
		return
	}
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var (
		eventCh  <-chan domain.AgentEvent
		detailed ports.EventSubscription
		err      error
	)
	if publisher, ok := h.events.(ports.DetailedEventPublisher); ok {
		detailed, err = publisher.SubscribeStream(streamCtx, sessionID)
		if err == nil {
			eventCh = detailed.Events()
			defer detailed.Cancel()
		}
	} else {
		eventCh, err = h.events.Subscribe(streamCtx, sessionID)
	}
	if err != nil {
		writeMappedError(w, err)
		return
	}
	if eventCh == nil {
		writeError(w, http.StatusServiceUnavailable, "event_stream_unavailable", "The event stream is unavailable.")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "The HTTP server cannot stream events.")
		return
	}
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// A session that ended before this subscription publishes nothing more. The
	// first check runs after subscribing, so an end in between is not missed; the
	// later ones cover a terminal event published before the end was stored.
	check := time.NewTimer(0)
	defer check.Stop()
	for {
		select {
		case <-check.C:
			current, err := h.sessions.Get(r.Context(), sessionID)
			if err == nil && current.Status.Terminal() {
				h.finishStream(w, flusher, current, eventCh)
				return
			}
			check.Reset(streamCheckInterval)
		case <-h.streamShutdown:
			return
		case <-r.Context().Done():
			return
		case event, open := <-eventCh:
			if !open {
				if detailed != nil {
					if reason := detailed.Err(); reason != nil && !errors.Is(reason, context.Canceled) {
						_ = writeSSE(w, flusher, streamEvent(sessionID, "stream.disconnected", map[string]any{"reason": reason.Error()}, false))
						h.logger.Warn("SSE event subscription ended", "session_id", sessionID, "reason", reason)
					}
				} else {
					h.logger.Warn("SSE event subscription closed without a termination reason", "session_id", sessionID)
				}
				return
			}
			if err := writeSSE(w, flusher, event); err != nil {
				h.logger.Debug("SSE client disconnected", "session_id", sessionID, "error", err)
				return
			}
			if event.Terminal {
				return
			}
		}
	}
}

const streamCheckInterval = time.Second

func streamEvent(id domain.SessionID, kind domain.AgentEventType, payload map[string]any, terminal bool) domain.AgentEvent {
	now := time.Now().UTC()
	data, _ := json.Marshal(payload)
	return domain.AgentEvent{ID: fmt.Sprintf("stream-%s-%d", id, now.UnixNano()), SessionID: id, Type: kind, Timestamp: now, Payload: data, Terminal: terminal}
}

// finishStream sends the events already queued. If the terminal event is not
// among them, the stored outcome is sent in its place.
func (h *Handler) finishStream(w http.ResponseWriter, flusher http.Flusher, session domain.Session, events <-chan domain.AgentEvent) {
	for {
		select {
		case event, open := <-events:
			if open {
				if writeSSE(w, flusher, event) != nil || event.Terminal {
					return
				}
				continue
			}
		default:
		}
		_ = writeSSE(w, flusher, streamEvent(session.ID, "session.ended", map[string]any{"status": session.Status, "error": session.Error}, true))
		return
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, event domain.AgentEvent) error {
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode agent event: %w", err)
	}
	if event.ID != "" && !strings.ContainsAny(event.ID, "\r\n") {
		if _, err := fmt.Fprintf(w, "id: %s\n", event.ID); err != nil {
			return err
		}
	}
	if event.Type != "" && !strings.ContainsAny(string(event.Type), "\r\n") {
		if _, err := fmt.Fprintf(w, "event: %s\n", event.Type); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func (h *Handler) decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return fmt.Errorf("%w: Content-Type must be application/json", ErrInvalidRequest)
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return fmt.Errorf("%w: %v", ErrRequestTooLarge, err)
		}
		return fmt.Errorf("%w: invalid JSON body: %v", ErrInvalidRequest, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: request body must contain one JSON value", ErrInvalidRequest)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
