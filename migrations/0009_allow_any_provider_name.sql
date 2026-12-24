-- Replaces the fixed list of provider names with a check of their characters.
PRAGMA defer_foreign_keys = ON;

-- Dropping the sessions table deletes its rows, which cascades to the traces.
CREATE TEMP TABLE provider_name_traces AS
    SELECT session_id, trace_json, created_at FROM session_memory_trace;

CREATE TABLE sessions_new (
    id TEXT PRIMARY KEY NOT NULL,
    task_id TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (
        length(provider) BETWEEN 1 AND 40 AND provider NOT GLOB '*[^a-z0-9-]*'
    ),
    native_provider_session_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN (
        'pending', 'starting', 'running', 'waiting_for_input', 'cancelling',
        'completed', 'failed', 'interrupted'
    )),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL CHECK (updated_at >= created_at),
    error_code TEXT,
    error_message TEXT,
    usage_json TEXT,
    request_hash TEXT NOT NULL DEFAULT '',
    CHECK (
        (error_code IS NULL AND error_message IS NULL) OR
        (error_code IS NOT NULL AND error_message IS NOT NULL)
    )
);

INSERT INTO sessions_new (
    id, task_id, provider, native_provider_session_id, status,
    created_at, updated_at, error_code, error_message, usage_json, request_hash
)
SELECT id, task_id, provider, native_provider_session_id, status,
       created_at, updated_at, error_code, error_message, usage_json, request_hash
FROM sessions;

DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;
CREATE INDEX sessions_task_id ON sessions(task_id);

DELETE FROM session_memory_trace;
INSERT INTO session_memory_trace (session_id, trace_json, created_at)
    SELECT session_id, trace_json, created_at FROM provider_name_traces;
DROP TABLE provider_name_traces;

-- As in migration 0005: check the final foreign keys and fail on any dangling row.
CREATE TEMP TABLE provider_name_fk_guard (
    violations INTEGER NOT NULL CHECK (violations = 0)
);
INSERT INTO provider_name_fk_guard
SELECT COUNT(*) FROM pragma_foreign_key_check;
DROP TABLE provider_name_fk_guard;
PRAGMA defer_foreign_keys = OFF;
