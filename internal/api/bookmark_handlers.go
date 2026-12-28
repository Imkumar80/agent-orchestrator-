package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// BookmarkReader is the read side of experimental RCM.
type BookmarkReader interface {
	Enabled() bool
	List(context.Context, domain.SessionID) ([]domain.Bookmark, error)
	Load(context.Context, domain.SessionID, domain.BookmarkID) (domain.Bookmark, error)
}

type bookmarkSummary struct {
	ID             domain.BookmarkID `json:"id"`
	ObservationID  string            `json:"observation_id"`
	Tool           string            `json:"tool"`
	ContentHash    string            `json:"content_hash"`
	Bytes          int               `json:"bytes"`
	BranchID       string            `json:"branch_id,omitempty"`
	RetrievalCount int64             `json:"retrieval_count"`
}

func (h *Handler) bookmarksOrNotFound(w http.ResponseWriter) BookmarkReader {
	reader := h.operations.Bookmarks
	if reader == nil || !reader.Enabled() {
		writeError(w, http.StatusNotFound, "not_found", "The requested endpoint was not found.")
		return nil
	}
	return reader
}

// listBookmarks lists metadata only; content comes from the single-item route.
func (h *Handler) listBookmarks(w http.ResponseWriter, r *http.Request) {
	reader := h.bookmarksOrNotFound(w)
	if reader == nil {
		return
	}
	items, err := reader.List(r.Context(), domain.SessionID(r.PathValue("session_id")))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "bookmark_unavailable", "Bookmarks could not be read.")
		return
	}
	out := make([]bookmarkSummary, 0, len(items))
	for _, b := range items {
		out = append(out, bookmarkSummary{b.ID, b.ObservationID, b.Tool, b.ContentHash, len(b.Content), b.BranchID, b.RetrievalCount})
	}
	writeJSON(w, http.StatusOK, struct {
		Bookmarks []bookmarkSummary `json:"bookmarks"`
	}{out})
}

func (h *Handler) getBookmark(w http.ResponseWriter, r *http.Request) {
	reader := h.bookmarksOrNotFound(w)
	if reader == nil {
		return
	}
	b, err := reader.Load(r.Context(), domain.SessionID(r.PathValue("session_id")), domain.BookmarkID(r.PathValue("bookmark_id")))
	switch {
	case errors.Is(err, domain.ErrBookmarkNotFound):
		writeError(w, http.StatusNotFound, "bookmark_not_found", "Bookmark not found.")
	case errors.Is(err, domain.ErrBookmarkIntegrity):
		writeError(w, http.StatusConflict, "bookmark_corrupt", "Stored bookmark content failed its integrity check.")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "bookmark_unavailable", "Bookmarks could not be read.")
	default:
		writeJSON(w, http.StatusOK, struct {
			Bookmark domain.Bookmark `json:"bookmark"`
		}{b})
	}
}
