package domain

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type SessionID string

type SessionStatus string

const (
	SessionPending         SessionStatus = "pending"
	SessionStarting        SessionStatus = "starting"
	SessionRunning         SessionStatus = "running"
	SessionWaitingForInput SessionStatus = "waiting_for_input"
	SessionCancelling      SessionStatus = "cancelling"
	SessionCompleted       SessionStatus = "completed"
	SessionFailed          SessionStatus = "failed"
	SessionInterrupted     SessionStatus = "interrupted"
)

// Valid reports whether s is a defined session lifecycle state.
func (s SessionStatus) Valid() bool {
	switch s {
	case SessionPending, SessionStarting, SessionRunning, SessionWaitingForInput, SessionCancelling,
		SessionCompleted, SessionFailed, SessionInterrupted:
		return true
	default:
		return false
	}
}

// Terminal reports whether s is a completed lifecycle state.
func (s SessionStatus) Terminal() bool {
	switch s {
	case SessionCompleted, SessionFailed, SessionInterrupted:
		return true
	default:
		return false
	}
}

// This is the central representation of an execution session
// Session is the durable, provider-independent identity for one task run.
type Session struct {
	ID                      SessionID           `json:"id"` //orchestrator id of session
	TaskID                  TaskID              `json:"task_id"`
	Provider                AgentProvider       `json:"provider"`
	NativeProviderSessionID string              `json:"native_provider_session_id,omitempty"` //id aassigned by the actuall agent provider
	Status                  SessionStatus       `json:"status"`
	CreatedAt               time.Time           `json:"created_at"`
	UpdatedAt               time.Time           `json:"updated_at"`
	Error                   *ErrorInfo          `json:"error,omitempty"`
	MemoryTrace             *SessionMemoryTrace `json:"memory_trace,omitempty"`
	Usage                   *TokenUsage         `json:"usage,omitempty"`
}

// TokenUsage is the provider-reported token total for one session. A nil
// Session.Usage means the provider reported nothing, not that the run was free.
// CachedInputTokens and CacheWriteInputTokens are included in InputTokens, and
// ReasoningOutputTokens is included in OutputTokens.
type TokenUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	// Estimated means that at least a part was not reported as a total by the
	// provider but added up from what it said while working.
	Estimated bool `json:"estimated,omitempty"`
	// NextRequestTokens is the expected size of the next model request of a
	// running session, or 0 while one is running or if it is not known.
	NextRequestTokens int64 `json:"next_request_tokens,omitempty"`
}

// Total returns all tokens processed, counting cached input at full size.
func (u TokenUsage) Total() int64 { return u.InputTokens + u.OutputTokens }

// TotalText is the total for people, marked if it is an estimate.
func (u TokenUsage) TotalText() string {
	if u.Estimated {
		return fmt.Sprintf("estimated %d", u.Total())
	}
	return fmt.Sprint(u.Total())
}

// Text also tells what the total consists of, if the provider reported it.
func (u TokenUsage) Text() string {
	if u.Estimated {
		return u.TotalText() + " (not, or only partly, reported by the agent)"
	}
	return fmt.Sprintf("%d (new input %d, cached input %d, output %d)", u.Total(), u.InputTokens-u.CachedInputTokens, u.CachedInputTokens, u.OutputTokens)
}

func (u TokenUsage) Add(v TokenUsage) TokenUsage {
	return TokenUsage{
		InputTokens:           u.InputTokens + v.InputTokens,
		CachedInputTokens:     u.CachedInputTokens + v.CachedInputTokens,
		CacheWriteInputTokens: u.CacheWriteInputTokens + v.CacheWriteInputTokens,
		OutputTokens:          u.OutputTokens + v.OutputTokens,
		ReasoningOutputTokens: u.ReasoningOutputTokens + v.ReasoningOutputTokens,
		Estimated:             u.Estimated || v.Estimated,
	}
}

