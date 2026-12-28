// Package rcm implements experimental Recoverable Context Management: tool
// observations are stored verbatim outside the active context and replaced by
// compact references the agent can load back. It is off by default and never
// calls a model. It can only shrink a context that the orchestrator owns; see
// docs/rcm/02_feasibility_report.md for why that excludes the Codex adapter.
package rcm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

// DefaultMinBytes is the smallest observation worth replacing; a reference is
// itself about 150 bytes.
const DefaultMinBytes = 512

var ErrDisabled = errors.New("recoverable context management is disabled")

// Config switches RCM on. The zero value is off.
type Config struct {
	Enabled  bool
	MinBytes int
}

// Observation is one completed tool result.
type Observation struct {
	SessionID     domain.SessionID
	ObservationID string
	Tool          string
	Content       string
	BranchID      string
	Provenance    map[string]string
}

// Manager stores and loads bookmarks. Safe for concurrent use.
type Manager struct {
	repo   ports.BookmarkRepository
	config Config
	now    func() time.Time
}

func NewManager(repo ports.BookmarkRepository, config Config, now func() time.Time) (*Manager, error) {
	if repo == nil {
		return nil, errors.New("bookmark repository is nil")
	}
	if config.MinBytes <= 0 {
		config.MinBytes = DefaultMinBytes
	}
	if now == nil {
		now = time.Now
	}
	return &Manager{repo: repo, config: config, now: now}, nil
}

func (m *Manager) Enabled() bool { return m != nil && m.config.Enabled }

// Capture stores the original observation and returns its bookmark. It does not
// change any context. Repeating the same observation is a no-op.
func (m *Manager) Capture(ctx context.Context, o Observation) (domain.Bookmark, error) {
	if !m.Enabled() {
		return domain.Bookmark{}, ErrDisabled
	}
	b := domain.NewBookmark(o.SessionID, o.ObservationID, o.Tool, o.Content, o.BranchID, o.Provenance, m.now())
	if err := m.repo.SaveBookmark(ctx, b); err != nil {
		return domain.Bookmark{}, err
	}
	return b, nil
}

// Intercept is the tool-result interception point: it returns what the agent's
// active context should contain for this observation. Disabled, ineligible or
// already-compact results come back unchanged and are not stored. Eligible ones
// are stored first, and only then replaced, so a storage failure never loses data.
func (m *Manager) Intercept(ctx context.Context, o Observation) (text string, replaced bool, err error) {
	if !m.Enabled() || !m.eligible(o.Content) {
		return o.Content, false, nil
	}
	b, err := m.Capture(ctx, o)
	if err != nil {
		return o.Content, false, err
	}
	return Reference(b), true, nil
}

func (m *Manager) eligible(content string) bool {
	return len(content) >= m.config.MinBytes && !IsReference(content)
}

// Load returns the exact original, after verifying its hash. Another session's
// ID is reported as not found. Each successful load is counted.
func (m *Manager) Load(ctx context.Context, session domain.SessionID, id domain.BookmarkID) (domain.Bookmark, error) {
	if !m.Enabled() {
		return domain.Bookmark{}, ErrDisabled
	}
	b, err := m.repo.GetBookmark(ctx, session, id)
	if err != nil {
		return domain.Bookmark{}, err
	}
	if err := b.VerifyIntegrity(); err != nil {
		return domain.Bookmark{}, err
	}
	if err := m.repo.RecordBookmarkRetrieval(ctx, session, id); err != nil {
		return domain.Bookmark{}, err
	}
	b.RetrievalCount++
	return b, nil
}

// List returns a session's bookmarks, with content, in capture order.
func (m *Manager) List(ctx context.Context, session domain.SessionID) ([]domain.Bookmark, error) {
	if !m.Enabled() {
		return nil, ErrDisabled
	}
	return m.repo.ListBookmarks(ctx, session)
}

func (m *Manager) Stats(ctx context.Context, session domain.SessionID) (ports.BookmarkStats, error) {
	if !m.Enabled() {
		return ports.BookmarkStats{}, ErrDisabled
	}
	return m.repo.BookmarkStats(ctx, session)
}

// Verify recomputes every hash in a session and returns the IDs that fail.
func (m *Manager) Verify(ctx context.Context, session domain.SessionID) (corrupt []domain.BookmarkID, err error) {
	items, err := m.List(ctx, session)
	if err != nil {
		return nil, err
	}
	for _, b := range items {
		if b.VerifyIntegrity() != nil {
			corrupt = append(corrupt, b.ID)
		}
	}
	return corrupt, nil
}

var referencePattern = regexp.MustCompile(`^\[rcm:bookmark id=(bm_[0-9a-f]{12}) tool=\S+ bytes=(\d+) sha256=[0-9a-f]{12}`)

// Reference is the compact text that replaces an observation in the context.
func Reference(b domain.Bookmark) string {
	return fmt.Sprintf("[rcm:bookmark id=%s tool=%s bytes=%d sha256=%.12s - original output stored outside the context; call rcm_load(\"%s\") to read it exactly]",
		b.ID, safeTool(b.Tool), len(b.Content), b.ContentHash, b.ID)
}

// IsReference reports whether text is an RCM reference.
func IsReference(text string) bool { return referencePattern.MatchString(text) }

// ParseReference returns the bookmark ID and original byte length in a reference.
func ParseReference(text string) (domain.BookmarkID, int, bool) {
	m := referencePattern.FindStringSubmatch(text)
	if m == nil {
		return "", 0, false
	}
	n, _ := strconv.Atoi(m[2])
	return domain.BookmarkID(m[1]), n, true
}

func safeTool(tool string) string {
	out := []rune(tool)
	for i, r := range out {
		if r == ' ' || r == ']' || r < 0x21 {
			out[i] = '_'
		}
	}
	return string(out)
}
