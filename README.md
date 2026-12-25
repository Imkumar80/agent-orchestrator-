# Agent Orchestrator

Agent Orchestrator is a local Go service that starts and tracks coding-agent tasks. It keeps task and session state in SQLite, provides an HTTP API, and includes a command-line client and interactive terminal dashboard.

The orchestrator owns session coordination and lifecycle. Agent-specific execution lives behind provider adapters. Codex has a built-in adapter and can also use the opt-in generic ACP v1 adapter, which runs every other subprocess agent. Recognizing a provider name does not establish installation, authentication or live compatibility. This is a single-user local application.

## Guided onboarding

The local Codex MVP has passed a real coding task, exact file verification, SSE,
Windows Job cleanup, SQLite persistence and same-database restart. See the
[local release guide and acceptance evidence](docs/release.md) for packaging,
checksums and the boundaries of this verification. Other providers and advanced
multi-agent features remain separate milestones.

To build checked local Windows/Linux release archives without changing PowerShell
execution policy, run `go run ./cmd/package` from the repository root. Packages
exclude user profiles, credentials, databases and workspaces, and include manifests
and SHA-256 checksums. No release is published, staged or committed by that command.

The implemented command flow is:

```mermaid
flowchart TD
    A[Clone Repository] --> B[Build]
    B --> C[Interactive Setup]
    C --> D[Choose and Configure Provider]
    D --> E[Verify Provider Authentication]
    E --> F[Start Orchestrator Server]
    F --> G[Run Doctor]
    G --> H[Launch TUI]
    H --> I[Create Task]
    I --> J[Monitor Agent]
    J --> K[Inspect Status, Events and Workspace Result]
```

After cloning, run these commands in the repository directory:

```powershell
go build -o agent-orchestrator.exe ./cmd/orchestrator
.\agent-orchestrator.exe setup
.\agent-orchestrator.exe start
```

On Linux use `go build -o agent-orchestrator ./cmd/orchestrator`, then
`./agent-orchestrator setup` and `./agent-orchestrator start`.

Setup detects the platform/dependencies, selects an existing workspace, loopback
host/port, database and one or more provider executables. It guides provider-owned
login and runs non-model authentication/session checks. Confirm before saving.
Unavailable providers can be retained as disabled drafts; rerun setup to resume.
No agent is installed and no credentials are requested or stored by the wizard.

`start` starts the existing server, waits for its HTTP diagnostics, runs non-model
doctor probes, then launches the TUI. A matching already-running daemon is reused;
a conflicting daemon or port is rejected. Quit shuts down a server owned by this
command, including normal session cleanup. An independently running daemon remains
running. `start --no-tui` hosts the daemon in the foreground without opening a TUI.

Profiles default to the OS user configuration directory under
`agent-orchestrator/config.json`. Use `--config PATH` before the command or
`ORCHESTRATOR_CONFIG` for another profile. Environment settings override profiles;
the original environment-only `serve` and separate `tui` workflow still works.

```powershell
.\agent-orchestrator.exe --config C:\path\config.json doctor --probe
.\agent-orchestrator.exe --config C:\path\config.json provider list
```

Doctor reports server, database, configuration, workspace, daemon and provider
facts. HTTP health or ACP initialization never implies authenticated model access.
An authenticated/initialized provider can accept an explicitly submitted task;
its model readiness remains unverified until tested. Unauthenticated/unknown
providers are not selectable in the New Task screen without successful explicit
execution evidence. Doctor exits nonzero while full system readiness is unverified.
This does not prevent the dashboard from opening to show actionable diagnostics.

**Optional real model test:** this submits a real task and may incur provider
charges. It is never run by setup, `start`, ordinary doctor or the TUI automatically.
Run it only after deciding to approve that usage:

```powershell
.\agent-orchestrator.exe doctor --test-model codex --confirm-cost --workdir C:\path\workspace
```

Readiness evidence is scoped to this daemon and deployment, not a permanent model
entitlement. The test checks a completed provider task; it is not an exhaustive
model/tool certification. Claude and Codex have completed real tasks through ACP, and
Google Antigravity a few small ones (experimental), with the versions and limits in [real-acp.md](docs/provider-expansion/real-acp.md).
OpenCode/Hermes live compatibility is not claimed.

