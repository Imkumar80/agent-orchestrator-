package objective

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

// Memory kinds. Episodic memory is not stored again: it is read from the saved
// objectives, so nothing can invent or change it.
const (
	Semantic    = "semantic"    // A fact about the project.
	Procedural  = "procedural"  // How work is done here. Only a person can put one into use.
	Prospective = "prospective" // Something still to be done.
)

// Memory states. Only an active memory reaches an agent, and only a person's
// decision makes one active.
const (
	MemoryProposed = "proposed"
	MemoryActive   = "active"
	MemoryRejected = "rejected"
	MemoryArchived = "archived" // No longer used, or replaced by a newer version.
)

const (
	maxMemoryBytes = 1000
	// maxRules limits all rules that every agent gets. It is enforced when a rule
	// is added, so that none has to be left out later.
	maxRules     = 8000
	maxProposals = 3 // From one agent.
)

// ErrMemory means that a memory was refused.
var ErrMemory = errors.New("memory refused")

// Memory is one thing worth knowing in later objectives of the same project.
type Memory struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
	Reason  string `json:"reason,omitempty"`
	// Always means that every agent of the project gets it.
	Always bool   `json:"always"`
	Status string `json:"status"`
	// Confidence is 1 for what a person wrote or approved, otherwise 0.5.
	Confidence float64 `json:"confidence"`
	Source     Source  `json:"source"`
	// Files and Commit say what the memory was true about.
	Files     []string  `json:"files,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Version   int       `json:"version"`
	Replaces  string    `json:"replaces,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Source says where a memory comes from. Its parts were checked when it was saved.
type Source struct {
	By        string `json:"by"` // "you", or the name of the task or "review".
	Objective string `json:"objective,omitempty"`
	Attempt   string `json:"attempt,omitempty"`
	Finding   string `json:"finding,omitempty"`
	Quote     string `json:"quote,omitempty"`
}

// proposal is a memory that an agent suggests.
type proposal struct {
	Kind    string `json:"kind"`
	Content string `json:"content"`
	File    string `json:"file"`
	Quote   string `json:"quote"`
	Reason  string `json:"reason"`
}

// Project identifies a repository by the real path of its Git directory, which
// all its worktrees share.
func Project(ctx context.Context, repo string) string {
	dir, err := git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		dir = repo
	}
	if real, err := filepath.EvalSymlinks(filepath.FromSlash(dir)); err == nil {
		dir = real
	}
	dir = filepath.ToSlash(dir)
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return dir
}

// Remember checks and saves a new memory. A person's own memory is active at once.
func (s *Store) Remember(ctx context.Context, m Memory) (Memory, error) {
	refuse := func(format string, args ...any) (Memory, error) {
		return m, fmt.Errorf("%w: %s", ErrMemory, fmt.Sprintf(format, args...))
	}
	m.Content, m.Reason, m.Source.Quote = redact.Event(strings.TrimSpace(m.Content)), clip(redact.Error(m.Reason), 500), clip(redact.Event(m.Source.Quote), 500)
	if !slices.Contains([]string{Semantic, Procedural, Prospective}, m.Kind) {
		return refuse("its kind is %.40q; use %s, %s or %s", m.Kind, Semantic, Procedural, Prospective)
	}
	if m.Content == "" || len(m.Content) > maxMemoryBytes {
		return refuse("it needs 1 to %d bytes of text", maxMemoryBytes)
	}
	if m.Project == "" || m.Source.By == "" {
		return refuse("it has no project or no source")
	}
	m.Always = m.Always || m.Kind == Procedural
	existing, err := s.Memories(ctx, m.Project)
	if err != nil {
		return m, err
	}
	if m.Replaces == "" && slices.ContainsFunc(existing, func(old Memory) bool {
		return old.Kind == m.Kind && old.Status != MemoryArchived && strings.EqualFold(old.Content, m.Content)
	}) {
		return refuse("the project already has it")
	}
	if m.Status == MemoryActive {
		if err := roomForRule(existing, m); err != nil {
			return m, err
		}
	}
	if m.ID, err = randomID("mem_", 6); err != nil {
		return m, err
	}
	m.Version = max(m.Version, 1)
	m.CreatedAt = time.Now().UTC()
	m.UpdatedAt = m.CreatedAt
	data, err := json.Marshal(m)
	if err != nil {
		return m, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return m, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO project_memories (id, project, memory_json) VALUES (?, ?, ?)", m.ID, m.Project, data); err != nil {
		return m, fmt.Errorf("save memory: %w", err)
	}
	if m.Replaces != "" {
		if err := updateMemory(ctx, tx, m.Project, m.Replaces, func(old *Memory) error { old.Status = MemoryArchived; return nil }); err != nil {
			return m, err
		}
	}
	return m, tx.Commit()
}

