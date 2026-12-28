package ports

import (
	"context"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// BookmarkStats summarizes the bookmarks of one session.
type BookmarkStats struct {
	Count          int64 `json:"count"`
	ContentBytes   int64 `json:"content_bytes"`
	RetrievalCount int64 `json:"retrieval_count"`
}

// BookmarkRepository persists RCM bookmarks. Every lookup is scoped to a session.
type BookmarkRepository interface {
	// SaveBookmark is idempotent for identical content and returns
	// domain.ErrBookmarkConflict when the ID exists with a different hash.
	SaveBookmark(context.Context, domain.Bookmark) error
	// GetBookmark returns domain.ErrBookmarkNotFound for another session's ID.
	GetBookmark(context.Context, domain.SessionID, domain.BookmarkID) (domain.Bookmark, error)
	ListBookmarks(context.Context, domain.SessionID) ([]domain.Bookmark, error)
	RecordBookmarkRetrieval(context.Context, domain.SessionID, domain.BookmarkID) error
	BookmarkStats(context.Context, domain.SessionID) (BookmarkStats, error)
}
