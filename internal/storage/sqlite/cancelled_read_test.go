package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// A read whose caller gives up must not leave its connection in an old
// transaction. Every later write on that connection would fail at once with
// "database is locked", and its reads would return old data.
func TestCancelledReadsDoNotBlockLaterWrites(t *testing.T) {
	session, memory := validSession(), validMemory("memory-1")
	for name, read := range map[string]func(context.Context, *Repository) error{
		"Get":  func(ctx context.Context, r *Repository) error { _, err := r.Get(ctx, session.ID); return err },
		"List": func(ctx context.Context, r *Repository) error { _, err := r.List(ctx); return err },
		"SessionForTask": func(ctx context.Context, r *Repository) error {
			_, _, err := r.SessionForTask(ctx, session.TaskID, "")
			return err
		},
		"GetMemoryTrace": func(ctx context.Context, r *Repository) error {
			_, err := r.GetMemoryTrace(ctx, session.ID)
			return err
		},
		"GetMemory": func(ctx context.Context, r *Repository) error { _, err := r.GetMemory(ctx, memory.ID); return err },
		"SearchMemories": func(ctx context.Context, r *Repository) error {
			_, err := r.SearchMemories(ctx, domain.MemorySearchQuery{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path, background := filepath.Join(t.TempDir(), "reads.db"), context.Background()
			// One connection, so that the write uses the one that the read had.
			repo, err := Open(background, Config{Path: path, MaxOpenConns: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer repo.Close()
			other := openTestRepository(t, path)
			current := session
			if err := repo.Create(background, current); err != nil {
				t.Fatal(err)
			}
			if err := repo.CreateMemory(background, memory); err != nil {
				t.Fatal(err)
			}
			if err := repo.SaveMemoryTrace(background, current.ID, domain.SessionMemoryTrace{}); err != nil {
				t.Fatal(err)
			}
			// The read is only vulnerable for a moment, so vary when it is cancelled.
			for i := range 200 {
				ctx, cancel := context.WithCancel(background)
				go func() {
					for end := time.Now().Add(time.Duration(i) * time.Microsecond); time.Now().Before(end); {
					}
					cancel()
				}()
				_ = read(ctx, repo)
				cancel()
				for _, writer := range []*Repository{other, repo} {
					current.UpdatedAt = time.Now().UTC()
					if err := writer.Update(background, current); err != nil {
						t.Fatalf("after %d cancelled reads: %v", i+1, err)
					}
				}
			}
			// A caller that has already given up still gets its own error.
			ctx, cancel := context.WithCancel(background)
			cancel()
			if err := read(ctx, repo); err != context.Canceled {
				t.Errorf("read for a cancelled caller = %v", err)
			}
		})
	}
}
