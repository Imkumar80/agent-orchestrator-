package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
)

func clockSession() domain.Session {
	at := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	return domain.Session{ID: "clock-session", TaskID: "clock-task", Provider: domain.ProviderCodex, Status: domain.SessionStarting, CreatedAt: at.Add(-time.Second), UpdatedAt: at}
}

func TestLifecycleSurvivesWallClockRollbackWithoutReversingPersistedTime(t *testing.T) {
	current := clockSession()
	repo := newMemorySessionRepository()
	if err := repo.Create(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	lifecycle := newLifecycleManager(repo, newSessionLocker(), func() time.Time { return current.UpdatedAt.Add(-time.Minute) })
	updated, err := lifecycle.Transition(context.Background(), current.ID, domain.SessionRunning, nil)
	if err != nil {
		t.Fatalf("legal transition failed when the wall clock rolled back: %v", err)
	}
	if updated.Status != domain.SessionRunning || !updated.UpdatedAt.Equal(current.UpdatedAt) || !updated.CreatedAt.Equal(current.CreatedAt) {
		t.Fatalf("rollback changed timestamp ordering or identity: %+v", updated)
	}
	lifecycle.now = func() time.Time { return current.UpdatedAt.Add(time.Second) }
	updated, err = lifecycle.Transition(context.Background(), current.ID, domain.SessionCompleted, nil)
	if err != nil || !updated.UpdatedAt.Equal(current.UpdatedAt.Add(time.Second)) {
		t.Fatal("advancing wall clock was not preserved", updated, err)
	}
}

func TestLifecycleStillRejectsZeroClockAndIllegalTransitions(t *testing.T) {
	current := clockSession()
	repo := newMemorySessionRepository()
	repo.Create(context.Background(), current)
	lifecycle := newLifecycleManager(repo, newSessionLocker(), func() time.Time { return time.Time{} })
	if _, err := lifecycle.Transition(context.Background(), current.ID, domain.SessionRunning, nil); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatal("invalid zero clock accepted", err)
	}
	lifecycle.now = func() time.Time { return current.UpdatedAt.Add(-time.Minute) }
	if _, err := lifecycle.Transition(context.Background(), current.ID, domain.SessionPending, nil); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatal("clock handling bypassed state validation", err)
	}
}

func TestNativeReferencePersistenceSurvivesWallClockRollback(t *testing.T) {
	current := clockSession()
	current.Status = domain.SessionCancelling
	repo := newMemorySessionRepository()
	repo.Create(context.Background(), current)
	manager, err := NewManager(repo, providers.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	manager.now = func() time.Time { return current.UpdatedAt.Add(-time.Minute) }
	unlock, err := manager.locks.acquire(context.Background(), current.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	updated, err := manager.persistNativeRefLocked(context.Background(), current, "native-clock")
	if err != nil {
		t.Fatal("native reference rejected after clock rollback", err)
	}
	if updated.NativeProviderSessionID != "native-clock" || updated.Status != current.Status || !updated.UpdatedAt.Equal(current.UpdatedAt) {
		t.Fatal("native reference changed lifecycle ordering", updated)
	}
}
