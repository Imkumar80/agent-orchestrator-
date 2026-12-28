# RCM implementation map

Off by default: `ORCHESTRATOR_RCM_ENABLED=true` turns it on, `ORCHESTRATOR_RCM_MIN_BYTES`
(default 512) sets the smallest observation replaced. When off, providers get the broker
exactly as before, the new routes answer 404, and nothing is written.

| Piece | File |
| --- | --- |
| Bookmark type, ID derivation (`bm_` + first 12 hex of sha256(session, observation)), SHA-256 content hash | `internal/domain/bookmark.go` |
| Repository port | `internal/ports/bookmark_repository.go` |
| SQLite table `context_bookmarks` (PK session_id+id, FK to sessions, unique observation per session) | `migrations/0010_create_context_bookmarks.sql`, `internal/storage/sqlite/bookmark_repository.go` |
| Manager: `Capture`, `Intercept`, `Load` (verifies hash, counts retrievals), `List`, `Stats`, `Verify`; reference format | `internal/rcm/manager.go` |
| Stage 0 / Stage 2 compaction over orchestrator-owned context entries | `internal/rcm/compactor.go` |
| Passive Codex capture | `internal/rcm/capture.go`, wired in `internal/app/app.go` |
| HTTP: `GET /api/v1/sessions/{id}/bookmarks` (metadata), `.../bookmarks/{bookmark_id}` (exact content; 404 other session, 409 corrupt) | `internal/api/bookmark_handlers.go` |
| Config | `internal/config/config.go` |
| Scripted evaluation | `internal/rcm/eval`, `cmd/rcm-eval` |

Each bookmark stores session ID, observation ID, tool, original content, content hash,
timestamp, branch ID (the execution/branch association), provenance map, retrieval count.

Existing code touched: `config.go` (two fields), `api/server.go` + `handlers.go` (one
dependency, two routes), `app.go` (wiring), and one existing test whose hard-coded
migration count went from 9 to 10. No existing context-engine code was changed.

Tests: `internal/rcm/manager_test.go` (exact recovery, deterministic IDs, idempotence and
conflict, session isolation, restart + tamper detection, disabled = no-op, stages,
publisher capture), `internal/storage/sqlite/bookmark_repository_test.go`,
`internal/api/bookmark_handlers_test.go`, `internal/config/config_test.go`,
`internal/rcm/eval/eval_test.go` (determinism, invariants).
