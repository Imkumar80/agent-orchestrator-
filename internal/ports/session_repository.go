package ports

import (
	"context"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TaskSessionStore is an optional capability for creating a task's session at
// most once. CreateForTask atomically stores session unless its task already has
// one; it then returns that session and created is false. A task ID that was used
// for a different request returns domain.ErrTaskConflict.
type TaskSessionStore interface {
	SessionForTask(ctx context.Context, id domain.TaskID, requestHash string) (session domain.Session, found bool, err error)
	CreateForTask(ctx context.Context, session domain.Session, requestHash string) (stored domain.Session, created bool, err error)
}

// SessionRepository persists canonical session records. Get and Update should
// return domain.ErrSessionNotFound when the requested session does not exist.
type SessionRepository interface {
	Create(ctx context.Context, session domain.Session) error
	Get(ctx context.Context, id domain.SessionID) (domain.Session, error)
	Update(ctx context.Context, session domain.Session) error
	SaveMemoryTrace(ctx context.Context, sessionID domain.SessionID, trace domain.SessionMemoryTrace) error
	GetMemoryTrace(ctx context.Context, sessionID domain.SessionID) (domain.SessionMemoryTrace, error)
}
