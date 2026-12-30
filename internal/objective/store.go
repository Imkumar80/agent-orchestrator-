package objective

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Event kinds. KindHuman marks decisions made by a person.
const (
	KindHuman = "human"
	KindState = "state"
)

// Event is one line of an objective's history.
type Event struct {
	Time    time.Time `json:"time"`
	Task    string    `json:"task,omitempty"`
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
}

// ErrNotFound means that no objective has the given ID.
var ErrNotFound = errors.New("objective not found")

const schemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS objectives (
    id TEXT PRIMARY KEY NOT NULL,
    status TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    state_json TEXT NOT NULL,
    cancel_requested INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS objective_events (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    objective_id TEXT NOT NULL REFERENCES objectives(id) ON DELETE CASCADE,
    time TEXT NOT NULL,
    task TEXT NOT NULL,
    kind TEXT NOT NULL,
    message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS objective_events_objective ON objective_events(objective_id);`

// Store keeps objectives in their own SQLite file, apart from the server's
// database. The process that holds an objective's lock is its only writer, so
// each change replaces the whole state at once.
type Store struct{ db *sql.DB }

// OpenStore opens or creates the file.
func OpenStore(ctx context.Context, file string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	// Created here so that only this user can read it.
	created, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := created.Close(); err != nil {
		return nil, err
	}
	location := filepath.ToSlash(file)
	if location[0] != '/' {
		location = "/" + location // A Windows drive.
	}
	dsn := url.URL{Scheme: "file", Path: location, RawQuery: "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var version int
	err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	if err == nil && version > schemaVersion {
		err = fmt.Errorf("%s was written by a newer version", file)
	}
	if err == nil && version < schemaVersion {
		_, err = db.ExecContext(ctx, fmt.Sprintf("%s\nPRAGMA user_version = %d;", schema, schemaVersion))
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open objectives: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Save stores the objective together with the events that explain the change.
func (s *Store) Save(ctx context.Context, o *Objective, events ...Event) error {
	ctx = context.WithoutCancel(ctx) // What happened must be recorded, also while stopping.
	o.UpdatedAt = time.Now().UTC()
	state, err := json.Marshal(o)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save objective: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO objectives (id, status, updated_at, state_json) VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET status = excluded.status, updated_at = excluded.updated_at, state_json = excluded.state_json`,
		o.ID, o.Status, o.UpdatedAt.Format(time.RFC3339Nano), state); err != nil {
		return fmt.Errorf("save objective: %w", err)
	}
	for _, e := range events {
		if _, err := tx.ExecContext(ctx, `INSERT INTO objective_events (objective_id, time, task, kind, message) VALUES (?, ?, ?, ?, ?)`,
			o.ID, e.Time.Format(time.RFC3339Nano), e.Task, e.Kind, e.Message); err != nil {
			return fmt.Errorf("save objective event: %w", err)
		}
	}
	return tx.Commit()
}

// Load returns the saved state.
func (s *Store) Load(ctx context.Context, id string) (*Objective, error) {
	var state []byte
	err := s.db.QueryRowContext(ctx, "SELECT state_json FROM objectives WHERE id = ?", id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	o := new(Objective)
	return o, json.Unmarshal(state, o)
}

// List returns all objectives, newest first.
func (s *Store) List(ctx context.Context) ([]*Objective, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT state_json FROM objectives ORDER BY rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*Objective
	for rows.Next() {
		var state []byte
		o := new(Objective)
		if err := rows.Scan(&state); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(state, o); err != nil {
			return nil, err
		}
		all = append(all, o)
	}
	return all, rows.Err()
}

// Events returns an objective's history, oldest first.
func (s *Store) Events(ctx context.Context, id string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT time, task, kind, message FROM objective_events WHERE objective_id = ? ORDER BY seq", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Event
	for rows.Next() {
		var e Event
		var at string
		if err := rows.Scan(&at, &e.Task, &e.Kind, &e.Message); err != nil {
			return nil, err
		}
		if e.Time, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
}

// RequestCancel asks the process that runs the objective to stop it.
func (s *Store) RequestCancel(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE objectives SET cancel_requested = 1 WHERE id = ?", id)
	return err
}

// cancelRequested ignores the end of ctx: a query that is cut off can keep its
// lock and block the next save.
func (s *Store) cancelRequested(ctx context.Context, id string) bool {
	var requested bool
	err := s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT cancel_requested FROM objectives WHERE id = ?", id).Scan(&requested)
	return err == nil && requested
}
