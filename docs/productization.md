# Consolidated onboarding milestone

## Scope and acceptance

The exact target flow is implemented as build → `setup` → provider configuration
and authentication checks → `start` → non-model doctor → TUI → task creation →
monitoring → status/events/workspace inspection. Clone precedes these commands.
The README contains the corresponding workflow, architecture, component, setup,
authentication, startup/doctor, task and lifecycle diagrams.

The **local single-user Codex MVP is accepted**, following the explicitly approved
real coding task on 2026-11-23. Exact file output, real tool/SSE events, authoritative
Windows Job cleanup, SQLite completion, subscriber disconnect and same-database
restart were verified. See the [release guide and exact evidence](release.md).
The initial onboarding checks below were conditionally accepted before that live
task; they remain historical evidence. This acceptance does not include every
provider/account or the advanced multi-agent roadmap. Claude model access remains
blocked by its account/authentication prerequisite; OpenCode/Hermes runtime
acceptance is not claimed. Further paid tasks require new explicit approval.

## Commands

```powershell
go build -o agent-orchestrator.exe ./cmd/orchestrator
.\agent-orchestrator.exe setup
.\agent-orchestrator.exe start
```

`start` runs in the foreground. Quitting the TUI stops a daemon started by this
invocation through the normal HTTP/session/broker/database shutdown sequence.
A matching existing daemon remains independently owned. `start --no-tui` serves
without a TUI; Ctrl+C requests normal graceful shutdown. The existing `serve`
and separately launched `tui` commands remain available.

`--config PATH` comes before `--server URL` and the command. Otherwise the profile
path comes from `ORCHESTRATOR_CONFIG` or the OS user configuration directory's
`agent-orchestrator/config.json`. There is no implicit `.env` loading. Explicit
environment configuration wins over the profile. When enabled providers are
overridden, disabled profile ACP defaults do not leak into the active definition
list. The legacy single-object `ORCHESTRATOR_ACP_CONFIG` remains accepted; an
array supports multiple distinct ACP providers.

## Setup and configuration

Setup detects OS/architecture and dependency paths, asks for an existing workspace,
numeric loopback host/port, absolute SQLite path, and installed/provider executable
settings. Missing or inaccessible executables can remain disabled drafts. Rerun
setup to add or replace entries; other provider entries are retained. A setup with
no enabled providers can be saved for later, but cannot start the daemon yet.
Each entry has an explicit enable/disable confirmation before the final save.

Non-Codex providers use the generic ACP adapter with individual argument entries.
Windows `.cmd`/`.bat` ACP wrappers are unsupported: use the actual executable, or
Node plus the absolute official JS entry point. Claude's ACP v1 environment is
set explicitly. A separately selected bundled native Claude CLI can supply the
authentication check. No model is hardcoded; model settings remain agent-owned.
An optional explicit advertised ACP agent authentication method can be selected;
the client does not run terminal authentication commands or invented methods.

The wizard guides login in another terminal and performs only non-model status,
ACP initialize and session/new checks. It never installs an agent, requests a key,
prints CLI authentication output or changes a global provider configuration.
Default ACP permission denial and empty filesystem/terminal capabilities remain
unchanged. ACP session probes may create native conversation metadata; they do
not send prompts.

Saving requires `yes` confirmation, writes a replacement profile atomically with
mode 0600 on platforms enforcing POSIX modes, then initializes/verifies SQLite
using the existing repository/migrations. Windows file ACLs remain inherited;
the profile is not a credential store. Existing files remain intact on cancelled
or failed validation/save. A database failure after saving is reported as a
saved-but-incomplete setup that can be repaired/resumed. No migration was added.

## Readiness evidence

| Observation | Meaning |
| --- | --- |
| Not installed | Executable lookup failed; configure/install separately |
| Installed | Executable found; no authentication or model claim |
| Configured/disabled | Deployment definition exists or is a disabled draft |
| Authentication required | Supported status check reported no usable login |
| Authenticated | Supported CLI check or explicitly selected advertised ACP auth succeeded |
| Unknown/error | Unsupported, malformed, denied, failed or uncertain observation |
| Session initialized | ACP v1 initialize and session/new succeeded, with owned cleanup |
| Model unverified | No successful explicitly approved model test recorded |
| Model verified | An explicitly approved readiness task completed through the normal coordinator/manager/provider path in this daemon |
| Ready | Program, configuration, login and session start are established. A model test is not needed and is shown separately. System readiness also requires every enabled provider plus workspace/database checks; `doctor` adds Git and the test command |

