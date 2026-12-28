package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

var _ ports.BookmarkRepository = (*Repository)(nil)

const bookmarkSelect = `SELECT id,session_id,observation_id,tool,content,content_hash,branch_id,provenance_json,retrieval_count,created_at FROM context_bookmarks`

func (r *Repository) SaveBookmark(ctx context.Context, b domain.Bookmark) error {
	if err := r.check(ctx); err != nil {
		return err
	}
	if err := b.Validate(); err != nil {
		return fmt.Errorf("validate bookmark before save: %w", err)
	}
	provenance, err := json.Marshal(b.Provenance)
	if err != nil || b.Provenance == nil {
		provenance = []byte(`{}`)
	}
	result, err := r.db.ExecContext(ctx, `INSERT INTO context_bookmarks(session_id,id,observation_id,tool,content,content_hash,branch_id,provenance_json,retrieval_count,created_at) VALUES(?,?,?,?,?,?,?,?,0,?) ON CONFLICT(session_id,id) DO NOTHING`,
		string(b.SessionID), string(b.ID), b.ObservationID, b.Tool, b.Content, b.ContentHash, b.BranchID, string(provenance), formatTime(b.CreatedAt))
	if err != nil {
		return fmt.Errorf("save SQLite bookmark %q: %w", b.ID, err)
	}
	if n, _ := result.RowsAffected(); n == 1 {
		return nil
	}
	var stored string
	if err := r.db.QueryRowContext(ctx, `SELECT content_hash FROM context_bookmarks WHERE session_id=? AND id=?`, string(b.SessionID), string(b.ID)).Scan(&stored); err != nil {
		return fmt.Errorf("read existing SQLite bookmark %q: %w", b.ID, err)
	}
	if stored != b.ContentHash {
		return fmt.Errorf("save SQLite bookmark %q: %w", b.ID, domain.ErrBookmarkConflict)
	}
	return nil
}

func (r *Repository) GetBookmark(ctx context.Context, session domain.SessionID, id domain.BookmarkID) (domain.Bookmark, error) {
	if err := r.check(ctx); err != nil {
		return domain.Bookmark{}, err
	}
	b, err := scanBookmark(r.db.QueryRowContext(ctx, bookmarkSelect+` WHERE session_id=? AND id=?`, string(session), string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Bookmark{}, fmt.Errorf("get SQLite bookmark %q: %w", id, domain.ErrBookmarkNotFound)
	}
	if err != nil {
		return domain.Bookmark{}, fmt.Errorf("get SQLite bookmark %q: %w", id, err)
	}
	return b, nil
}

func (r *Repository) ListBookmarks(ctx context.Context, session domain.SessionID) ([]domain.Bookmark, error) {
	if err := r.check(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, bookmarkSelect+` WHERE session_id=? ORDER BY created_at, id`, string(session))
	if err != nil {
		return nil, fmt.Errorf("list SQLite bookmarks: %w", err)
	}
	defer rows.Close()
	var out []domain.Bookmark
	for rows.Next() {
		b, err := scanBookmark(rows)
		if err != nil {
			return nil, fmt.Errorf("scan SQLite bookmark: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *Repository) RecordBookmarkRetrieval(ctx context.Context, session domain.SessionID, id domain.BookmarkID) error {
	if err := r.check(ctx); err != nil {
		return err
	}
	result, err := r.db.ExecContext(ctx, `UPDATE context_bookmarks SET retrieval_count=retrieval_count+1 WHERE session_id=? AND id=?`, string(session), string(id))
	if err != nil {
		return fmt.Errorf("record SQLite bookmark retrieval %q: %w", id, err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return fmt.Errorf("record SQLite bookmark retrieval %q: %w", id, domain.ErrBookmarkNotFound)
	}
	return nil
}

func (r *Repository) BookmarkStats(ctx context.Context, session domain.SessionID) (ports.BookmarkStats, error) {
	if err := r.check(ctx); err != nil {
		return ports.BookmarkStats{}, err
	}
	var s ports.BookmarkStats
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(LENGTH(CAST(content AS BLOB))),0), COALESCE(SUM(retrieval_count),0) FROM context_bookmarks WHERE session_id=?`, string(session)).Scan(&s.Count, &s.ContentBytes, &s.RetrievalCount)
	if err != nil {
		return ports.BookmarkStats{}, fmt.Errorf("read SQLite bookmark stats: %w", err)
	}
	return s, nil
}

func scanBookmark(row rowScanner) (domain.Bookmark, error) {
	var b domain.Bookmark
	var id, session, provenance, created string
	if err := row.Scan(&id, &session, &b.ObservationID, &b.Tool, &b.Content, &b.ContentHash, &b.BranchID, &provenance, &b.RetrievalCount, &created); err != nil {
		return domain.Bookmark{}, err
	}
	b.ID, b.SessionID = domain.BookmarkID(id), domain.SessionID(session)
	if err := json.Unmarshal([]byte(provenance), &b.Provenance); err != nil {
		return domain.Bookmark{}, fmt.Errorf("decode provenance: %w", err)
	}
	if len(b.Provenance) == 0 {
		b.Provenance = nil
	}
	t, err := parseTime(created)
	if err != nil {
		return domain.Bookmark{}, err
	}
	b.CreatedAt = t
	return b, nil
}