func roomForRule(existing []Memory, m Memory) error {
	if !m.Always {
		return nil
	}
	total := len(m.Content)
	for _, old := range existing {
		if old.Always && old.Status == MemoryActive && old.ID != m.ID && old.ID != m.Replaces {
			total += len(old.Content)
		}
	}
	if total > maxRules {
		return fmt.Errorf("%w: the rules for every agent would grow to %d bytes, and only %d are allowed; archive one first", ErrMemory, total, maxRules)
	}
	return nil
}

// Decide lets a person change the state of a memory.
func (s *Store) Decide(ctx context.Context, project, id, status string, always bool) (Memory, error) {
	existing, err := s.Memories(ctx, project)
	if err != nil {
		return Memory{}, err
	}
	var decided Memory
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return decided, err
	}
	defer tx.Rollback()
	err = updateMemory(ctx, tx, project, id, func(m *Memory) error {
		if m.Status != MemoryProposed && !(m.Status == MemoryActive && status == MemoryArchived) {
			return fmt.Errorf("%w: %s is already %s", ErrMemory, id, m.Status)
		}
		m.Status = status
		if status == MemoryActive {
			m.Always, m.Confidence = m.Always || always, 1
			if err := roomForRule(existing, *m); err != nil {
				return err
			}
		}
		decided = *m
		return nil
	})
	if err != nil {
		return decided, err
	}
	return decided, tx.Commit()
}

func updateMemory(ctx context.Context, tx *sql.Tx, project, id string, change func(*Memory) error) error {
	var data []byte
	err := tx.QueryRowContext(context.WithoutCancel(ctx), "SELECT memory_json FROM project_memories WHERE id = ? AND project = ?", id, project).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("this project has no memory %q", id)
	}
	if err != nil {
		return err
	}
	var m Memory
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	if err := change(&m); err != nil {
		return err
	}
	m.UpdatedAt = time.Now().UTC()
	if data, err = json.Marshal(m); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE project_memories SET memory_json = ? WHERE id = ?", data, id)
	return err
}

// Memories returns everything stored for one project, oldest first.
func (s *Store) Memories(ctx context.Context, project string) ([]Memory, error) {
	rows, err := s.query(ctx, "SELECT memory_json FROM project_memories WHERE project = ? ORDER BY rowid", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Memory
	for rows.Next() {
		var data []byte
		var m Memory
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		all = append(all, m)
	}
	return all, rows.Err()
}

// History returns the project's objectives, newest first.
func (s *Store) History(ctx context.Context, project string) ([]*Objective, error) {
	all, err := s.List(ctx)
	return slices.DeleteFunc(all, func(o *Objective) bool { return o.Project != project }), err
}

// Outdated says why a memory may no longer be true at commit head, or returns
// "" if nothing speaks against it.
func (m Memory) Outdated(ctx context.Context, repo, head string) string {
	return outdated(ctx, repo, m.Commit, head, m.Files)
}

func outdated(ctx context.Context, repo, commit, head string, files []string) string {
	if commit == "" || len(files) == 0 || commit == head {
		return ""
	}
	changed, err := git(ctx, repo, append([]string{"diff", "--name-only", "--no-renames", commit, head, "--"}, files...)...)
	if err != nil {
		return "the commit it was based on is gone"
	}
	if changed != "" {
		return "changed since: " + strings.ReplaceAll(changed, "\n", ", ")
	}
	return ""
}

// propose saves the memories that an agent suggested, for a person to decide.
// Each must quote a file at commit, or the objective, word for word.
func (e *Engine) propose(ctx context.Context, by string, attempt domain.TaskID, commit string, proposals []proposal) {
	ctx = context.WithoutCancel(ctx)
	for i, p := range proposals {
		if i == maxProposals {
			break
		}
		m := Memory{Project: e.o.Project, Kind: strings.ToLower(strings.TrimSpace(p.Kind)), Content: p.Content, Reason: p.Reason, Status: MemoryProposed, Confidence: 0.5,
			Source: Source{By: by, Objective: e.o.ID, Attempt: string(attempt), Quote: p.Quote}}
		err := func() error {
			if strings.TrimSpace(p.Reason) == "" {
				return errors.New("it gives no reason")
			}
			if strings.TrimSpace(p.File) == "" {
				if !quotes(e.o.Description, p.Quote) {
					return errors.New("its quote is not in the objective, and it names no file")
				}
				return nil
			}
			name, err := ownedPath(p.File)
			if err != nil {
				return err
			}
			content, err := git(ctx, e.o.Repository, "show", commit+":"+name)
			if err != nil {
				return fmt.Errorf("%s does not exist", name)
			}
			if !quotes(content, p.Quote) {
				return fmt.Errorf("its quote is not in %s", name)
			}
			m.Files, m.Commit = []string{name}, commit
			return nil
		}()
		if err == nil {
			m, err = e.Store.Remember(ctx, m)
		}
		if err != nil {
			e.change(say(by, "note: a proposed memory was not kept: %v", err), nil)
			continue
		}
		e.change(say(by, "proposed the memory %s; it is not used before you approve it", m.ID), nil)
	}
}
