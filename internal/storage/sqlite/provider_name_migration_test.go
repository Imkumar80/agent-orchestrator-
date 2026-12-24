package sqlite

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/migrations"
)

// versionEightDatabase holds one session per old name, each with everything
// that can belong to a session. The path can be opened normally afterwards.
func versionEightDatabase(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "version-eight.db")
	db, err := sql.Open("sqlite", makeDSN(path, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY NOT NULL, name TEXT NOT NULL, applied_at TEXT NOT NULL)`)
	files, _ := fs.Glob(migrations.Files, "*.sql")
	now := formatTime(time.Now())
	for i, name := range files[:8] {
		raw, _ := migrations.Files.ReadFile(name)
		run(string(raw))
		run(`INSERT INTO schema_migrations VALUES(?,?,?)`, i+1, name, now)
	}
	for _, name := range []string{"codex", "claude", "opencode", "hermes", "openclaw"} {
		run(`INSERT INTO sessions(id,task_id,provider,native_provider_session_id,status,created_at,updated_at,error_code,error_message,usage_json,request_hash) VALUES(?,?,?,'native','failed',?,?,'code','message','{"input_tokens":7}','hash')`, "ses-"+name, "task-"+name, name, now, now)
		run(`INSERT INTO session_memory_trace VALUES(?,'{"query":"kept"}',?)`, "ses-"+name, now)
		run(`INSERT INTO memories(id,scope,scope_id,memory_type,content,source,confidence,importance,session_id,created_at,updated_at) VALUES(?,'session',?,'semantic','kept','user',1,3,?,?,?)`, "mem-"+name, "ses-"+name, "ses-"+name, now, now)
	}
	return db, path
}

func dump(t *testing.T, db *sql.DB) (rows [][]string) {
	t.Helper()
	for _, query := range []string{
		`SELECT id,task_id,provider,native_provider_session_id,status,created_at,updated_at,error_code,error_message,usage_json,request_hash FROM sessions ORDER BY id`,
		`SELECT session_id,trace_json,created_at,'','','','','','','','' FROM session_memory_trace ORDER BY session_id`,
		`SELECT id,session_id,content,created_at,updated_at,'','','','','','' FROM memories ORDER BY id`,
	} {
		result, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for result.Next() {
			row := make([]string, 11)
			targets := make([]any, len(row))
			for i := range row {
				targets[i] = &row[i]
			}
			if err := result.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		if err := result.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

func TestProviderNameMigrationKeepsEverything(t *testing.T) {
	db, path := versionEightDatabase(t)
	before := dump(t, db)
	if len(before) != 15 {
		t.Fatalf("%d rows prepared", len(before))
	}
	_ = db.Close()
	repo, err := Open(context.Background(), Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if after := dump(t, repo.db); !reflect.DeepEqual(before, after) {
		t.Fatalf("records changed:\n%v\n%v", before, after)
	}
	custom := validSession()
	custom.ID, custom.Provider = "custom", "my-agent"
	if err := repo.Create(context.Background(), custom); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "Codex", "a b", "a;b", "aé", "a123456789012345678901234567890123456789x"} {
		if _, err := repo.db.Exec(`INSERT INTO sessions(id,task_id,provider,status,created_at,updated_at) VALUES('bad','t',?,'pending','1','1')`, name); err == nil {
			t.Errorf("the database accepted %q", name)
		}
	}
	var index, enforced int
	_ = repo.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='sessions_task_id'`).Scan(&index)
	_ = repo.db.QueryRow(`PRAGMA foreign_keys`).Scan(&enforced)
	if index != 1 || enforced != 1 {
		t.Errorf("index=%d foreign_keys=%d", index, enforced)
	}
	if _, err := repo.db.Exec(`INSERT INTO session_memory_trace VALUES('missing','{}','1')`); err == nil {
		t.Error("traces no longer refer to sessions")
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	if repo, err = Open(context.Background(), Config{Path: path}); err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	all, err := repo.List(context.Background())
	if err != nil || len(all) != 6 {
		t.Fatalf("%d sessions after reopening, %v", len(all), err)
	}
	if got, err := repo.Get(context.Background(), "custom"); err != nil || got.Provider != domain.AgentProvider("my-agent") {
		t.Errorf("custom session = %+v, %v", got, err)
	}
	if got, err := repo.Get(context.Background(), "ses-claude"); err != nil || got.Usage == nil || got.MemoryTrace == nil {
		t.Errorf("old session = %+v, %v", got, err)
	}
}

func TestFailedProviderNameMigrationChangesNothing(t *testing.T) {
	db, _ := versionEightDatabase(t)
	for _, query := range []string{`PRAGMA foreign_keys=OFF`, `INSERT INTO session_memory_trace VALUES('missing','{}','1')`, `PRAGMA foreign_keys=ON`} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	before := dump(t, db)
	if err := applyMigrations(context.Background(), db); err == nil {
		t.Fatal("a dangling trace was accepted")
	}
	var versions int
	_ = db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&versions)
	if after := dump(t, db); versions != 8 || !reflect.DeepEqual(before, after) {
		t.Errorf("version %d; records changed: %t", versions, !reflect.DeepEqual(before, after))
	}
}
