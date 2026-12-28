package rcm

import (
	"context"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// EntryKind says what an entry of an agent's active context is.
type EntryKind string

const (
	KindUser        EntryKind = "user"
	KindReasoning   EntryKind = "reasoning"
	KindObservation EntryKind = "observation"
	KindLoad        EntryKind = "load" // text the agent explicitly loaded back
)

// Entry is one item of an agent context that the orchestrator owns.
type Entry struct {
	Turn          int
	Kind          EntryKind
	Tool          string
	ObservationID string
	BranchID      string // empty for the main context
	Content       string
}

// CompactClosedBranches is Stage 0: observations that belong to a finished
// branch become references. Reasoning stays verbatim. The input is not changed.
func (m *Manager) CompactClosedBranches(ctx context.Context, session domain.SessionID, entries []Entry, closed map[string]bool) ([]Entry, int, error) {
	return m.compact(ctx, session, entries, func(e Entry) bool { return e.BranchID != "" && closed[e.BranchID] })
}

// CompactOlder is Stage 2: main-context observations from turns before
// currentTurn-keepTurns become references.
func (m *Manager) CompactOlder(ctx context.Context, session domain.SessionID, entries []Entry, currentTurn, keepTurns int) ([]Entry, int, error) {
	return m.compact(ctx, session, entries, func(e Entry) bool { return e.BranchID == "" && e.Turn < currentTurn-keepTurns })
}

func (m *Manager) compact(ctx context.Context, session domain.SessionID, entries []Entry, pick func(Entry) bool) ([]Entry, int, error) {
	out := append([]Entry(nil), entries...)
	replaced := 0
	if !m.Enabled() {
		return out, 0, nil
	}
	for i, e := range out {
		if e.Kind != KindObservation || !pick(e) {
			continue
		}
		text, did, err := m.Intercept(ctx, Observation{SessionID: session, ObservationID: e.ObservationID, Tool: e.Tool, Content: e.Content, BranchID: e.BranchID})
		if err != nil {
			return entries, 0, err
		}
		if did {
			out[i].Content = text
			replaced++
		}
	}
	return out, replaced, nil
}

// Size is the byte length of the entries' content, the active-context measure
// used by the evaluation. It is a count, not a token estimate.
func Size(entries []Entry) int {
	n := 0
	for _, e := range entries {
		n += len(e.Content)
	}
	return n
}
