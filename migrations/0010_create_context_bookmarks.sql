CREATE TABLE context_bookmarks (
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE RESTRICT,
    id TEXT NOT NULL,
    observation_id TEXT NOT NULL CHECK (length(observation_id) > 0),
    tool TEXT NOT NULL CHECK (length(tool) > 0),
    content TEXT NOT NULL,
    content_hash TEXT NOT NULL CHECK (length(content_hash) = 64),
    branch_id TEXT NOT NULL DEFAULT '',
    provenance_json TEXT NOT NULL DEFAULT '{}',
    retrieval_count INTEGER NOT NULL DEFAULT 0 CHECK (retrieval_count >= 0),
    created_at TEXT NOT NULL,
    PRIMARY KEY (session_id, id),
    UNIQUE (session_id, observation_id)
);

CREATE INDEX context_bookmarks_session_created_idx
    ON context_bookmarks(session_id, created_at);