The TUI includes Dashboard, New Task, Sessions/live events and cancellation,
Providers, Doctor, Settings, Workspace Results and Help. In Providers/Doctor, `p`
runs non-model probes. Workspace Results uses bounded read-only inspection of the
configured root; verify the task's actual workdir before interpreting a file as its
result. Settings/provider edits use the resumable setup wizard and a server restart.
`PgUp`/`PgDown` scroll operational screens. See [productization details and evidence](docs/productization.md).

### Architecture and relationships (implemented)

```mermaid
flowchart LR
    CLI[CLI and TUI] --> HTTP[HTTP API and SSE]
    HTTP --> Coord[Coordinator and Planner]
    Coord --> Manager[Session Manager]
    Manager --> Registry[Provider Registry]
    Registry --> Codex[Codex Adapter]
    Registry --> ACP[Generic ACP Adapter]
    ACP --> Protocol[ACP v1 Client]
    Protocol --> Supervisor[Shared Process Supervisor]
    Codex --> Supervisor
    Supervisor --> OS[Owned Agent Process Tree]
    Manager --> DB[(SQLite)]
    ACP --> Broker[Event Broker]
    Codex --> Broker
    Broker --> HTTP
```

```mermaid
classDiagram
    class Profile
    class Config
    class Runner
    class Application
    class DiagnosticsService
    class AgentProvider
    class ProcessSupervisor
    Profile --> Config : defaults
    Runner --> Application : owns start context
    Application --> DiagnosticsService : injects into HTTP
    Application --> AgentProvider : constructs through registry
    AgentProvider --> ProcessSupervisor : process ownership
    Runner --> DiagnosticsService : HTTP for running daemon
```

### First-run setup and authentication (implemented; provider checks can be unknown)

```mermaid
sequenceDiagram
    actor User
    participant Setup
    participant Profile
    participant SQLite
    User->>Setup: setup
    Setup->>User: Platform, workspace, daemon and provider questions
    Setup->>User: Provider-owned login instructions
    User->>Setup: Continue or retain disabled draft
    Setup->>User: Confirm save
    User->>Setup: yes
    Setup->>Profile: Atomic private profile save
    Setup->>SQLite: Initialize or verify existing schema
    Setup-->>User: Run start; rerun setup to resume
```

```mermaid
sequenceDiagram
    actor User
    participant SetupDoctor as Setup or Doctor
    participant ProviderCLI
    participant ACPAgent
    User->>ProviderCLI: Explicit interactive login outside daemon
    SetupDoctor->>ProviderCLI: Supported non-model status check
    ProviderCLI-->>SetupDoctor: Authenticated, required, error or unknown
    opt ACP provider probe
        SetupDoctor->>ACPAgent: Owned process, initialize v1 and session/new
        ACPAgent-->>SetupDoctor: Session initialized or error
        SetupDoctor->>ACPAgent: Stop and observe independent cleanup
    end
    SetupDoctor-->>User: Model readiness remains unverified
    opt Explicit cost-approved model test
        User->>SetupDoctor: doctor --test-model NAME --confirm-cost
        SetupDoctor-->>User: Canonical task result and readiness evidence
    end
```

### Server startup and doctor (implemented)

```mermaid
sequenceDiagram
    participant Start
    participant App
    participant SQLite
    participant HTTP
    participant TUI
    Start->>HTTP: Check deployment identity at configured endpoint
    alt Matching daemon exists
        HTTP-->>Start: Reuse without taking ownership
    else No daemon; port available
        Start->>App: Existing composition with owned context
        App->>SQLite: Open, migrate, acquire lease and recover
        App->>HTTP: Serve after recovery
        Start->>HTTP: Confirm health and deployment identity
    end
    Start->>HTTP: Doctor non-model probes
    HTTP-->>Start: Independent server and provider facts
    Start->>TUI: Open HTTP client dashboard
```