Codex probes use the same npm-shim/native executable resolution as execution,
then `login status` with both bounded stdout and stderr capture. Exit zero alone
is insufficient: the supported positive status text is required. Claude probes
parse the exact typed `loggedIn` boolean from the selected CLI's `auth status
--json`; neither account identity nor raw credential/diagnostic output is emitted.
Other agents remain authentication-unknown unless explicit ACP authentication or
successful approved execution supplies relevant evidence. ACP initialization
alone never implies authentication or model availability.

Ordinary `doctor` checks HTTP health and runs non-model provider checks. Use
`doctor --probe=false` for cached facts. It exits nonzero if full system readiness
is not established. If the server cannot be reached, it checks the configured
agents and project itself, because a missing agent program keeps the server from
starting. Startup still opens the TUI to make failures actionable.

An authenticated/initialized provider can accept a normal task explicitly submitted
by the user even while model readiness is displayed as unverified. Unknown or
failed authentication blocks TUI selection unless successful explicit execution
evidence established operational access. A later failed authentication check can
invalidate submission/readiness. The dashboard counts ready providers, not
merely registered ones.

```powershell
# Optional: submits a real task and may incur account usage charges.
.\agent-orchestrator.exe doctor --test-model codex --confirm-cost --workdir C:\work\isolated
```

The command asks the model to return a short marker without using tools/files.
It checks the canonical task's persisted completed state; it does not certify
every model, validate exact model-response bytes or infer tool authorization.
No ordinary setup/start/doctor/TUI action invokes this test. Readiness evidence
is bounded to 32 recent explicit probes, expires for confirmation after 20 minutes,
is deployment/daemon-local and is lost on restart. Configuration changes require
restart. A failed/timeout readiness task remains inspectable/cancellable through
normal session commands; client timeout is not execution cancellation.

## HTTP and TUI boundaries

- `GET /api/v1/diagnostics`: cached provider facts plus live database/workspace checks.
- `POST /api/v1/diagnostics/probe`: owned, bounded, non-model authentication/ACP probes.
- `POST /api/v1/diagnostics/model-test`: explicit `confirm_cost=true` and provider/workspace required; returns normal task acceptance.
- `POST /api/v1/diagnostics/model-test/{session_id}/confirm`: validates only this daemon's explicit probe and persisted terminal state before recording readiness.
- `GET /api/v1/workspace?path=RELATIVE`: bounded read-only configured-root inspection.
- Provider-list additions expose readiness and capabilities; the existing
  `available` boolean retains its registration meaning.

The TUI accesses these endpoints through the existing HTTP client. It does not
open SQLite, start agents, authenticate users directly or mutate lifecycle facts.
Providers/Doctor show remediation, Settings describes setup-managed deployment,
Help explains operation, and Workspace Results previews configured-root entries.
Existing session status, live SSE, errors and cancellation remain API-backed.
Known non-interruptible provider capabilities disable the cancellation action;
older/unknown capability responses still delegate final enforcement to the manager.

Workspace inspection uses Go `os.Root`, rejects absolute/escaping paths, omits
symlink entries from listings, rejects special/binary files, and limits previews
to 100 entries or 64 KiB. TUI rendering removes terminal control characters and
supports paging. No workspace content is changed by inspection. This is not a
provider filesystem sandbox, and the configured root is not automatically the
workdir/result of every task. Verify that relationship explicitly.

Final audit reproduced an indefinite Linux FIFO open before the special-file
check. Inspection now rejects non-regular/non-directory metadata before opening,
uses nonblocking Unix opens to guard a concurrent replacement, and checks the
opened descriptor's type again. A native Linux regression preserves this case.

Event buffering/replay policy is unchanged: events are live-only and a late
subscriber can miss output. Persisted session state remains inspectable after
restart. No durable logs, result manifest or execution replay is invented here.

## Tests and independent review

New tests exercise profile confirmation/resumption/replacement, environment
precedence, multiple ACP providers, invalid profile rejection, authentication
states, strict boolean decoding, non-model ACP sessions, read-only rooted output,
traversal/symlink/binary/truncation boundaries, cost consent, explicit evidence
ownership, matching-daemon reuse, wrong-daemon refusal, provider selection,
stale UI responses, the dashboard readiness count and the integrated profile →
owned daemon → HTTP → coordinator/manager → controlled ACP → SQLite/output path.

Existing Codex, ACP, supervisor, session, SSE, SQLite, recovery and graceful
shutdown suites remain part of full regression verification. Tests that previously
returned the server URL for every environment key now provide keyed lookups;
task-form fixtures explicitly supply operational readiness. Their original
behavior assertions were retained, with new negative readiness tests added.

The built Windows CLI was exercised with an isolated profile/database/workspace.
The sandbox initially denied access to the installed npm Codex path. The same
non-model setup outside the sandbox found Codex and verified authentication;
model state correctly remained unverified. A real interactive dashboard connected
through HTTP, showed no sessions, and exited with `q`; owned shutdown returned
zero. That smoke test exposed the old registration-based readiness counter, which
was corrected and regression-tested. No model prompt was submitted.

Verification records (fresh commands, not cached successes):

| Environment | Command/check | Evidence |
| --- | --- | --- |
| Windows amd64, Go 1.27.4 | `go test -count=1 -timeout 180s ./...` | Passed, full regression suite including controlled subprocesses |
| Same Windows | Repeated onboarding/ACP/supervisor tests; `go vet ./...` | Passed; commands/logs recorded outside Git |
| Same Windows | Built `setup` and `start`/TUI smoke | Passed: real installed Codex non-model authentication; owned HTTP daemon/SQLite/TUI, corrected ready=0 counter, provider/new-task screens and clean quit |
| Windows amd64/386/arm64 | CLI and server `go build -buildvcs=false` | Passed; 386/arm64 are compile-only, not runtime evidence |
| Shared worktree, checked from Windows | Changed-Go `gofmt -l`; `git diff --check` | Passed; existing Git line-ending warnings preserved |
| Ubuntu 24.04.5 WSL2, kernel 6.6.87.2, amd64, Go 1.26.0 | `go test -race -count=1 -timeout 240s ./...` | Passed, native Linux full race suite |
| Same Linux | Repeated readiness/onboarding/workspace race tests; `go vet ./...` | Passed, including ten FIFO-regression race runs after reproducing the original failure |
| Windows race | CGO_ENABLED=0 | Not supported in this environment; not claimed |
| Initial model coding task checkpoint | No approval at that checkpoint | Superseded by the one approved, passing real Codex task on 2026-11-23; see release guide |

Full-suite success does not imply every opt-in integration test executed:
platform-tagged tests and host-restricted legacy CIM/symlink checks may be
unavailable. Real-provider model tests were not substituted with controlled
agents. The FIFO regression executed on native Linux, including ten race runs.

The repeated Windows command was `go test -count=10 -timeout 240s
./internal/providers/readiness ./internal/cli/... ./internal/config
./internal/workspace ./internal/app ./internal/providers/acp ./internal/process`.
After the final diagnostics/wizard corrections, CLI/readiness/workspace were
repeated ten times again and the full suite/vet/builds were freshly rerun.
The final Linux run used the full race command above, then
`go test -race -count=10 -timeout 120s ./internal/cli
./internal/providers/readiness ./internal/workspace` and `go vet ./...`.

Go 1.26.0 was provisioned only in WSL temporary storage after official archive
SHA-256 verification; no global installation was changed. WSL reported a denied
read of the user's .wslconfig but still launched native Linux and executed tests.
Logs, temporary profiles/databases, standalone build and the before/after
worktree inventory live outside Git, in the directory referenced by
`%TEMP%/orchestrator-productization-current.txt`.

The review preserved root-outcome versus cleanup separation, Windows Job/Unix
group ownership, ACP permission denial and the manager's authoritative lifecycle.
The ACP foundation, supervisor implementations and migrations were not edited.
No credentials, model name assumptions, automatic software installation, second
orchestrator, background OS service or TUI-owned provider process was introduced.

Remaining limitations: authentication probes are version-specific; provider model
and tool permissions remain account/agent-owned; filesystems and arbitrary supplied
input readers must cooperate with OS cancellation; local HTTP remains a trusted
single-user loopback service; settings edits occur in setup, not inside the TUI;
live acceptance of additional providers requires separate approved real tasks. Do not
describe these controlled tests as Claude/OpenCode/Hermes integration acceptance.

## Milestone file inventory

Existing files changed (pre-existing edits were retained):

- `docs/decisions/README.md`
- `docs/interactive-tui.md`
- `internal/api/handlers.go`
- `internal/api/server.go`
- `internal/app/app.go`
- `internal/app/providers.go`
- `internal/cli/client/client.go`
- `internal/cli/root.go`
- `internal/cli/root_test.go`
- `internal/cli/tui/app.go`
- `internal/cli/tui/messages.go`
- `internal/cli/tui/navigation.go`
- `internal/cli/tui/session_explorer.go`
- `internal/cli/tui/task_form.go`
- `internal/cli/tui/task_form_test.go`
- `internal/config/acp.go`
- `internal/config/config.go`
- `README.md`

New files:

- `docs/decisions/0012-add-confirmed-local-onboarding-and-evidence-based-readiness.md`
- `docs/productization.md`
- `internal/api/operations.go`
- `internal/api/operations_test.go`
- `internal/app/onboarding_test.go`
- `internal/cli/client/operations.go`
- `internal/cli/onboarding.go`
- `internal/cli/onboarding_test.go`
- `internal/cli/tui/capabilities.go`
- `internal/cli/tui/operations.go`
- `internal/cli/tui/operations_test.go`
- `internal/config/profile.go`
- `internal/config/profile_test.go`
- `internal/providers/codex/diagnostics.go`
- `internal/providers/readiness/readiness.go`
- `internal/providers/readiness/readiness_test.go`
- `internal/storage/sqlite/health.go`
- `internal/workspace/inspect.go`
- `internal/workspace/inspect_linux_test.go`
- `internal/workspace/inspect_test.go`
- `internal/workspace/open_other.go`
- `internal/workspace/open_unix.go`

HEAD before and after: `522bef800d4cfbc3671ec61659e105ab67d0a62b`. No files were removed; no migrations or ACP/process-runtime source changed. Nothing was staged or committed. The external final-integrity manifest records hashes and preservation checks.
