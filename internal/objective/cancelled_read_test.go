package objective

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The store has one connection. A read whose caller gives up must not keep its
// lock, because no other process could save anything then.
func TestCancelledReadsDoNotBlockOtherWriters(t *testing.T) {
	for name, read := range map[string]func(context.Context, *Store) error{
		"Load":     func(ctx context.Context, s *Store) error { _, err := s.Load(ctx, "obj"); return err },
		"List":     func(ctx context.Context, s *Store) error { _, err := s.List(ctx); return err },
		"Events":   func(ctx context.Context, s *Store) error { _, err := s.Events(ctx, "obj"); return err },
		"Traces":   func(ctx context.Context, s *Store) error { _, err := s.Traces(ctx, "obj"); return err },
		"Memories": func(ctx context.Context, s *Store) error { _, err := s.Memories(ctx, "p"); return err },
		"Decide": func(ctx context.Context, s *Store) error {
			_, err := s.Decide(ctx, "p", "mem_none", MemoryArchived, false)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file, background := filepath.Join(t.TempDir(), "objectives.db"), context.Background()
			store, err := OpenStore(background, file)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			other, err := OpenStore(background, file)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := store.Save(background, &Objective{ID: "obj"}, Event{Message: "x"}); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveTrace(background, "obj", "a", "k", "x"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.Exec(`INSERT INTO project_memories (id, project, memory_json) VALUES ('mem_none', 'p', '{"status":"rejected"}')`); err != nil {
				t.Fatal(err)
			}
			for i := range 200 {
				ctx, cancel := context.WithCancel(background)
				go func() {
					for end := time.Now().Add(time.Duration(i) * time.Microsecond); time.Now().Before(end); {
					}
					cancel()
				}()
				_ = read(ctx, store)
				cancel()
				if i%10 == 9 { // A save is much slower than a read.
					if err := other.Save(background, &Objective{ID: "obj"}); err != nil {
						t.Fatalf("after %d cancelled reads: %v", i+1, err)
					}
				}
			}
			ctx, cancel := context.WithCancel(background)
			cancel()
			if err := read(ctx, store); err != context.Canceled {
				t.Errorf("read for a cancelled caller = %v", err)
			}
		})
	}
}
