package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/memory"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
)

const DefaultBaseURL = "http://127.0.0.1:8080"

// ErrUnreachable means that no connection was made, so nothing was sent.
var ErrUnreachable = errors.New("server is unreachable")

// requestTimeout is how long an ordinary request may take to be answered.
const requestTimeout = 10 * time.Second

// Client has two HTTP clients, because starting or stopping an agent takes as
// long as the agent needs, while other requests should be answered at once.
type Client struct {
	base  string
	token string
	http  *http.Client
	slow  *http.Client
}

// SetToken sends the API token with every request.
func (c *Client) SetToken(token string) { c.token = strings.TrimSpace(token) }

func (c *Client) do(client *http.Client, req *http.Request) (*http.Response, error) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	var sent atomic.Bool // A redirect can fail to connect after the first request arrived.
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }}))
	resp, err := client.Do(req)
	var network *net.OpError
	if errors.As(err, &network) && network.Op == "dial" && !sent.Load() {
		return nil, fmt.Errorf("%w at %s; start it with 'agent-orchestrator serve': %w", ErrUnreachable, c.base, err)
	}
	return resp, err
}

func (c *Client) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.base
}

func NewTaskID() (domain.TaskID, error) {
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate task ID: %w", err)
	}
	return domain.TaskID("task_" + hex.EncodeToString(value[:])), nil
}

