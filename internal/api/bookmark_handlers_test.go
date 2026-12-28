package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

type fakeBookmarks struct {
	enabled bool
	items   map[domain.BookmarkID]domain.Bookmark
	err     error
}

func (f *fakeBookmarks) Enabled() bool { return f.enabled }
func (f *fakeBookmarks) List(context.Context, domain.SessionID) ([]domain.Bookmark, error) {
	var out []domain.Bookmark
	for _, b := range f.items {
		out = append(out, b)
	}
	return out, nil
}
func (f *fakeBookmarks) Load(_ context.Context, s domain.SessionID, id domain.BookmarkID) (domain.Bookmark, error) {
	if f.err != nil {
		return domain.Bookmark{}, f.err
	}
	b, ok := f.items[id]
	if !ok || b.SessionID != s {
		return domain.Bookmark{}, domain.ErrBookmarkNotFound
	}
	return b, nil
}

func bookmarkHandler(t *testing.T, reader BookmarkReader) http.Handler {
	t.Helper()
	server, err := NewServer(Config{}, Dependencies{
		Coordinator: mustCoordinator(t, &fakeCoordinator{}), Sessions: &fakeSessions{values: map[domain.SessionID]domain.Session{}}, Events: newFakeEvents(),
		ExecutionContext: context.Background(), Providers: staticProviderCatalog{domain.ProviderCodex: true}, Bookmarks: reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler()
}

func TestBookmarkEndpoints(t *testing.T) {
	b := domain.NewBookmark("ses-1", "obs-1", "shell", "exact original text", "", nil, fixedTime)
	fake := &fakeBookmarks{enabled: true, items: map[domain.BookmarkID]domain.Bookmark{b.ID: b}}
	h := bookmarkHandler(t, fake)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	if w := get("/api/v1/sessions/ses-1/bookmarks"); w.Code != 200 || strings.Contains(w.Body.String(), "exact original text") || !strings.Contains(w.Body.String(), string(b.ID)) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w := get("/api/v1/sessions/ses-1/bookmarks/" + string(b.ID)); w.Code != 200 || !strings.Contains(w.Body.String(), "exact original text") {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if w := get("/api/v1/sessions/ses-2/bookmarks/" + string(b.ID)); w.Code != 404 {
		t.Fatalf("other session: %d", w.Code)
	}
	fake.err = domain.ErrBookmarkIntegrity
	if w := get("/api/v1/sessions/ses-1/bookmarks/" + string(b.ID)); w.Code != 409 {
		t.Fatalf("corrupt: %d", w.Code)
	}
}

func TestBookmarkEndpointsAbsentWhenDisabled(t *testing.T) {
	for name, reader := range map[string]BookmarkReader{"nil": nil, "disabled": &fakeBookmarks{}} {
		w := httptest.NewRecorder()
		bookmarkHandler(t, reader).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/s/bookmarks", nil))
		if w.Code != 404 {
			t.Fatalf("%s: status %d", name, w.Code)
		}
	}
}

var fixedTime = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
