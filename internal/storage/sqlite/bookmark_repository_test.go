package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestBookmarkRepositoryRoundTripConflictAndScope(t *testing.T) {
	ctx := context.Background()
	repo := openTestRepository(t, filepath.Join(t.TempDir(), "bm.db"))
	s1 := validSession()
	s2 := validSession()
	s2.ID, s2.TaskID = "session-2", "task-2"
	for _, s := range []domain.Session{s1, s2} {
		if err := repo.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	b := domain.NewBookmark(s1.ID, "obs-1", "shell", "payload ✓", "branch-1", map[string]string{"k": "v"}, s1.CreatedAt)
	if err := repo.SaveBookmark(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveBookmark(ctx, b); err != nil {
		t.Fatalf("identical save should be idempotent: %v", err)
	}
	changed := b
	changed.Content, changed.ContentHash = "other", domain.HashContent("other")
	if err := repo.SaveBookmark(ctx, changed); !errors.Is(err, domain.ErrBookmarkConflict) {
		t.Fatalf("conflict = %v", err)
	}
	got, err := repo.GetBookmark(ctx, s1.ID, b.ID)
	if err != nil || got.Content != b.Content || got.BranchID != "branch-1" || got.Provenance["k"] != "v" || !got.CreatedAt.Equal(b.CreatedAt) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := repo.GetBookmark(ctx, s2.ID, b.ID); !errors.Is(err, domain.ErrBookmarkNotFound) {
		t.Fatalf("cross-session get = %v", err)
	}
	if err := repo.RecordBookmarkRetrieval(ctx, s2.ID, b.ID); !errors.Is(err, domain.ErrBookmarkNotFound) {
		t.Fatalf("cross-session retrieval record = %v", err)
	}
	bad := b
	bad.ID = "bm_000000000000"
	if err := repo.SaveBookmark(ctx, bad); !errors.Is(err, domain.ErrInvalidBookmark) {
		t.Fatalf("mismatched ID accepted: %v", err)
	}
	if err := repo.SaveBookmark(ctx, domain.NewBookmark("no-such-session", "o", "t", "c", "", nil, s1.CreatedAt)); err == nil {
		t.Fatal("bookmark without a session was accepted")
	}
}