### Task execution and cancellation (implemented; live agent access required)

```mermaid
sequenceDiagram
    actor User
    participant TUI
    participant HTTP
    participant Coordinator
    participant Manager
    participant Provider
    participant SQLite
    User->>TUI: Description, provider and workspace
    TUI->>HTTP: Read provider readiness; submit task
    HTTP->>Coordinator: Execute task
    Coordinator->>Manager: Create and start canonical session
    Manager->>Provider: Start with canonical ID
    Provider-->>Manager: Distinct native session reference
    Manager->>SQLite: Persist lifecycle facts
    Provider-->>HTTP: Provider-neutral events through broker
    HTTP-->>TUI: Live-only SSE
    Provider-->>Manager: Execution waiter outcome
    Manager->>SQLite: Persist authoritative terminal state
    TUI->>HTTP: Inspect status and bounded workspace output
```

```mermaid
stateDiagram-v2
    [*] --> pending
    pending --> starting
    starting --> running
    starting --> failed : startup failure
    running --> completed : successful execution
    running --> failed : unexpected failure
    starting --> cancelling : persist cancellation intent
    running --> cancelling : persist cancellation intent
    cancelling --> completed : successful completion wins race
    cancelling --> interrupted : required interruption evidence
    cancelling --> failed : unconfirmed stop or execution failure
    completed --> [*]
    failed --> [*]
    interrupted --> [*]
```

OS root exit, protocol completion, cancellation acknowledgment and tree cleanup
are separate facts. The existing manager remains authoritative. Diagram edges
summarize the common execution path; see the recovery guide for recovery statuses
and shutdown distinctions. Planned, unimplemented additions include in-TUI config
editing, interactive tool-permission approval, durable event replay and certified
live integration for every catalogued ACP provider.

## Run it locally

### 1. Install prerequisites

- Go 1.26 or newer (the required version is declared in [`go.mod`](go.mod)).
- Codex CLI installed and signed in on the same machine that will run the server. Check with `codex login status`.

### 2. Start the server

Open PowerShell in the repository folder and run:

```powershell
go run ./cmd/server
```

The server listens on `127.0.0.1:8080` by default and creates its SQLite database at `./data/orchestrator.db`.

### 3. Send your first task

Open a second PowerShell window in the repository folder:

```powershell
go run ./cmd/orchestrator doctor
go run ./cmd/orchestrator task create `
  --description "Read the project files and explain what this repository does" `
  --provider codex `
  --workdir .
