PRAGMA defer_foreign_keys = ON;

CREATE TABLE sessions_new (
    id TEXT PRIMARY KEY NOT NULL,
    task_id TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (provider IN ('codex', 'claude', 'opencode', 'hermes', 'openclaw')),
    native_provider_session_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN (
        'pending', 'starting', 'running', 'waiting_for_input', 'cancelling',
        'completed', 'failed', 'interrupted'
    )),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL CHECK (updated_at >= created_at),
    error_code TEXT,
    error_message TEXT,
    CHECK (
        (error_code IS NULL AND error_message IS NULL) OR
        (error_code IS NOT NULL AND error_message IS NOT NULL)
    )
);

INSERT INTO sessions_new (
    id, task_id, provider, native_provider_session_id, status,
    created_at, updated_at, error_code, error_message
)
SELECT id, task_id, provider, native_provider_session_id, status,
       created_at, updated_at, error_code, error_message
FROM sessions;

DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;

-- SQLite's deferred counter can retain the temporary DROP-parent violation
-- after table replacement. Check actual final foreign keys before resetting
-- that counter; fail the transaction rather than accepting any dangling row.
CREATE TEMP TABLE claude_migration_fk_guard (
    violations INTEGER NOT NULL CHECK (violations = 0)
);
INSERT INTO claude_migration_fk_guard
SELECT COUNT(*) FROM pragma_foreign_key_check;
DROP TABLE claude_migration_fk_guard;
PRAGMA defer_foreign_keys = OFF;
