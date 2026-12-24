# 0014. Harden ownership, delivery and API access

- Status: Accepted
- Date: 2026-12-24
- Supersedes: None
- Superseded by: None

## Context

An audit at commit `11dac8e` reproduced 16 defects. Several shared a cause: a
temporary condition (a full queue, a missed lease renewal, a slow agent start) was
treated as a final failure, or a request was reported as if it were its result.

## Decision

- **Backpressure:** a full ACP queue stops the reader, so the agent waits on its own
  pipe. Memory stays bounded and nothing is dropped. Only a queue without any
  progress for a whole timeout ends the connection.
- **Ownership:** an operating system file lock proves whether another server runs.
  The SQLite lease remains for older builds and unsupported platforms.
- **Agent lifetime:** job objects on Windows, a guard process on Unix and a startup
  search by environment marker on Linux. PIDs are not stored, as they can be reused.
- **Idempotency:** the task ID and a hash of the request are stored with the session
  in one statement. A repeated request returns the existing session.
- **API access:** `Host` and `Origin` are checked on every request, a non-loopback
  address needs a token, and tasks are confined to a configured workspace.
- **Cancellation:** `acknowledged` is only reported once the execution was
  interrupted. An agent that had to be killed is stored as `interrupted` with the
  code `cancellation_forced`.

## Consequences

The database gains migration 0008, which older builds refuse to open. A server that
listens on a non-loopback address without a token no longer starts. Agents no longer
see secret-looking variables unless they are listed. Each agent on Unix has one
additional small process. Reusing a task ID for a different task is now an error.

## Alternatives considered

- Larger queues: rejected, as they only move the burst size that fails.
- `PR_SET_PDEATHSIG`: rejected, as it is Linux-only, follows the starting thread
  instead of the process, and does not cover descendants.
- An always-required token: safer against other local programs, but it breaks every
  existing setup. It is available as an option.
- A mandatory workspace: rejected for the same reason; its absence is logged.