```

The command prints a session ID when the task is accepted. Acceptance means the agent started; it does not mean the task has finished. Use the session ID to check progress or follow live events:

```powershell
go run ./cmd/orchestrator session get SESSION_ID
go run ./cmd/orchestrator session logs SESSION_ID
go run ./cmd/orchestrator session list
```

Stop a running task with:

```powershell
go run ./cmd/orchestrator session cancel SESSION_ID
```

Press `Ctrl+C` to stop following a log stream. Press `Ctrl+C` in the server window to stop the server.

### Run a task and test the result

With the server running, `run` gives the agent its own git worktree and branch,
then runs your test command there:

```powershell
go run ./cmd/orchestrator run --description "Fix the login bug" -- go test ./...
```

If the tests fail, the agent gets the shortened test output and tries again, up to
three attempts. Optional flags, placed before `--`:

| Flag | Meaning |
| --- | --- |
| `--attempts N` | Maximum attempts (default 3; 1 turns retries off). |
| `--model NAME` | Model for the task. |
| `--strong-model NAME` | Model for the last attempt. |
| `--context` | Search the committed code for files and code names in the task, and give the agent up to about 2,500 tokens of matches. Works best when the task names a function or type; large files are not added whole. Uses no model. Off by default and still experimental. |
| `--budget TOKENS` | Stop the agent once this many tokens are used, cached input included. Usage is known only after each model call, so the total can go over by a call or two. The unfinished work is kept but not tested. Agents that report tokens only at the end, currently all ACP agents, are checked between attempts instead, with a warning. |

Codex runs in a sandbox that cannot write to your Go build cache, so it gets its own,
shared by all runs, in `agent-orchestrator/agent-cache` under your user cache directory.
It is safe to delete when no agent is running.

An attempt that does not pass is reported before the next one starts, for example
`Attempt 1: NOT PASSED — tests failed: exit status 1`. The final `Result` line is about
the whole run.

Each run adds one line to `agent-orchestrator/runs.jsonl` under your user cache
directory: the task text, whether `--context` was on, its estimated size, the tokens used
and the result. It stays on your computer, so you can compare runs with and without it.
`attempts` is the number of attempts, and `attempt_results` describes each one:

| Field | Meaning |
| --- | --- |
| `attempt` | 1 for the first attempt |
| `task_id` | The run's own ID for the first attempt. Each retry has another ID; `accept` takes only the run's. |
| `session_id` | For `session get`; `null` when no session is known |
| `agent_outcome` | How the agent ended: `completed`, `failed`, `interrupted`, `not_started`, or `unknown` when that could not be confirmed. `completed` does not mean that the tests passed. |
| `verification` | What your test command said: `passed`, `failed` or `not_run` |
| `usage` | Tokens of this attempt, cached input included in `input_tokens`; `null` when no final count was reported |
| `reason` | Why the attempt did not pass, without the test output. Missing when it passed. |

Lines written by older versions have no `attempt_results`, and `accept` still reads them.

**The test command is not sandboxed.** It runs the agent's code with your own
permissions, so use `run` only where you would run that code yourself.

It prints the diff, PASSED or NOT PASSED, and the tokens used, and exits with an
error unless the tests pass. Your checkout is not changed and nothing is committed
or merged. The agent starts from the last commit, so commit your work first. A
warning lists changed files that look like tests, but check the diff yourself; a pass
only means the command succeeded.

### Keep a result

After reading the diff, merge a run into your current branch with the task ID it printed:

```powershell
go run ./cmd/orchestrator accept TASK_ID
```

This commits the agent's work, merges it, and removes the run's worktree and branch. It
never pushes. It stops without merging if the run did not pass (`--force` overrides
this), you have uncommitted changes, the worktree was edited after the run, or the merge
conflicts. The server does not need to be running.

### Optional: open the interactive dashboard

With the server running, start the terminal UI from another window:

```powershell
go run ./cmd/orchestrator tui
```

### Optional: build command-line binaries

```powershell
go build -o agent-orchestrator.exe ./cmd/orchestrator
go build -o orchestrator-server.exe ./cmd/server
```

Run `./agent-orchestrator.exe --help` to see commands. The CLI is an HTTP client: the server must be running before you use task, session, provider, or memory commands. The `serve` command starts the server.

## Configuration

The server reads environment variables; it does not automatically load a `.env` file. Defaults work for a basic local run. To use a separate database or change the listen address, set these in PowerShell before starting the server:

```powershell
$env:ORCHESTRATOR_HTTP_ADDR = '127.0.0.1:8080'
$env:ORCHESTRATOR_SQLITE_PATH = Join-Path $env:TEMP 'agent-orchestrator.db'
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex'
go run ./cmd/server
```

| Variable | Default | Purpose |
| --- | --- | --- |
| `ORCHESTRATOR_HTTP_ADDR` | `127.0.0.1:8080` | Server listen address. |
| `ORCHESTRATOR_API_TOKEN` | Empty | Token of at least 32 characters. When set, every request except `/health` must carry it; the CLI reads the same variable. Required to listen on a non-loopback address. |
| `ORCHESTRATOR_WORKSPACE` | Empty | Tasks may only use directories inside this one, or `run` worktrees. When empty, tasks may use any directory and the server logs a warning. |
| `ORCHESTRATOR_MAX_ACTIVE_TASKS` | `32` | How many agents may run at once. Further tasks get `429`. |
| `ORCHESTRATOR_MAX_MESSAGE_BYTES` | `8388608` | Largest agent message or output line, 64 KiB to 64 MiB. A longer one fails the task. |
| `ORCHESTRATOR_AGENT_ENV` | Empty | Comma-separated names of secret-looking variables that agents may see. |
| `ORCHESTRATOR_SQLITE_PATH` | `./data/orchestrator.db` | SQLite database path. |
| `ORCHESTRATOR_ENABLED_PROVIDERS` | `codex` | Comma-separated providers to enable. Entries other than `codex` can have any name and need an ACP definition. Codex uses its built-in adapter unless an ACP definition named `codex` is configured (see `configs/codex-acp.example.json` and [ACP runtime configuration](docs/provider-expansion/acp-runtime-configuration.md)). |
| `CODEX_EXECUTABLE` | Found on `PATH` | Optional path to the Codex executable. |
| `CODEX_MODEL` | Codex CLI setting | Optional model for the built-in Codex adapter. |
| `ORCHESTRATOR_SHUTDOWN_TIMEOUT` | `15s` | Grace period for server shutdown and session cleanup. |
| `ORCHESTRATOR_SERVER_URL` | `http://127.0.0.1:8080` | Server URL used by the CLI. |
| `ORCHESTRATOR_MEMORY_ENABLED` | `true` | Whether retrieved memories are added to new task context. |
| `ORCHESTRATOR_MEMORY_CONTEXT_MAX_BYTES` | `4000` | Maximum retrieved context size passed to a provider. |