// Sub removes earlier usage from a running total. A value below the earlier
// usage is not a running total, so it is returned unchanged.
func (u TokenUsage) Sub(prior TokenUsage) TokenUsage {
	if u.InputTokens < prior.InputTokens || u.OutputTokens < prior.OutputTokens {
		return u
	}
	return TokenUsage{
		InputTokens:           u.InputTokens - prior.InputTokens,
		CachedInputTokens:     max(0, u.CachedInputTokens-prior.CachedInputTokens),
		CacheWriteInputTokens: max(0, u.CacheWriteInputTokens-prior.CacheWriteInputTokens),
		OutputTokens:          u.OutputTokens - prior.OutputTokens,
		ReasoningOutputTokens: max(0, u.ReasoningOutputTokens-prior.ReasoningOutputTokens),
	}
}

// SessionMemoryTrace is an immutable record of context selected for one run.
// SuppliedToAdapter means included in the provider execution request, not read by the agent.
type SessionMemoryTrace struct {
	Status            string              `json:"status"`
	MaxBytes          int                 `json:"max_bytes"`
	Truncated         bool                `json:"truncated"`
	SuppliedToAdapter bool                `json:"supplied_to_adapter"`
	Items             []SessionMemoryItem `json:"items"`
}

type SessionMemoryItem struct {
	ID       MemoryID        `json:"id"`
	Content  string          `json:"content"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Reasons  []string        `json:"reasons,omitempty"`
	Score    int             `json:"score"`
	Order    int             `json:"order"`
}

// UnmarshalJSON accepts legacy traces, where []byte metadata was persisted as
// a base64 JSON string, while keeping metadata as its original JSON value.
func (i *SessionMemoryItem) UnmarshalJSON(data []byte) error {
	type sessionMemoryItem SessionMemoryItem
	var item sessionMemoryItem
	if err := json.Unmarshal(data, &item); err != nil {
		return err
	}
	if len(item.Metadata) > 0 && item.Metadata[0] == '"' {
		var encoded string
		if err := json.Unmarshal(item.Metadata, &encoded); err == nil {
			if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil && json.Valid(decoded) {
				item.Metadata = decoded
			}
		}
	}
	*i = SessionMemoryItem(item)
	return nil
}

// Validate checks the session's durable invariants.
func (s Session) Validate() error {
	if strings.TrimSpace(string(s.ID)) == "" {
		return fmt.Errorf("%w: ID is required", ErrInvalidSession)
	}
	if strings.TrimSpace(string(s.TaskID)) == "" {
		return fmt.Errorf("%w: task ID is required", ErrInvalidSession)
	}
	if err := s.Provider.Validate(); err != nil {
		return err
	}
	if !s.Status.Valid() {
		return fmt.Errorf("%w: unknown status %q", ErrInvalidSession, s.Status)
	}
	if s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: creation and update timestamps are required", ErrInvalidSession)
	}
	if s.UpdatedAt.Before(s.CreatedAt) {
		return fmt.Errorf("%w: update timestamp precedes creation timestamp", ErrInvalidSession)
	}
	if s.Error != nil {
		if err := s.Error.validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSession, err)
		}
	}
	return nil
}

// Transition moves the session to next if the lifecycle permits it.
func (s *Session) Transition(next SessionStatus, at time.Time) error {
	if s == nil {
		return fmt.Errorf("%w: session is nil", ErrInvalidSession)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if at.IsZero() || at.Before(s.UpdatedAt) || !canTransition(s.Status, next) {
		return fmt.Errorf("%w: %q to %q at %s", ErrInvalidTransition, s.Status, next, at)
	}
	s.Status = next
	s.UpdatedAt = at
	return nil
}

func canTransition(from, to SessionStatus) bool {
	switch from {
	case SessionPending:
		return to == SessionStarting || to == SessionFailed || to == SessionInterrupted
	case SessionStarting:
		return to == SessionRunning || to == SessionWaitingForInput || to == SessionCancelling ||
			to == SessionFailed || to == SessionInterrupted
	case SessionRunning:
		return to == SessionWaitingForInput || to == SessionCancelling || to == SessionCompleted ||
			to == SessionFailed || to == SessionInterrupted
	case SessionWaitingForInput:
		return to == SessionRunning || to == SessionCancelling || to == SessionCompleted ||
			to == SessionFailed || to == SessionInterrupted
	case SessionCancelling:
		return to == SessionRunning || to == SessionWaitingForInput ||
			to == SessionCompleted || to == SessionFailed || to == SessionInterrupted
	default:
		return false
	}
}
