package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestLeaseOwnership(t *testing.T) {
	ctx, ttl, now := context.Background(), 30*time.Second, time.Now().UTC()
	repo := openTestRepository(t, filepath.Join(t.TempDir(), "lease.db"))
	check := func(what string, want bool) func(bool, error) {
		return func(got bool, err error) {
			t.Helper()
			if err != nil || got != want {
				t.Fatalf("%s: %t, %v; want %t", what, got, err, want)
			}
		}
	}
	check("first owner", true)(repo.AcquireStartupLease(ctx, "old", now, now.Add(ttl)))
	check("takeover from an owner that never held the lock", false)(repo.TakeOverStartupLease(ctx, LockOwnerPrefix+"a", now, now.Add(ttl)))

	now = now.Add(time.Hour) // The computer slept.
	check("renewal after a sleep", true)(repo.RenewStartupLease(ctx, "old", now, now.Add(ttl)))

	now = now.Add(time.Hour)
	check("takeover of an expired lease", true)(repo.TakeOverStartupLease(ctx, LockOwnerPrefix+"a", now, now.Add(ttl)))
	check("renewal by the replaced owner", false)(repo.RenewStartupLease(ctx, "old", now, now.Add(ttl)))
	check("takeover from a crashed lock holder", true)(repo.TakeOverStartupLease(ctx, LockOwnerPrefix+"b", now, now.Add(ttl)))
	check("an older build against a live lease", false)(repo.AcquireStartupLease(ctx, "old", now, now.Add(ttl)))
}

func TestLeaseRenewalRecoversFromALockedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.db")
	repo, now := openTestRepository(t, path), time.Now().UTC()
	if ok, err := repo.AcquireStartupLease(context.Background(), "me", now, now.Add(time.Minute)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if ok, err := repo.RenewStartupLease(ctx, "me", now, now.Add(time.Minute)); ok || err == nil {
		t.Fatalf("a locked database must be an error, not a lost lease: %t, %v", ok, err)
	}
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.RenewStartupLease(context.Background(), "me", now, now.Add(time.Minute)); !ok || err != nil {
		t.Fatalf("renewal after the lock was released: %t, %v", ok, err)
	}
}

func TestDatabaseLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	first, err := LockDatabase(path)
	if err != nil || first == nil {
		t.Fatal(first, err)
	}
	if second, err := LockDatabase(path); !errors.Is(err, ErrDatabaseLocked) {
		_ = second.Close()
		t.Fatalf("second lock: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := LockDatabase(path)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	_ = third.Close()
}

func TestCreateForTaskIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	// Two connections pools, as two processes would have.
	repos := []*Repository{openTestRepository(t, path), openTestRepository(t, path)}
	var group sync.WaitGroup
	var mu sync.Mutex
	created, seen := 0, map[domain.SessionID]int{}
	for i := range 20 {
		group.Go(func() {
			session := validSession()
			session.ID = domain.SessionID(fmt.Sprintf("session-%d", i))
			stored, isNew, err := repos[i%2].CreateForTask(context.Background(), session, "hash")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if isNew {
				created++
			}
			seen[stored.ID]++
		})
	}
	group.Wait()
	if created != 1 || len(seen) != 1 {
		t.Errorf("%d sessions created, answers %v", created, seen)
	}
	session := validSession()
	session.ID = "session-other"
	if _, _, err := repos[0].CreateForTask(context.Background(), session, "different"); !errors.Is(err, domain.ErrTaskConflict) {
		t.Errorf("different request for the same task: %v", err)
	}
}