## Security defaults

- The server listens on loopback only and refuses other addresses without an API token.
- Requests whose `Host` is not this server, or that come from another web site, are refused. This stops web pages from using the API through your browser. Other programs running on your computer can still use it unless you set a token.
- The token is sent in plain HTTP. For access from another computer, prefer an SSH tunnel to the loopback address.
- `ORCHESTRATOR_WORKSPACE` limits where a task starts. It is not a sandbox: what an agent can read and change afterwards depends on the agent. Codex applies its own sandbox; ACP agents may have none.
- Agents do not get `ORCHESTRATOR_*` variables or variables whose names look like secrets, except those of their own login. They can still read files that your user can read.

## What you can do

- Start tasks with an explicitly selected provider and working directory.
- List sessions, inspect their state, cancel active work, and stream live events.
- Check which provider adapters are available at runtime.
- Store, search, archive, and delete provider-independent memories.
- Use the HTTP API directly or through the CLI and terminal dashboard.

The CLI and dashboard communicate with the server over HTTP. They do not access SQLite or launch agent processes directly.

## HTTP API

The local API currently provides:

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/health` | Process liveness check. It does not check database or provider readiness. |
| `POST` | `/api/v1/tasks` | Create and start a task. Repeating a request with the same task `id` returns the existing session; a different request with that `id` gets `409`. |
| `GET` | `/api/v1/sessions` | List sessions, optionally only those of one `task_id`. |
| `GET` | `/api/v1/sessions/{session_id}` | Read a session snapshot. |
| `POST` | `/api/v1/sessions/{session_id}/cancel` | `accepted` means the orchestrator durably recorded cancellation intent. `provider_acknowledged` is nullable; `provider_acknowledgment_status` distinguishes `acknowledged`, `requested` (still stopping), `terminated` (the agent ignored the request and was killed), `finished_first`, `not_confirmed`, `timed_out` and `unknown`. Provider rejection is an API error. Use `session.status` to determine whether execution terminated; asynchronous providers may remain `cancelling`. |
| `GET` | `/api/v1/sessions/{session_id}/events` | Subscribe to live session events using SSE. For a session that has already ended, the stream sends `session.ended` with the stored outcome and closes. |
| `GET` | `/api/v1/providers` | List recognized providers and availability. |
| `GET`, `POST` | `/api/v1/memories` | Search and create memories. |
| `GET`, `DELETE` | `/api/v1/memories/{memory_id}` | Read or permanently delete a memory. |
| `POST` | `/api/v1/memories/{memory_id}/archive` | Archive a memory. |

Example request (Linux/macOS shell):

```bash
curl -X POST http://127.0.0.1:8080/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"task":{"id":"task-123","description":"Explain this repository","provider":"codex","working_directory":"/path/to/repository"}}'
```

## Memory

Memories are stored in SQLite and are independent of the agent provider. They can be global, task-scoped, or session-scoped, and working, episodic, or semantic. Search uses deterministic lexical matching; it does not use embeddings or a vector database. Expired working memories are excluded from search. Retrieved memories are supplied as untrusted reference context, separate from task instructions.

See [`docs/memory.md`](docs/memory.md) for memory commands, scopes, and API examples.

## Architecture

```mermaid
flowchart TD
    U["User / Developer"] --> CLI["CLI / Terminal Dashboard"]
    U --> HTTP["HTTP API Client"]

    CLI --> HTTP
    HTTP --> API["HTTP API + SSE"]

    API --> CO["Coordinator"]
    CO --> PL["Planner"]
    CO --> MEM["Memory Manager"]
    CO --> SM["Session Manager"]

    MEM --> DB[("SQLite")]
    SM --> REG["Provider Registry"]
    SM --> DB

    REG --> CODEX["Codex Provider Adapter"]
    CODEX --> PROC["Codex CLI Process"]
    CODEX --> EB["Event Broker"]

    EB --> API
    API --> SSE["Server-Sent Events"]

    DB --> REC["Recovery Service"]
    REC --> SM

    APP["Application Composition Root"] -. wires dependencies .-> API
    APP -. wires dependencies .-> CO
    APP -. wires dependencies .-> SM
    APP -. initializes .-> REG
    APP -. initializes .-> DB
    APP -. initializes .-> EB
