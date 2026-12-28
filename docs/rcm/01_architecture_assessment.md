# RCM Phase 1: architecture assessment

Written before any Go code was changed. Method: read the source of the
`feat/rcm` clone (commit as cloned), no code run, no model called. Repository
text was treated as data.

Source paper (fetched via web fetch, summarized by the fetch tool, so treat the
details as a secondary summary): "Recoverable Context Compression for
Long-Horizon LLM Agents", arXiv 2612.12493. Context Bookmarking (CB) saves each
removed item to a bookmark store, leaves a typed pointer in the active context,
and gives the agent `branch`, `return_branch` and `load(id)` tools. Stage 0
(branch close) replaces tool outputs with pointers; Stage 1 summarizes masked
branch transcripts; Stage 2 masks older main-context tool outputs; Stage 3
summarizes older main-context turns.

## 1. The "context engine" does not match the brief

The task description mentions a context engine with disabled / retrieval /
optimized modes. **No such mode switch exists in this repository.** A search for
`optimized`, mode enums and "context engine" finds nothing in Go code. The README
lists "Better context retrieval and context optimization" under *Planned, not
implemented*. What exists (README "Memory and context"):

| Mechanism | Where | Default | What it does |
| --- | --- | --- | --- |
| Memory retrieval | `internal/memory/manager.go`, `ORCHESTRATOR_MEMORY_ENABLED`, `..._CONTEXT_MAX_BYTES` (4000) | on | word-match SQLite memories, appended as "untrusted reference data" |
| Code search `run --context` | `internal/codecontext`, `internal/cli/run.go` | off, experimental | `git grep` around names in the task, <= 10,000 bytes, first attempt only |

So "baseline" = these two as they are. RCM is added next to them; neither is
modified. There is no "optimized" mode to preserve or compare against.

## 2. Where context is built, consumed, retained, discarded

All of this is *prompt-construction* context. The orchestrator never holds the
agent's running conversation.

1. `internal/cli/run.go`: optional `codecontext.Find` result goes into `Task.Context`
   (first attempt only; cleared for retries, line ~309). Retry on test failure sends
   test output; Codex continues its native thread (`ContinueSessionID`), ACP agents
   start a fresh conversation with task + test output + code so far.
2. `internal/orchestrator/coordinator.go` `Execute`: appends `Task.Context` to the
   description; memory lookup (`BuildTaskContextResult`) uses the task alone and skips
   it for continued conversations.
3. `internal/session/manager.go` `start`: builds `ports.StartRequest{Task, MemoryContext,
   Continue}`, saves a `SessionMemoryTrace` in SQLite, calls `Provider.Start`.
4. Codex `executionPrompt` (provider.go:261) wraps task and memory as JSON strings and
   writes them to `codex exec --json -` on stdin. This is the last point the orchestrator
   influences what the model sees.
5. After that, the agent process owns the context. The orchestrator only reads stdout.

Retained: sessions, memory trace, usage_json, memories (SQLite). Events: in-memory
broker only, bounded per subscriber, **not persisted or replayable** (README
Limitations). Discarded: all agent tool output beyond the bounded event ring buffer
(`providers.BoundOutput`, `EventBuffer`).

## 3. Verified: the Codex adapter has no control over tool observations

Checked in `internal/providers/codex/provider.go`:

- Invocation: `codex exec [resume] --json --cd .. --sandbox .. --config approval_policy=.. [--model ..] -`.
  Prompt on stdin, one process per turn. No flag, config key or hook in use for
  tool results, context window, or MCP servers.
- `readOutput` is a passive line scanner over stdout. Parsed types: `thread.started`,
  `turn.started/completed/failed`, `usage`. Everything else is re-emitted as an opaque
  `output` event (`{"stream","data"}`).
- Tool executions (`item.completed` with command/file items) happen **inside** the Codex
  process. They are seen only after the fact, and cannot be edited, held back or replaced.
- `Send` returns `ErrUnsupportedOperation`; there is no mid-turn input channel.
  Capabilities: Streaming, Interruption, MemoryContext, Continuation only.
- Usage: `turn.completed.usage` at turn end, plus the Codex rollout file for running totals
  (`live_usage.go`, an undocumented internal format, treated as optional).
- Codex rollout/session files are owned by Codex; rewriting them to compact history would
  be a hack on a private format and is rejected.

Conclusion: **RCM cannot replace observations in Codex's active context through this
adapter.** What the adapter *can* do is observe completed items.

## 4. ACP adapter

`internal/acp/client.go` initializes with an empty `ClientCapabilities{}`, so agents do
not ask the client for `fs/*` or `terminal/*`; the agent runs its tools itself. The only
client-side hook is `session/request_permission` (policy allow/deny) and `session/update`
notifications. No interception of tool results either.

## 5. Lifecycle, persistence, events, recovery

- Coordinator -> `session.Manager` -> provider registry -> adapter; the manager persists
  state transitions in SQLite (`internal/storage/sqlite/repository.go`) and derives the
  outcome from `Wait`.
- SQLite conventions: embedded ordered migrations `migrations/000N_*.sql`, applied inside
  transactions with name checks; repositories implement `ports.*` interfaces; foreign keys
  `REFERENCES sessions(id) ON DELETE RESTRICT`; times as RFC3339 text; `r.check(ctx)` guard.
- Event broker (`internal/events`): session-scoped, bounded, in-memory. The broker is the
  `EventPublisher` handed to adapters (`configuredProvider(cfg, name, broker)`), which
  makes it a clean place to wrap for passive capture without touching adapters.
- Recovery (`internal/recovery`): at startup marks unfinished sessions `interrupted`;
  never resumes work. Bookmarks in SQLite survive this by construction.
- Token metrics: `domain.TokenUsage` (input, cached input, cache-write, output, reasoning),
  provider-reported, nil when unreported. `run` writes `runs.jsonl`. No per-turn active-context
  size is recorded anywhere.
- Tests: fake agent processes via test-binary re-exec; temp SQLite databases; `go test ./...`
  and `go vet` in CI. No lint beyond that.

## 6. Smallest architectural change needed for real active-context replacement

Replacement requires a component that sits between the model and its tools. Options, in
increasing cost:

1. **Orchestrator-owned tool broker** (done here as the `rcm.Interceptor` seam): any
   executor the orchestrator controls routes tool results through the bookmark manager.
   Works for the scripted evaluation agents and any future orchestrator-run agent loop.
2. **Orchestrator-hosted MCP server** exposing `rcm_load(id)` to the agent. Only gives
   retrieval; Codex would still hold the original observation in its own context, so this
   does *not* shrink anything without (3).
3. **A provider whose loop the orchestrator owns** (direct API loop), or an agent that
   delegates its fs/terminal tools to the client over ACP (`ClientCapabilities.fs/terminal`).
   This is the smallest change that gives true replacement with real agents, and it is
   not built here.

For Codex CLI as shipped: capture-only (storage, audit, dedup detection) is possible;
compression is not.