type APIError struct {
	Status        int
	Code, Message string
	SessionID     domain.SessionID // The session that failed to start, if any.
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("server returned HTTP %d (%s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("server returned HTTP %d", e.Status)
}

func New(base string) (*Client, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid server URL %q", base)
	}
	if u.User != nil {
		return nil, errors.New("server URL must not contain credentials")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	slow := transport.Clone()
	transport.ResponseHeaderTimeout = requestTimeout
	return &Client{base: base, http: &http.Client{Transport: transport}, slow: &http.Client{Transport: slow}}, nil
}

func (c *Client) request(ctx context.Context, method, path string, body any, target any) error {
	return c.send(ctx, c.http, method, path, body, target)
}

func (c *Client) send(ctx context.Context, client *http.Client, method, path string, body any, target any) error {
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode API request: %w", err)
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, input)
	if err != nil {
		return fmt.Errorf("create API request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.do(client, req)
	if err != nil {
		return fmt.Errorf("request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code      string           `json:"code"`
				Message   string           `json:"message"`
				SessionID domain.SessionID `json:"session_id"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope)
		return &APIError{Status: resp.StatusCode, Code: envelope.Error.Code, Message: envelope.Error.Message, SessionID: envelope.Error.SessionID}
	}
	if target == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(target); err != nil {
		return fmt.Errorf("decode API response: %w", err)
	}
	return nil
}

type TaskResponse struct {
	Accepted bool           `json:"accepted"`
	Session  domain.Session `json:"session"`
}
type SessionResponse struct {
	Session domain.Session `json:"session"`
}
type CancelResponse struct {
	Accepted                     bool           `json:"accepted"`
	ProviderAcknowledged         *bool          `json:"provider_acknowledged"`
	ProviderAcknowledgmentStatus string         `json:"provider_acknowledgment_status,omitempty"`
	AlreadyTerminal              bool           `json:"already_terminal"`
	Session                      domain.Session `json:"session"`
}
type SessionsResponse struct {
	Sessions []domain.Session `json:"sessions"`
}
type Provider struct {
	Capabilities *domain.AgentCapabilities `json:"capabilities,omitempty"`
	Name         domain.AgentProvider      `json:"name"`
	Available    bool                      `json:"available"`
	Readiness    *readiness.Provider       `json:"readiness,omitempty"`
}
type ProvidersResponse struct {
	Providers []Provider `json:"providers"`
}
type HealthResponse struct {
	Status string `json:"status"`
}
type Event struct {
	ID        string                `json:"id"`
	SessionID domain.SessionID      `json:"session_id"`
	Type      domain.AgentEventType `json:"type"`
	Timestamp time.Time             `json:"timestamp"`
	Payload   json.RawMessage       `json:"payload"`
}

type MemoryCreateRequest struct {
	Scope        domain.MemoryScope  `json:"scope"`
	ScopeID      string              `json:"scope_id,omitempty"`
	Type         domain.MemoryType   `json:"type"`
	Content      string              `json:"content"`
	Summary      string              `json:"summary,omitempty"`
	Source       domain.MemorySource `json:"source"`
	Confidence   float64             `json:"confidence"`
	Importance   int                 `json:"importance"`
	Tags         []string            `json:"tags,omitempty"`
	Metadata     json.RawMessage     `json:"metadata,omitempty"`
	TaskID       *domain.TaskID      `json:"task_id,omitempty"`
	SessionID    *domain.SessionID   `json:"session_id,omitempty"`
	SupersedesID *domain.MemoryID    `json:"supersedes_id,omitempty"`
	ExpiresAt    *time.Time          `json:"expires_at,omitempty"`
}

type MemoryResponse struct {
	Memory domain.Memory `json:"memory"`
}
type MemoryResultsResponse struct {
	Results []memory.Result `json:"results"`
}

// CreateTask waits until the agent has started, however long that takes; use ctx
// to give up. If the connection fails, the request is repeated with the same task
// ID: the server then returns the session it already created, if any. After an
// error that is neither an APIError nor ErrUnreachable, the task may still be
// running; see StopTask.
func (c *Client) CreateTask(ctx context.Context, task domain.Task) (TaskResponse, error) {
	var out TaskResponse
	body := map[string]any{"task": map[string]any{"id": task.ID, "description": task.Description, "provider": task.Provider, "working_directory": task.WorkingDirectory, "context": task.Context, "model": task.Model, "continue_session_id": task.ContinueSessionID}}
	var lost error // The first failure after which the server may have the task.
	for attempt := 1; ; attempt++ {
		err := c.send(ctx, c.slow, http.MethodPost, "/api/v1/tasks", body, &out)
		var answered *APIError
		done := err == nil || errors.As(err, &answered)
		if err != nil && lost != nil && (answered == nil || answered.SessionID == "") {
			// Not wrapped: this failure says nothing about the earlier request.
			err = fmt.Errorf("%w; then %v", lost, err)
		} else if !done && !errors.Is(err, ErrUnreachable) {
			lost = err
		}
		if done || task.ID == "" || attempt == 3 {
			return out, err
		}
		select {
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		case <-ctx.Done():
			return out, err
		}
	}
}

// StopTask cancels the session of a task whose creation was interrupted. It
// looks for a few seconds, because the request may still be on its way.
func (c *Client) StopTask(ctx context.Context, id domain.TaskID) error {
	for attempt := 1; ; attempt++ {
		var out SessionsResponse
		err := c.request(ctx, http.MethodGet, "/api/v1/sessions?task_id="+url.QueryEscape(string(id)), nil, &out)
		if err != nil {
			return err
		}
		if len(out.Sessions) > 0 {
			_, err := c.CancelSession(ctx, out.Sessions[0].ID)
			return err
		}
		if attempt == 10 {
			return nil // The server never received the task.
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (c *Client) GetSession(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	var out SessionResponse
	err := c.request(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(string(id)), nil, &out)
	return out.Session, err
}
func (c *Client) CancelSession(ctx context.Context, id domain.SessionID) (CancelResponse, error) {
	var out CancelResponse
	err := c.send(ctx, c.slow, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(string(id))+"/cancel", nil, &out)
	return out, err
}
func (c *Client) ListSessions(ctx context.Context) ([]domain.Session, error) {
	var out SessionsResponse
	err := c.request(ctx, http.MethodGet, "/api/v1/sessions", nil, &out)
	return out.Sessions, err
}
func (c *Client) ListProviders(ctx context.Context) ([]Provider, error) {
	var out ProvidersResponse
	err := c.request(ctx, http.MethodGet, "/api/v1/providers", nil, &out)
	return out.Providers, err
}
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var out HealthResponse
	err := c.request(ctx, http.MethodGet, "/health", nil, &out)
	return out, err
}

func (c *Client) CreateMemory(ctx context.Context, request MemoryCreateRequest) (domain.Memory, error) {
	var out MemoryResponse
	err := c.request(ctx, http.MethodPost, "/api/v1/memories", request, &out)
	return out.Memory, err
}
func (c *Client) GetMemory(ctx context.Context, id domain.MemoryID) (domain.Memory, error) {
	var out MemoryResponse
	err := c.request(ctx, http.MethodGet, "/api/v1/memories/"+url.PathEscape(string(id)), nil, &out)
	return out.Memory, err
}
func (c *Client) UpdateMemory(ctx context.Context, id domain.MemoryID, patch map[string]any) (domain.Memory, error) {
	var out MemoryResponse
	err := c.request(ctx, http.MethodPatch, "/api/v1/memories/"+url.PathEscape(string(id)), patch, &out)
	return out.Memory, err
}
func (c *Client) SearchMemories(ctx context.Context, query domain.MemorySearchQuery) ([]memory.Result, error) {
	var out MemoryResultsResponse
	err := c.request(ctx, http.MethodPost, "/api/v1/memories/search", query, &out)
	return out.Results, err
}
func (c *Client) ArchiveMemory(ctx context.Context, id domain.MemoryID) (domain.Memory, error) {
	var out MemoryResponse
	err := c.request(ctx, http.MethodPost, "/api/v1/memories/"+url.PathEscape(string(id))+"/archive", nil, &out)
	return out.Memory, err
}
func (c *Client) DeleteMemory(ctx context.Context, id domain.MemoryID) error {
	return c.request(ctx, http.MethodDelete, "/api/v1/memories/"+url.PathEscape(string(id)), nil, nil)
}

// StreamEvents consumes the existing SSE endpoint until cancellation or disconnect.
func (c *Client) StreamEvents(ctx context.Context, id domain.SessionID, consume func(Event) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1/sessions/"+url.PathEscape(string(id))+"/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.do(c.http, req)
	if err != nil {
		return fmt.Errorf("connect event stream: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope)
		return &APIError{Status: resp.StatusCode, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("server returned %q instead of an event stream", resp.Header.Get("Content-Type"))
	}
	return readSSE(ctx, resp.Body, consume)
}
