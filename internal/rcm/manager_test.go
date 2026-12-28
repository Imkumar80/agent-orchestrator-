package rcm_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/rcm"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

var fixedNow = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

func open(t *testing.T, path string) *sqlite.Repository {
	t.Helper()
	repo, err := sqlite.Open(context.Background(), sqlite.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	return repo
}

func session(t *testing.T, repo *sqlite.Repository, id string) domain.SessionID {
	t.Helper()
	err := repo.Create(context.Background(), domain.Session{ID: domain.SessionID(id), TaskID: domain.TaskID("task-" + id), Provider: domain.ProviderCodex, Status: domain.SessionPending, CreatedAt: fixedNow, UpdatedAt: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	return domain.SessionID(id)
}

func manager(t *testing.T, repo *sqlite.Repository, enabled bool) *rcm.Manager {
	t.Helper()
	m, err := rcm.NewManager(repo, rcm.Config{Enabled: enabled, MinBytes: 100}, func() time.Time { return fixedNow })
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func big(tag string) string { return strings.Repeat(tag+" line of tool output\n", 20) }

func TestInterceptReplacesAndLoadReturnsExactOriginal(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, true), session(t, repo, "ses-a")
	original := big("grep") + "unicode: héllo ✓\x00tail"
	text, replaced, err := m.Intercept(ctx, rcm.Observation{SessionID: s, ObservationID: "obs-1", Tool: "shell", Content: original, BranchID: "b1", Provenance: map[string]string{"command": "grep -rn x ."}})
	if err != nil || !replaced || !rcm.IsReference(text) || len(text) >= len(original) {
		t.Fatalf("Intercept() = %q, %v, %v", text, replaced, err)
	}
	id, n, ok := rcm.ParseReference(text)
	if !ok || n != len(original) || id != domain.NewBookmarkID(s, "obs-1") {
		t.Fatalf("ParseReference() = %v %v %v", id, n, ok)
	}
	b, err := m.Load(ctx, s, id)
	if err != nil || b.Content != original || b.RetrievalCount != 1 || b.BranchID != "b1" || b.Provenance["command"] == "" || b.ContentHash != domain.HashContent(original) {
		t.Fatalf("Load() = %+v, %v", b, err)
	}
	if st, _ := m.Stats(ctx, s); st.Count != 1 || st.RetrievalCount != 1 || st.ContentBytes != int64(len(original)) {
		t.Fatalf("Stats() = %+v", st)
	}
}

func TestIDIsDeterministicAndCaptureIsIdempotent(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, true), session(t, repo, "ses-a")
	o := rcm.Observation{SessionID: s, ObservationID: "obs-1", Tool: "shell", Content: big("x")}
	a, err1 := m.Capture(ctx, o)
	b, err2 := m.Capture(ctx, o)
	if err1 != nil || err2 != nil || a.ID != b.ID {
		t.Fatalf("captures: %v %v %v %v", a.ID, b.ID, err1, err2)
	}
	if items, _ := m.List(ctx, s); len(items) != 1 {
		t.Fatalf("expected one bookmark, got %d", len(items))
	}
	o.Content += "changed"
	if _, err := m.Capture(ctx, o); !errors.Is(err, domain.ErrBookmarkConflict) {
		t.Fatalf("different content under same observation: %v", err)
	}
}

func TestSmallAndAlreadyReferencedObservationsAreUntouched(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, true), session(t, repo, "ses-a")
	text, replaced, err := m.Intercept(ctx, rcm.Observation{SessionID: s, ObservationID: "o", Tool: "t", Content: "short"})
	if err != nil || replaced || text != "short" {
		t.Fatal("small observation was changed")
	}
	ref, _, _ := m.Intercept(ctx, rcm.Observation{SessionID: s, ObservationID: "o2", Tool: "t", Content: big("y")})
	again, replaced, _ := m.Intercept(ctx, rcm.Observation{SessionID: s, ObservationID: "o3", Tool: "t", Content: ref + strings.Repeat(" ", 200)})
	if replaced || !strings.HasPrefix(again, "[rcm:bookmark") {
		t.Fatal("a reference was wrapped in another reference")
	}
}

func TestSessionIsolation(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m := manager(t, repo, true)
	a, b := session(t, repo, "ses-a"), session(t, repo, "ses-b")
	ba, _ := m.Capture(ctx, rcm.Observation{SessionID: a, ObservationID: "obs-1", Tool: "t", Content: big("secret-a")})
	bb, _ := m.Capture(ctx, rcm.Observation{SessionID: b, ObservationID: "obs-1", Tool: "t", Content: big("secret-b")})
	if ba.ID == bb.ID {
		t.Fatal("same observation ID in two sessions produced one bookmark ID")
	}
	if _, err := m.Load(ctx, b, ba.ID); !errors.Is(err, domain.ErrBookmarkNotFound) {
		t.Fatalf("session b loaded session a's bookmark: %v", err)
	}
	items, _ := m.List(ctx, b)
	if len(items) != 1 || strings.Contains(items[0].Content, "secret-a") {
		t.Fatal("list leaked another session's bookmark")
	}
}

func TestRestartRecoveryAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.db")
	repo := open(t, path)
	s := session(t, repo, "ses-a")
	m := manager(t, repo, true)
	content := big("persisted")
	b, _ := m.Capture(ctx, rcm.Observation{SessionID: s, ObservationID: "obs-1", Tool: "t", Content: content})
	_ = repo.Close()

	repo2 := open(t, path) // a new process would do the same
	m2 := manager(t, repo2, true)
	got, err := m2.Load(ctx, s, b.ID)
	if err != nil || got.Content != content {
		t.Fatalf("after restart: %v", err)
	}
	_ = repo2.Close()

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE context_bookmarks SET content = content || 'x'`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	repo3 := open(t, path)
	m3 := manager(t, repo3, true)
	if _, err := m3.Load(ctx, s, b.ID); !errors.Is(err, domain.ErrBookmarkIntegrity) {
		t.Fatalf("tampered content was returned: %v", err)
	}
	if bad, _ := m3.Verify(ctx, s); len(bad) != 1 || bad[0] != b.ID {
		t.Fatalf("Verify() = %v", bad)
	}
}

func TestDisabledManagerChangesNothing(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, false), session(t, repo, "ses-a")
	text, replaced, err := m.Intercept(ctx, rcm.Observation{SessionID: s, ObservationID: "o", Tool: "t", Content: big("z")})
	if err != nil || replaced || text != big("z") {
		t.Fatal("disabled manager altered the observation")
	}
	if _, err := m.Load(ctx, s, "bm_000000000000"); !errors.Is(err, rcm.ErrDisabled) {
		t.Fatalf("Load() = %v", err)
	}
	items, _ := repo.ListBookmarks(ctx, s)
	if len(items) != 0 {
		t.Fatal("disabled manager stored data")
	}
	entries := []rcm.Entry{{Turn: 1, Kind: rcm.KindObservation, ObservationID: "x", Tool: "t", Content: big("q")}}
	out, n, err := m.CompactOlder(ctx, s, entries, 99, 1)
	if err != nil || n != 0 || out[0].Content != entries[0].Content {
		t.Fatal("disabled compactor changed entries")
	}
}

func TestCompactorStages(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, true), session(t, repo, "ses-a")
	entries := []rcm.Entry{
		{Turn: 1, Kind: rcm.KindReasoning, Content: big("think")},
		{Turn: 1, Kind: rcm.KindObservation, Tool: "shell", ObservationID: "o1", BranchID: "b1", Content: big("o1")},
		{Turn: 2, Kind: rcm.KindObservation, Tool: "shell", ObservationID: "o2", BranchID: "b2", Content: big("o2")},
		{Turn: 2, Kind: rcm.KindObservation, Tool: "shell", ObservationID: "o3", Content: big("o3")},
		{Turn: 9, Kind: rcm.KindObservation, Tool: "shell", ObservationID: "o4", Content: big("o4")},
		{Turn: 1, Kind: rcm.KindLoad, Content: big("loaded")},
	}
	before := rcm.Size(entries)
	out, n, err := m.CompactClosedBranches(ctx, s, entries, map[string]bool{"b1": true})
	if err != nil || n != 1 || !rcm.IsReference(out[1].Content) || rcm.IsReference(out[2].Content) || out[0].Content != entries[0].Content {
		t.Fatalf("stage 0: n=%d err=%v", n, err)
	}
	if entries[1].Content != big("o1") {
		t.Fatal("input slice was modified")
	}
	out, n, err = m.CompactOlder(ctx, s, out, 9, 3)
	if err != nil || n != 1 || !rcm.IsReference(out[3].Content) || rcm.IsReference(out[2].Content) || rcm.IsReference(out[4].Content) || rcm.IsReference(out[5].Content) {
		t.Fatalf("stage 2: n=%d err=%v", n, err)
	}
	if rcm.Size(out) >= before {
		t.Fatal("context did not shrink")
	}
	bad, _ := m.Verify(ctx, s)
	items, _ := m.List(ctx, s)
	if len(bad) != 0 || len(items) != 2 {
		t.Fatalf("bookmarks=%d corrupt=%v", len(items), bad)
	}
}

func TestCapturingPublisherStoresCodexCommandOutput(t *testing.T) {
	ctx := context.Background()
	repo := open(t, filepath.Join(t.TempDir(), "a.db"))
	m, s := manager(t, repo, true), session(t, repo, "ses-a")
	inner := &recordingPublisher{}
	pub := &rcm.CapturingPublisher{EventPublisher: inner, Manager: m}
	mk := func(id string, data any) domain.AgentEvent {
		payload, _ := json.Marshal(map[string]any{"stream": "stdout", "data": data})
		return domain.AgentEvent{ID: id, SessionID: s, Type: "provider.output", Timestamp: fixedNow, Payload: payload}
	}
	item := map[string]any{"type": "item.completed", "item": map[string]any{"id": "item_1", "type": "command_execution", "command": "ls", "aggregated_output": big("ls"), "exit_code": 0}}
	msg := map[string]any{"type": "item.completed", "item": map[string]any{"id": "item_2", "type": "agent_message", "text": "hi"}}
	for _, e := range []domain.AgentEvent{mk("e1", item), mk("e2", msg), {ID: "e3", SessionID: s, Type: "provider.started", Timestamp: fixedNow}} {
		if err := pub.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if len(inner.events) != 3 {
		t.Fatalf("forwarded %d events", len(inner.events))
	}
	items, _ := m.List(ctx, s)
	if len(items) != 1 || items[0].Content != big("ls") || items[0].Provenance["exit_code"] != "0" {
		t.Fatalf("captured %+v", items)
	}
	// Unknown session: Publish still succeeds and the miss is counted.
	e := mk("e4", item)
	e.SessionID = "ses-unknown"
	if err := pub.Publish(ctx, e); err != nil || pub.Skipped.Load() != 1 {
		t.Fatalf("err=%v skipped=%d", err, pub.Skipped.Load())
	}
}

type recordingPublisher struct{ events []domain.AgentEvent }

func (r *recordingPublisher) Publish(_ context.Context, e domain.AgentEvent) error {
	r.events = append(r.events, e)
	return nil
}
func (r *recordingPublisher) Subscribe(context.Context, domain.SessionID) (<-chan domain.AgentEvent, error) {
	return nil, nil
}
