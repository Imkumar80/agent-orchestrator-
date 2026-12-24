package domain

import (
	"errors"
	"strings"
)

var (
	ErrInvalidTask = errors.New("invalid task")
	// ErrTaskConflict means a task ID was already used for a different request.
	ErrTaskConflict = errors.New("task ID was already used for a different request")
	// ErrTooManyTasks means the server runs as many agents as it is allowed to.
	ErrTooManyTasks        = errors.New("too many active tasks")
	ErrInvalidSession      = errors.New("invalid session")
	ErrInvalidAgentEvent   = errors.New("invalid agent event")
	ErrInvalidTransition   = errors.New("invalid session state transition")
	ErrSessionNotFound     = errors.New("session not found")
	ErrMemoryNotFound      = errors.New("memory not found")
	ErrUnsupportedProvider = errors.New("invalid provider name")
)

// ErrorInfo is safe, provider-neutral failure information stored with a session.
type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e ErrorInfo) validate() error {
	if strings.TrimSpace(e.Code) == "" || strings.TrimSpace(e.Message) == "" {
		return errors.New("error code and message are required")
	}
	return nil
}
