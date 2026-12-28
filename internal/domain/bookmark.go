package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrBookmarkNotFound  = errors.New("bookmark not found")
	ErrBookmarkIntegrity = errors.New("bookmark content does not match its hash")
	ErrBookmarkConflict  = errors.New("bookmark already exists with different content")
	ErrInvalidBookmark   = errors.New("invalid bookmark")
)

// BookmarkID identifies one stored observation inside one session.
type BookmarkID string

// Bookmark is the exact original text of one completed tool observation, kept
// outside the agent's active context (experimental Recoverable Context
// Management). It is immutable except for RetrievalCount.
type Bookmark struct {
	ID            BookmarkID        `json:"id"`
	SessionID     SessionID         `json:"session_id"`
	ObservationID string            `json:"observation_id"`
	Tool          string            `json:"tool"`
	Content       string            `json:"content"`
	ContentHash   string            `json:"content_hash"`
	CreatedAt     time.Time         `json:"created_at"`
	BranchID      string            `json:"branch_id,omitempty"`
	Provenance    map[string]string `json:"provenance,omitempty"`
	// RetrievalCount is how many times the original was loaded back.
	RetrievalCount int64 `json:"retrieval_count"`
}

// HashContent returns the lowercase hex SHA-256 of content.
func HashContent(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// NewBookmarkID derives a deterministic ID from the session and observation.
// The same observation always gets the same ID, and two sessions never share one.
func NewBookmarkID(session SessionID, observationID string) BookmarkID {
	sum := sha256.Sum256([]byte(string(session) + "\x00" + observationID))
	return BookmarkID("bm_" + hex.EncodeToString(sum[:6]))
}

// NewBookmark builds a valid bookmark with a derived ID and content hash.
func NewBookmark(session SessionID, observationID, tool, content, branch string, provenance map[string]string, at time.Time) Bookmark {
	return Bookmark{
		ID: NewBookmarkID(session, observationID), SessionID: session, ObservationID: observationID,
		Tool: tool, Content: content, ContentHash: HashContent(content), CreatedAt: at.UTC(),
		BranchID: branch, Provenance: provenance,
	}
}

// Validate checks required fields and that ID and hash match their inputs.
func (b Bookmark) Validate() error {
	switch {
	case strings.TrimSpace(string(b.SessionID)) == "":
		return fmt.Errorf("%w: session ID is required", ErrInvalidBookmark)
	case strings.TrimSpace(b.ObservationID) == "":
		return fmt.Errorf("%w: observation ID is required", ErrInvalidBookmark)
	case strings.TrimSpace(b.Tool) == "":
		return fmt.Errorf("%w: tool is required", ErrInvalidBookmark)
	case b.CreatedAt.IsZero():
		return fmt.Errorf("%w: created time is required", ErrInvalidBookmark)
	case b.ID != NewBookmarkID(b.SessionID, b.ObservationID):
		return fmt.Errorf("%w: ID does not match session and observation", ErrInvalidBookmark)
	}
	if b.Provenance != nil {
		if _, err := json.Marshal(b.Provenance); err != nil {
			return fmt.Errorf("%w: provenance: %v", ErrInvalidBookmark, err)
		}
	}
	return nil
}

// VerifyIntegrity recomputes the content hash.
func (b Bookmark) VerifyIntegrity() error {
	if b.ContentHash == "" || HashContent(b.Content) != b.ContentHash {
		return fmt.Errorf("%w: %s", ErrBookmarkIntegrity, b.ID)
	}
	return nil
}
