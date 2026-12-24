-- Identifies the request that created a session, so that repeating it returns
-- the same session instead of starting a second agent.
ALTER TABLE sessions ADD COLUMN request_hash TEXT NOT NULL DEFAULT '';
CREATE INDEX sessions_task_id ON sessions(task_id);
