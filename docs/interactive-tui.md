# Interactive terminal UI

The interactive terminal UI (TUI) is an HTTP client for the running Agent
Orchestrator server. It does not access SQLite or launch providers directly.
Use Go 1.26 or later to build the project.

## Start the server and TUI

Start the server in one terminal:

```powershell
$env:ORCHESTRATOR_HTTP_ADDR = '127.0.0.1:8080'
$env:ORCHESTRATOR_SQLITE_PATH = './data/orchestrator.db'
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex'
go run ./cmd/orchestrator serve
```

Then start the TUI in another terminal:

```powershell
go run ./cmd/orchestrator tui
```

The TUI uses the CLI server URL setting: `--server URL` or
`ORCHESTRATOR_SERVER_URL`, defaulting to `http://127.0.0.1:8080`.

## Screens and navigation

- **Dashboard** shows server health, session totals, provider availability,
  and recent sessions.
- **New Task** collects a description, an available provider, and an absolute
  working directory. The returned session ID and status mean the server
  accepted the request; they do not mean the task completed.
- **Sessions** lists persisted sessions, sorted by most recently updated.
  It shows IDs, provider, status, timestamps, and any safe session error
  information.
- **Session Detail** shows the selected session's available metadata and
  live events. It does not show task descriptions or working directories,
  which are not exposed by the session API.
- **Providers** shows executable/configuration, authentication, ACP session and
  model-readiness facts. Press `p` for a non-model probe; registration alone does
  not make a provider selectable in New Task.
- **Doctor** shows HTTP, SQLite, workspace, daemon and provider checks. It never
  submits a model request automatically.
- **Settings** shows the active daemon/workspace settings and explains how to
  edit the confirmed local profile with `setup`, then restart.
- **Workspace Results** inspects the configured workspace through the HTTP API,
  using rooted, bounded, read-only access. Enter opens an entry; Backspace goes
  to its parent. This does not establish that a file belongs to a particular task.
- **Help** explains execution, cancellation, readiness and live-only events.

For the guided flow, build the CLI, run `agent-orchestrator setup`, then
`agent-orchestrator start`. Start owns and gracefully stops its new daemon when
the TUI quits; it leaves a matching previously running daemon independently owned.
`PgUp`/`PgDown` scroll operational screens. Detailed behavior and verification
limits are in [productization](productization.md).

Use `Up`/`Down` (or `j`/`k`) to move through sidebar items or sessions, and
`Enter` to open the selected item. In the Sessions list, `r` refreshes and
`Esc` returns to the dashboard. In Session Detail, `r` fetches authoritative
session state, `e` refreshes the state and reconnects to live events, and
`Esc` returns to Sessions. Press `?` for the in-app help and `q` to quit.

In Session Detail, `c` opens a confirmation prompt for sessions in
`running`, `waiting_for_input`, or `cancelling`; press `y` to submit the
cancellation request or `n`/`Esc` to dismiss it. An accepted asynchronous
request may remain `cancelling` until the server observes execution terminate.
The terminal status reflects the observed outcome.

## Event and recovery limits

Events are live-only, held in memory, and have no replay cursor. A reconnect
can miss events emitted while the client was disconnected. The UI fetches the
latest session snapshot after a stream ends or is reconnected; it never treats
stream EOF as proof that a session completed. The server may disconnect a
slow subscriber. The current client cannot confirm the SSE connection until
an event arrives, and event history is not a persisted transcript.

The event view is bounded in memory. Provider payloads are displayed as
compact JSON where possible, truncated for readability. They are event data,
not a complete execution log.
