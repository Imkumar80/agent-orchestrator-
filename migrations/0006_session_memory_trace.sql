CREATE TABLE session_memory_trace (
    session_id TEXT PRIMARY KEY NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    trace_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);
