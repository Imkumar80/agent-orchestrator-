# Agent Orchestrator

Agent Orchestrator is a local-first, multi-agent coding orchestration system built in Go. It coordinates coding agents across isolated Git worktrees, manages their execution lifecycle, streams events, persists session state and verifies results.

You give it a task and a test command. It starts an agent in a separate worktree, runs your tests on the result, sends failures back to the agent, and shows you the diff. Nothing reaches your branch until you accept it.

**Status:** a single-user local tool under active development. It has been tested with real agents on small tasks. It is not production-ready.

[Features](#features) · [Architecture](#architecture) · [Multi-agent execution](#multi-agent-execution) · [Quick start](#quick-start) · [How it works](#how-it-works) · [Memory](#memory-and-context) · [Security and limitations](#security-and-limitations) · [Roadmap](#roadmap) · [Development](#development-and-testing) · [Reference](#reference)

## Why it exists

Running several coding agents is not just a matter of launching several models. Each agent is a long-running process that starts child processes, edits files, fails in its own way and may ignore a request to stop.

| Problem | How it is handled |
| --- | --- |
| An agent leaves child processes behind | Every agent runs under a supervisor that owns its process tree and checks that it is gone |
| Agents overwrite each other's files | `run` gives each task its own Git worktree and branch |
| Cancelling is a race | The request is saved before the agent is told to stop. The final status comes from how the execution ended, not from the request |
| The server stops mid-task | Sessions are stored in SQLite. At startup, unfinished ones are reconciled and never silently restarted |
| Output from several agents gets mixed up | Every event carries a session ID, and subscribers receive one session only |
| "Done" does not mean "correct" | Your test command decides whether a run passed, not the agent |

Principles behind the design:

- **Local first.** The server, database and worktrees are on your computer, and the server listens on loopback by default. The agents themselves still call their own model providers.
- **Provider neutral.** Agent-specific code stays in adapters. The core knows sessions, events and outcomes.
- **Facts, not guesses.** Agent completion, process cleanup, test results and login state are recorded separately. Anything that cannot be confirmed is reported as unknown.

The reasoning is recorded in the [architecture decisions](docs/decisions/README.md).

## Features

### Agent execution

- **Built-in Codex adapter**, which runs `codex exec --json`. This is the default provider.
- **Generic ACP v1 adapter** for agents that speak the [Agent Client Protocol](https://agentclientprotocol.com) over stdin and stdout.
- **Provider abstraction.** Adapters declare what they support. For ACP agents, `doctor --probe` also lists the modes, models and thinking levels that the agent offers, without calling a model.

| Agent | Connection | Tested with real models |
| --- | --- | --- |
| Codex | Built in | Yes, on Windows ([evidence](docs/codex-integration.md)) |
| Codex | `codex-acp` 2.18.0 | Small tasks, on Windows |
| Claude | `claude-agent-acp` 0.119.2 | Small tasks, on Windows |
| Google Antigravity | CLI 1.6.2 and 1.6.4, over ACP | A few small tasks, on Windows; experimental |
| OpenCode, Hermes, OpenClaw and others | ACP | **Not tested.** Being listed or configurable does not mean that an agent works |

Setup, versions and results are in [Using a real ACP agent](docs/provider-expansion/real-acp.md).

### Execution isolation

- A separate worktree and `agent/<task-id>` branch for each `run`.
- Up to 32 sessions at once by default. Further tasks get HTTP `429`.
- Process trees contained by a Job Object on Windows and a process group on Unix.
- An optional workspace setting that limits where tasks may start.

### Reliability

- Session state, outcomes and token usage stored in SQLite.
- A database lease and file lock, so only one server uses a database.
- Startup recovery and cleanup of agents left by a crashed server ([details](docs/recovery.md)).
- Cancellation that separates "requested" from "confirmed".
- Live events over Server-Sent Events (SSE).
- Test verification with retries and an optional token budget.

### Developer experience

- A CLI, and a terminal dashboard for tasks, live sessions, providers and diagnostics ([guide](docs/interactive-tui.md)).
- `setup`, a guided wizard that finds installed Codex and Claude. It installs no agents and stores no credentials.
- `doctor`, which checks the server, project, test command and each agent, without calling a model.
- Read-only inspection of workspace files in the dashboard.

### Memory

- Persistent memories in SQLite, shared by all providers, with scopes, types and text search. See [Memory and context](#memory-and-context).

## Architecture

```mermaid
flowchart TD
    User([User]) --> CLI["CLI and terminal dashboard"]
    CLI -->|HTTP| API["HTTP API"]

    subgraph Server["Orchestrator server"]
        API --> Coord["Coordinator"]
        Coord --> Mem["Memory manager"]
        Coord --> SM["Session manager"]
        SM --> Reg["Provider registry"]
        Reg --> Codex["Codex adapter"]
        Reg --> ACP["ACP adapter"]
        Codex --> Sup["Process supervisor"]
        ACP --> Sup
        Codex -->|events| Broker["Event broker"]
        ACP -->|events| Broker
        Broker --> API
        Rec["Recovery service, at startup"] --> Reg
        Rec -->|events| Broker
    end

    SM --> DB[("SQLite")]
    Mem --> DB
    Rec --> DB
    Sup --> Proc["Agent process tree"]
    API -.->|SSE| CLI
    CLI -->|"run, accept"| WT["Git worktrees and test command"]
    Proc -->|edits files| WT
```

**The CLI, not the server, creates worktrees, runs your tests and merges results.** The server only runs agents in the directory it is given, and does not know whether tests passed.

| Component | Package | Responsibility |
| --- | --- | --- |
| CLI and dashboard | `internal/cli` | Clients of the HTTP API. `run` and `accept` also manage Git and tests |
| HTTP API | `internal/api` | Checks requests, starts tasks and serves SSE |
| Coordinator | `internal/orchestrator` | Validates the task, adds matching memories and hands it to the session manager. Its planner makes no model calls and always returns one step: the task as given |
| Session manager | `internal/session` | Owns the session lifecycle, cancellation and final outcome |
| Provider registry | `internal/providers` | Maps a provider name to its adapter |
| Adapters | `internal/providers/codex`, `internal/providers/acp` | Translate between an agent's protocol and the common interface |
| Process supervisor | `internal/process` | Starts, stops and cleans up process trees |
| Event broker | `internal/events` | Delivers live events to the subscribers of one session |
| Recovery service | `internal/recovery` | Reconciles unfinished sessions before the server accepts requests |
| Memory manager | `internal/memory` | Validates, ranks and formats memories |
| Storage | `internal/storage/sqlite` | Stores sessions, memories and the server lease |

`internal/app` creates these components and connects them.

## Multi-agent execution

One server can run many tasks at once, with the same or different agents. There are two ways to use that:

- **`run`**: independent tasks. Start each in its own terminal and choose its agent.
- **`objective`** (experimental): one larger goal. An agent proposes a graph of tasks, you approve it, and the coordinator runs the tasks in dependency order, tests and integrates each one, and asks you before anything is merged. See [Objectives](docs/objectives.md).

```powershell
agent-orchestrator objective start --description "Add rate limiting to the API and document it" --agents codex,claude --budget 2000000 -- go test ./...
agent-orchestrator objective approve OBJECTIVE_ID
agent-orchestrator objective show OBJECTIVE_ID
agent-orchestrator objective accept OBJECTIVE_ID
```

Real Codex and Claude have completed four objectives in two small projects. One verified result still had two bugs that only a review found, so read the diff before `accept`, or add `--reviews 1` to have another agent look for such bugs first (tested only with fake agents so far). Each repository also has its own [memory](docs/objectives.md#project-memory). See the [results](docs/objectives.md#results-with-real-agents). Nothing here shows that several agents do better than one.

For both:

- **Isolation.** `run` creates a worktree from your last commit, in your user cache directory. Agents share the repository's Git history but not their working files. `task create` and the dashboard's New Task screen do **not** create a worktree; the agent works in the directory you name.
- **Tracking.** Each attempt is one session with its own ID, status, token usage and process tree. Operations on one session are serialized without blocking the others.
- **Events.** An adapter stamps each event with its session ID, and the broker delivers it only to that session's subscribers. A subscriber that falls too far behind is disconnected, so it cannot slow the others down.
- **Cancellation and cleanup.** Cancelling affects one session. The agent is asked or made to stop, depending on the adapter, and its process tree is terminated and checked. On Windows the Job Object must report no active processes. On Unix, a child that leaves its process group is outside that check.
- **Verification.** Your test command runs only if the agent completed and changed something. If it fails, the output, shortened and without progress-bar updates, goes back to the agent, up to `--attempts`. Built-in Codex continues its conversation. ACP agents start a new one, with the task, the test output and the code so far.

### Evidence: three real agents at once

On 2026-12-25, Antigravity 1.6.4, Claude (`claude-agent-acp` 0.119.2) and Codex (`codex-acp` 2.18.0) ran at the same time through one server on Windows. Each had one small task in its own disposable repository.

| Measured | Result |
| --- | --- |
| Agents completed, tests passed, changes accepted | 3 of 3 |
| All three sessions created | Within 2.1 s |
| All three sessions running | From 8.0 s to 12.2 s |
| All three visibly producing output | About 0.6 s of that time |
| Events with the correct session ID | 212 of 212 |
| Events that mention another task's files or functions | 0 |
| Health checks passed | 165 of 165; slowest 31 ms |
| Agent processes left afterwards | 0 |
| Tokens reported, much of it cached input | 231,353 |

This is one successful run of small tasks with little overlap. It shows that the mechanism works, not that it scales or is ready for production. In an earlier run only two of three passed: Codex, in `read-only` mode, tried to edit through a shell command, and the permission policy refused it. [Both runs are documented in full](docs/provider-expansion/real-acp.md#three-agents-at-once).

## Quick start

### Prerequisites

- Go 1.26 or newer, to build.
- Git, for `run` and `accept`.
- An installed agent that is already signed in. For the default, install the [Codex CLI](https://developers.openai.com/codex/cli/) and check it with `codex login status`.

### Build and set up

Windows PowerShell:

```powershell
git clone https://github.com/Imkumar80/agent-orchestrator-.git
cd agent-orchestrator-
go build -o agent-orchestrator.exe ./cmd/orchestrator
./agent-orchestrator setup
./agent-orchestrator start
```

Linux:

```bash
git clone https://github.com/Imkumar80/agent-orchestrator-.git
cd agent-orchestrator-
go build -o agent-orchestrator ./cmd/orchestrator
./agent-orchestrator setup
./agent-orchestrator start
```

Run `setup` in the repository that you want changed, or enter its path as the workspace. It looks for installed agents and offers one that is signed in, so pressing Enter accepts working defaults. It saves nothing unless at least one agent is enabled, and keeps your settings when you run it again. It can also save the repository's test command; it divides the text at spaces and does not accept quotes. For an argument with spaces, write `test_command` as a list in the configuration file, or name the command after `--`. `start` runs the server, checks it with `doctor` and opens the dashboard. Quitting the dashboard also stops a server that `start` launched.

To run only the server, use `./agent-orchestrator serve`, then open the dashboard from another terminal with `./agent-orchestrator tui`. This also works without `setup`, using defaults and [environment variables](#configuration).

**Claude** also needs its bridge: `npm install -g @agentclientprotocol/claude-agent-acp`. Choose `claude` in `setup`. By default it may edit files inside the task's folder, but shell commands that need approval are refused. This is consent, not a sandbox.

To use Antigravity or Codex over ACP, follow [Using a real ACP agent](docs/provider-expansion/real-acp.md).

### Check the setup

```powershell
./agent-orchestrator doctor
./agent-orchestrator provider list
```

`doctor` calls no model. It ends with `READY`, or with `NOT READY`, an error exit code and what to fix. Add `-- go test ./...` to check a test command without running it. `READY` means that the prerequisites are met, not that the provider or model is available. To test that too, `doctor --test-model codex --confirm-cost` runs one real task and **uses tokens**.

### Run a task and test the result

With the server running, open a terminal in the Git repository that you want changed. Use the full path of the binary there, or put it on `PATH`. **This uses your agent's tokens.**

```powershell
agent-orchestrator run --description "Fix the login bug" -- go test ./...
```

Everything after `--` is your test command. Leave it out to use the one that `setup` saved for this repository. A command that cannot start, such as `gotest ./...`, is refused before any agent starts. `run` prints the diff, `PASSED` or `NOT PASSED`, and the tokens used. Your own checkout is not changed. Commit your work first, because the agent starts from the last commit.

Read the diff, then merge it with the task ID that `run` printed:

```powershell
agent-orchestrator accept TASK_ID
```

`accept` commits the agent's work, merges it into your current branch, and removes the worktree and its branch. It never pushes. It refuses runs that did not pass unless you add `--force`, and stops if you have uncommitted changes to tracked files, if you have an unfinished merge of your own, if the worktree has unstaged edits, if another `accept` is running in the repository, or if the merge conflicts.

**The test command is not sandboxed.** It runs the agent's code with your permissions. A pass means only that the command succeeded, so read the diff, especially changes to tests.

See [`run` options](#run-options) and the [run log](#run-log).

### Work with sessions

```powershell
agent-orchestrator task create --description "Explain this repository" --provider codex --workdir .
agent-orchestrator session list
agent-orchestrator session get SESSION_ID
agent-orchestrator session logs SESSION_ID
agent-orchestrator session cancel SESSION_ID
```

`task create` starts an agent directly in `--workdir`, without a worktree or tests. `session logs` shows live events only; use `session get` for the saved state.

## How it works

1. **Submit.** The CLI, dashboard or an HTTP client sends the task. `run` first creates the worktree.
2. **Validate.** The API checks the request, and that the directory is allowed when a workspace is set. Repeating a request with the same task ID returns the existing session.
3. **Prepare.** The coordinator adds matching memories as untrusted reference text.
4. **Create the session.** The session manager stores it as `pending`, then `starting`.
5. **Start the agent.** The registry returns the adapter, which starts the process. Once the agent confirms that it started, the session is `running` and the API answers `202`.
6. **Stream.** The adapter publishes events, and the broker passes them to SSE clients.
7. **Record the outcome.** When the execution ends, the session manager stores the final status and any reported token usage. SQLite holds the authoritative state; events are only a live view.
8. **Verify.** For `run`, the CLI then runs your tests and retries or finishes.

If the server stops during a task, the next start marks the session `interrupted`. The recovery code can resume a session if its adapter supports that, but neither current adapter does.

```mermaid
stateDiagram-v2
    [*] --> pending
    pending --> starting
    starting --> running
    starting --> failed
    starting --> cancelling
    running --> completed
    running --> failed
    running --> cancelling
    cancelling --> interrupted : stop confirmed
    cancelling --> completed : finished first
    cancelling --> failed
    completed --> [*]
    failed --> [*]
    interrupted --> [*]
```

The diagram shows the common paths. Recovery can also move any unfinished session to `interrupted`.

Terms that are easy to confuse:

| Term | Meaning |
| --- | --- |
| Task and session | A task is what you asked for. A session is one execution of it. Each retry in `run` is a new task ID with a new session |
| Session ID and native reference | The session ID (`ses_…`) belongs to the orchestrator and never changes. The native reference is the agent's own conversation ID, stored next to it |
| Completed and passed | `completed` means that the agent finished. Whether the tests passed is recorded only in the [run log](#run-log) |
| Cancellation requested and confirmed | `cancelling` means that the request is saved. `interrupted` means that the execution was confirmed stopped or, after a restart, could not be confirmed as still running |

## Project structure

```text
cmd/
  orchestrator/       CLI, dashboard and server in one binary
  server/             Server only, configured by environment variables
  package/            Builds local release archives with checksums
configs/              Example ACP agent definitions
docs/                 Guides, test evidence and architecture decisions
internal/
  acp/                ACP v1 client: JSON-RPC, transport and sessions
  api/                HTTP handlers, SSE and access checks
  app/                Creates and connects the server's components
  cli/                Commands, including run and accept
    client/           HTTP client
    tui/              Terminal dashboard
  codecontext/        Code search for run --context
  config/             Environment settings and the setup profile
  domain/             Task, session, event and memory types
  events/             In-memory event broker
  memory/             Memory validation, ranking and formatting
  objective/          Task graph, scheduling, integration and recovery for objectives
  orchestrator/       Coordinator and single-step planner
  ports/              Interfaces between the core and its adapters
  process/            Process supervision for Windows and Unix
  providers/          Registry and environment filtering
    acp/              Generic ACP adapter and permission policy
    codex/            Built-in Codex adapter
    readiness/        Provider checks behind doctor
  recovery/           Startup reconciliation
  session/            Session lifecycle
  storage/sqlite/     Repositories, lease and file lock
  workspace/          Directory limits and read-only inspection
migrations/           Embedded SQLite migrations
```

[`SKILL.md`](SKILL.md) is the architecture specification. It also describes goals that are not implemented.

## Memory and context

Three separate things can add text to a task:

| | What it does | Default |
| --- | --- | --- |
| **Persistent memory** | Stores records in SQLite until you archive or delete them. Scope: `global`, `task` or `session`. Type: `working` (must expire), `episodic` or `semantic` | You create the records |
| **Memory retrieval** | Finds global and same-task memories that share words with the task, and sends up to 4,000 bytes marked as untrusted reference data | On |
| **Code search**, `run --context` | Searches committed code for names and files mentioned in the task, and sends up to about 2,500 tokens of matches with the first attempt | Off; experimental |

```powershell
agent-orchestrator memory create --content "The service uses SQLite" --tags storage
agent-orchestrator memory search --query "SQLite storage"
```

Current limits:

- Both searches match words. There are no embeddings, synonyms or vector database.
- Nothing is learned automatically. Agents do not write memories.
- There are no user or project scopes.
- `--context` has no filter for secrets. If a committed file contains one and matches the task, it can be sent to the agent. No general token saving has been shown.

The [memory guide](docs/memory.md) covers scoring and the API.

## Security and limitations

### Security

- **Single user, local.** The server listens on loopback and refuses other addresses unless an API token is set. The token is all-or-nothing: there are no users, roles or TLS. For remote access, use an SSH tunnel.
- **Other local programs** can use the API unless you set a token. Requests from other web sites are refused.
- **The workspace is not a sandbox.** It limits where a task starts, not what the agent can then read or change. A worktree separates files but does not confine the agent. Codex is started with its own sandbox setting; other agents may have none.
- **Permissions are policies, not prompts.** ACP requests are answered by `deny` (the default) or `allow_edits`, which approves file edits inside the task's directory and refuses commands. A policy sees only what an agent chooses to ask, so always set the agent's `mode`.
- **Secrets.** Agents do not receive `ORCHESTRATOR_*` variables, or variables whose names look like secrets, except those of their own login. They can still read any file that your user can read.
- **Agent logins** stay with the agent. Antigravity may renew its saved Google login whenever it starts, and no policy here can prevent that.

### Limitations

- **Real-agent evidence is small.** All ACP tests with real models were small tasks on Windows. Linux is covered by automated tests with fake agents.
- **ACP agents differ** in modes, permission requests, cancellation and token reports. Each agent and version needs its own test.
- **Events are live only.** They are not stored or replayed after a disconnect or restart.
- **Recovery does not resume a session.** An interrupted agent must be started again. An objective keeps its finished tasks and asks you before it repeats one whose end is unknown.
- **Token reports vary.** Built-in Codex reports usage during a run. ACP agents report the total at the end of a turn. Until then it is estimated from the updates that Claude and Codex send over ACP, so `--budget` can stop both during a run. Estimates are marked, can be too high or too low, and are not a bill. For an agent without such updates, `--budget` is checked only between attempts. A cancelled turn may report no total.
- **`/health`** shows only that the server is alive, not that a provider is ready.
- **Experimental:** `objective`, Antigravity and `run --context`.

## Roadmap

**Working today:** built-in Codex and the generic ACP adapter, isolated worktrees with tests, retries and `accept`, SQLite persistence and startup recovery, SSE, the CLI and dashboard, persistent memory, and automated tests on Windows and Linux.

**Planned, not implemented:**

- Better context retrieval and context optimization
- More robust memory and project-level knowledge
- Objectives in larger projects, and a comparison with a single agent
- Live codebase visualization
- More tested provider integrations
- Broader concurrency and failure testing, including crashes and cancellation with several real agents

## Development and testing

Requires Go 1.26 or newer, as declared in [`go.mod`](go.mod). GitHub Actions (`.github/workflows/test.yml`) runs these commands on every push and pull request:

```bash
go vet ./...
go test -count=1 ./...         # Windows
go test -race -count=1 ./...   # Linux; the race detector needs cgo
```

No other linter is configured.

- **Automated tests** start fake agent processes to exercise the real server, adapters, process cleanup and database. They need no login and call no model.
- **Real-agent tests are manual and use tokens.** `TestRealACPAgent` is skipped unless `ORCH_REAL_ACP` is set ([instructions](docs/provider-expansion/real-acp.md#repeat-the-real-test)). Built-in Codex has its own [procedure](docs/codex-integration.md).
- **Release archives** are built locally with `go run ./cmd/package`, which publishes nothing ([guide](docs/release.md)).

To contribute:

1. Read [`AGENTS.md`](AGENTS.md) and the [architecture decisions](docs/decisions/README.md).
2. Keep each change small, and add tests that fail without it.
3. Run the commands above, then open a pull request.
4. For a significant design choice, add a decision record. Do not describe an agent as supported without evidence from a real run.

## Reference

### `run` options

Put options before `--`.

| Option | Meaning |
| --- | --- |
| `--description TEXT` | The task. Required |
| `--provider NAME` | Agent to use (default `codex`) |
| `--repo DIR` | Git repository (default: the current directory) |
| `--attempts N` | Maximum attempts (default 3; 1 turns retries off) |
| `--model NAME` | Model for the task |
| `--strong-model NAME` | Model for the last attempt, when there is more than one |
| `--budget TOKENS` | Stop once this many tokens are used, including cached input. Usage is known only after a model call, so the total can go over. Unfinished work is kept but not tested |
| `--test-timeout DURATION` | Stop the test command, and the programs it started, after this long (default `30m`; `0` means no limit). The run then ends as not passed, without a retry |
| `--context` | Add matching code to the first attempt. Works best when the task names a function or type |

Built-in Codex gets its own Go build cache, in `agent-orchestrator/agent-cache` under your user cache directory, because its sandbox cannot write to yours. You can delete it when no agent is running.

### Run log

Each run adds one line to `agent-orchestrator/runs.jsonl` in your user cache directory, with the task text, tokens and result. It stays on your computer. `attempts` is the number of attempts, and `attempt_results` describes each one:

| Field | Meaning |
| --- | --- |
| `attempt` | 1 for the first attempt |
| `task_id` | The run's own ID for the first attempt. Each retry has another; `accept` takes only the run's |
| `session_id` | For `session get`; `null` when no session is known |
| `agent_outcome` | `completed`, `failed`, `interrupted`, `not_started`, or `unknown` when it could not be confirmed |
| `verification` | Result of your test command: `passed`, `failed` or `not_run` |
| `usage` | Tokens of this attempt, with cached input included in `input_tokens`; `null` when not reported |
| `reason` | Why the attempt did not pass, without the test output. Missing when it passed |

Older lines have no `attempt_results`, and `accept` still reads them.

### Configuration

Environment variables override the `setup` profile. The server does not load `.env` files.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ORCHESTRATOR_HTTP_ADDR` | `127.0.0.1:8080` | Listen address |
| `ORCHESTRATOR_SERVER_URL` | The `setup` profile's address, or `http://127.0.0.1:8080` | Server that the CLI uses; `--server URL` overrides it |
| `ORCHESTRATOR_API_TOKEN` | Empty | At least 32 characters. When set, every request except `/health` needs it. Required for a non-loopback address |
| `ORCHESTRATOR_WORKSPACE` | Empty | Tasks may start only inside this directory or in `run` worktrees. Empty allows any directory |
| `ORCHESTRATOR_SQLITE_PATH` | `./data/orchestrator.db` | Database path. Keep it on a local disk |
| `ORCHESTRATOR_ENABLED_PROVIDERS` | `codex` | Comma-separated agent names. Names other than `codex` need an ACP definition |
| `ORCHESTRATOR_ACP_CONFIG` | Not set | [ACP agent definitions](docs/provider-expansion/acp-runtime-configuration.md) as JSON. A definition named `codex` replaces the built-in adapter |
| `ORCHESTRATOR_AGENT_ENV` | Empty | Secret-looking variables that agents may see, by name |
| `ORCHESTRATOR_MAX_ACTIVE_TASKS` | `32` | Sessions that may run at once |
| `ORCHESTRATOR_MAX_MESSAGE_BYTES` | `8388608` | Largest agent message, from 64 KiB to 64 MiB. A longer one fails the task |
| `ORCHESTRATOR_SHUTDOWN_TIMEOUT` | `15s` | Time allowed for shutdown and session cleanup |
| `ORCHESTRATOR_MEMORY_ENABLED` | `true` | Add matching memories to tasks |
| `ORCHESTRATOR_MEMORY_CONTEXT_MAX_BYTES` | `4000` | Most memory text added to a task |
| `ORCHESTRATOR_CONFIG` | User configuration directory | Setup profile path; `--config PATH` overrides it |
| `CODEX_EXECUTABLE` | Found on `PATH` | Codex executable |
| `CODEX_MODEL` | Codex's own setting | Model for the built-in adapter |

### HTTP API

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/health` | Liveness only |
| `POST` | `/api/v1/tasks` | Start a task. The same `id` and content returns the existing session; different content gets `409` |
| `GET` | `/api/v1/sessions` | List sessions; filter with `task_id` |
| `GET` | `/api/v1/sessions/{session_id}` | Read a session |
| `POST` | `/api/v1/sessions/{session_id}/cancel` | Request cancellation. `accepted` means the request was saved; `session.status` shows whether the agent stopped |
| `GET` | `/api/v1/sessions/{session_id}/events` | Live events over SSE. For an ended session, sends `session.ended` and closes |
| `GET` | `/api/v1/providers` | List providers, capabilities and readiness |
| `POST` | `/api/v1/memories` | Create a memory |
| `POST` | `/api/v1/memories/search` | Search memories |
| `GET`, `PATCH`, `DELETE` | `/api/v1/memories/{memory_id}` | Read, update or permanently delete a memory |
| `POST` | `/api/v1/memories/{memory_id}/archive` | Archive a memory |
| `GET` | `/api/v1/diagnostics` | Cached server and provider checks |
| `POST` | `/api/v1/diagnostics/probe` | Run the checks again without calling a model |
| `POST` | `/api/v1/diagnostics/model-test` | Real model test; uses tokens and needs `confirm_cost` |
| `POST` | `/api/v1/diagnostics/model-test/{session_id}/confirm` | Record the result of that test |
| `GET` | `/api/v1/workspace` | Read-only view of a `path` in the workspace |

```bash
curl -X POST http://127.0.0.1:8080/api/v1/tasks \
  -H 'Content-Type: application/json' \
  -d '{"task":{"id":"task-123","description":"Explain this repository","provider":"codex","working_directory":"/path/to/repository"}}'
```

### Troubleshooting

| Problem | What to do |
| --- | --- |
| `doctor` cannot connect | Correct what it reports about your agents, then start the server. If you changed its address, set `ORCHESTRATOR_SERVER_URL` to match |
| `no agent is enabled` | Install an agent and sign in, then run `setup` again |
| `verification command error` | Correct the command after `--`. Nothing was started. A script must be committed, because tests run in a new worktree |
| `Authentication failed (401 Unauthorized)` | Sign in with the agent's own program (`codex login`, or `claude-agent-acp --cli auth login`), then run `doctor` |
| `Access refused (403 Forbidden)` | Check that your account may use this agent and model |
| `Rate or usage limit reached (429)` | Wait for the limit to reset, or use another agent or model |
| `The agent's provider is unavailable` | Check your network and the provider's status page |
| `The agent's program stopped unexpectedly` | Start the agent's own program once, then run `doctor` |
| The port is already in use | Run `setup` again and choose another port |
| Codex is unavailable, or a task does not start | Run `codex --version` and `codex login status` in the server's environment, and check `ORCHESTRATOR_ENABLED_PROVIDERS` |
| Codex says that the model is not supported | Pass a model that your account can use, with `--model` or `CODEX_MODEL` |
| An ACP agent fails or changes nothing | See [ACP troubleshooting](docs/provider-expansion/real-acp.md#troubleshooting) |
| Events are missing | They are not replayed. Use `session get` for the saved state |

### More documentation

- [Objectives: several agents on one goal](docs/objectives.md)
- [Setup, readiness and dashboard behaviour](docs/productization.md)
- [Codex process audit](docs/codex-runtime-audit.md)
- [ACP protocol client](docs/provider-expansion/acp-v1-foundation.md), [ACP adapter](docs/provider-expansion/acp-provider-adapter.md) and [process supervisor](docs/provider-expansion/process-supervisor.md)
- Earlier integration notes for [Claude](docs/provider-expansion/claude-integration.md) and [OpenCode](docs/provider-expansion/opencode-integration.md)
