# 0017. Coordinate objectives from the CLI with their own store

- Status: Accepted
- Date: 2026-12-30
- Supersedes: None (extends 0004; adds an exception to 0006)
- Superseded by: None

## Context

One goal should be divided between several agents, with dependencies, tests,
integration, recovery and human approval. ADR 0004 left this open. Most of the
work happens in Git worktrees and in the user's test command, which `run`
already handles in the CLI. The server starts agents and has never run a command
that a client names.

## Decision

`agent-orchestrator objective` runs the coordinator in the CLI process. The
engine in `internal/objective` reaches agents only through an interface that the
CLI implements with the HTTP API, so it contains nothing about providers.

State is saved in `objectives.db`, a separate SQLite file next to the run log. An
operating system lock allows one coordinator for each objective. This is the
exception to ADR 0006: the CLI still never opens the server's database.

Integration works like a merge queue. A task is combined with the integration
branch in its own worktree and tested there, and the branch only moves forward to
that commit. A failed combination therefore never has to be undone.

Agents answer in files (a plan, a report) because the protocols share no
structured result. Both are untrusted: plans are validated and need approval, and
a plan written by an agent cannot name a command to run.

## Consequences

- The API does not gain a way to run arbitrary commands.
- The server's database needs no migration, so older builds can still open it.
- An objective makes progress only while a command runs. After a crash or a
  restart, `objective resume` continues it.
- Other API clients and the dashboard cannot see objectives.
- Tests run one at a time, which is slower but avoids clashes over ports, caches
  and memory.

## Alternatives considered

- **Coordinator in the server:** survives a closed terminal, but the API would
  have to accept commands to run and paths to change.
- **Tables in the server's database:** one place for all state, but two processes
  would write to it, and older builds could not open it any more.
- **Merge first and undo after failed tests:** needs a rollback that must itself
  survive a crash.
- **Read the plan from the agent's messages:** agents format messages
  differently, and events are not stored.

## References

- [Objectives](../objectives.md)
- [`internal/objective`](../../internal/objective)
- [`internal/cli/objective.go`](../../internal/cli/objective.go)