```

## Project layout

```text
cmd/server/           Server entry point
cmd/orchestrator/     CLI entry point
internal/domain/      Task, session, event, and memory models
internal/orchestrator/Task coordination and planning
internal/session/     Session lifecycle management
internal/providers/   Provider registry and Codex adapter
internal/api/         HTTP API and event streaming
internal/codecontext/ Code search for run --context
internal/cli/         HTTP client, commands, and terminal UI
internal/storage/     SQLite persistence
migrations/           Embedded database migrations
docs/                 Guides and architecture decisions
```

## Troubleshooting

**`doctor` cannot connect**

Make sure the server is running. The CLI defaults to `http://127.0.0.1:8080`. If you changed `ORCHESTRATOR_HTTP_ADDR`, point the CLI at the matching URL, for example:

```powershell
$env:ORCHESTRATOR_SERVER_URL = 'http://127.0.0.1:8081'
go run ./cmd/orchestrator doctor
```

**Codex provider is unavailable or task startup fails**

Run `codex --version` and `codex login status` in the environment used to start the server. Check that `ORCHESTRATOR_ENABLED_PROVIDERS` includes `codex` and review the server's startup output.

**You missed session events**

Events are live-only and held in memory. They are not replayed after reconnect or a server restart. Reconnect with `session logs` and use `session get` for the current persisted snapshot.

## Current limitations

- Codex is built in. The generic ACP adapter has been verified on Windows only: with codex-acp 2.18.0, claude-agent-acp 0.119.2 and, in a few small tasks, Antigravity CLI 1.6.2 and 1.6.4 ([what was tested](docs/provider-expansion/real-acp.md)); every other agent or version still needs its own verification. Catalogued provider names alone do not imply compatibility or readiness.
- The optional API token is all-or-nothing: there are no users, roles or TLS. Do not expose the API to an untrusted network.
- `/health` checks process liveness only, not readiness.
- Session state is persisted in SQLite, but event history is not.
- Memory search is lexical rather than semantic/vector search.
- Real Codex integration is an opt-in manual verification. See [`docs/codex-integration.md`](docs/codex-integration.md).

## Development

Run the Go tests from the repository root:

```powershell
go test ./...
```

More details:

- [Interactive dashboard](docs/interactive-tui.md)
- [Memory guide](docs/memory.md)
- [Codex integration verification](docs/codex-integration.md)
- [Codex runtime audit and verification limits](docs/codex-runtime-audit.md)
- [Recovery behavior](docs/recovery.md)
- [Architecture specification](SKILL.md)
- [Architecture decisions](docs/decisions/README.md)
