package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/migrations"
)

func versionFourClaudeDatabase(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "version-four.db")
	db, err := sql.Open("sqlite", makeDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY NOT NULL, name TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"0001_create_sessions.sql", "0002_create_daemon_lease.sql", "0003_create_memories.sql", "0004_add_cancelling_session_status.sql"} {
		raw, err := migrations.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,?)`, i+1, name, formatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestClaudeMigrationPreservesVersionFourSessionsAndMemories(t *testing.T) {
	db := versionFourClaudeDatabase(t)
	repo := &Repository{db: db}
	legacy := validSession()
	// Raw SQL, because Repository.Create writes columns added after version four.
	if _, err := db.Exec(`INSERT INTO sessions(id,task_id,provider,status,created_at,updated_at) VALUES(?,?,?,?,?,?)`, legacy.ID, legacy.TaskID, legacy.Provider, legacy.Status, formatTime(legacy.CreatedAt), formatTime(legacy.UpdatedAt)); err != nil {
		t.Fatal(err)
	}
	memory := validMemory("preserved-claude-migration")
	memory.SessionID = &legacy.ID
	if err := repo.CreateMemory(context.Background(), memory); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Get(context.Background(), legacy.ID); err != nil || got.Provider != legacy.Provider || got.Status != legacy.Status {
		t.Fatalf("legacy session=%+v err=%v", got, err)
	}
	if got, err := repo.GetMemory(context.Background(), memory.ID); err != nil || got.SessionID == nil || *got.SessionID != legacy.ID {
		t.Fatalf("linked memory lost: %+v err=%v", got, err)
	}
	claude := validSession()
	claude.ID = "claude-migration-session"
	claude.Provider = domain.AgentProvider("claude")
	// Raw SQL independently checks the constraint; domain validation is tested
	// separately, so changing only the Go enum cannot make this regression pass.
	if _, err := db.Exec(`INSERT INTO sessions(id,task_id,provider,status,created_at,updated_at) VALUES(?,?,?,?,?,?)`, claude.ID, claude.TaskID, claude.Provider, claude.Status, formatTime(claude.CreatedAt), formatTime(claude.UpdatedAt)); err != nil {
		t.Fatalf("Claude constraint still rejected: %v", err)
	}
	if got, err := repo.Get(context.Background(), claude.ID); err != nil || got.Provider != claude.Provider {
		t.Fatalf("Claude round trip=%+v err=%v", got, err)
	}
	if err := applyMigrations(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violation after Claude migration")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeMigrationRejectsDanglingForeignKeysAtomically(t *testing.T) {
	db := versionFourClaudeDatabase(t)
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now())
	if _, err := db.Exec(`INSERT INTO memories(id,scope,scope_id,memory_type,content,source,confidence,importance,session_id,created_at,updated_at) VALUES('dangling','global','','semantic','preserve','user',1,3,'missing-session',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(context.Background(), db); err == nil {
		t.Fatal("migration accepted a dangling foreign key")
	}
	var applied, memories, enabled int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=5`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM memories WHERE id='dangling'`).Scan(&memories); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if applied != 0 || memories != 1 || enabled != 1 {
		t.Fatalf("migration did not roll back safely: applied=%d memory=%d fk=%d", applied, memories, enabled)
	}
	if _, err := db.Exec(`INSERT INTO sessions(id,task_id,provider,status,created_at,updated_at) VALUES('not-committed','task','claude','pending',?,?)`, now, now); err == nil {
		t.Fatal("provider constraint changed despite migration rollback")
	}
}
