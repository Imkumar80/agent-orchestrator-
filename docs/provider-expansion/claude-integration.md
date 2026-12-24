# Claude Agent ACP integration

> **Superseded on 2026-12-24.** This records an earlier attempt that was blocked on
> authentication. Claude has since completed real tasks; see
> [real-acp.md](real-acp.md#claude) for setup and results.

## Acceptance status

Phase 13E is **blocked on interactive authentication for model-backed acceptance**.
The official pinned adapter is installed, its real ACP v1 initialization/native
session creation have executed, and owned-process cleanup was confirmed. The
Claude CLI reports loggedIn=false and authMethod=none, including the fresh check
after the user reported completing authentication. No API-key/OAuth-token or
cloud-provider authentication setting was present in the test environment.
Only presence/readiness was checked; no credentials or account identifiers were
printed or read directly.

The requested real coding task was submitted through the production CLI/HTTP path
and failed before producing model output or creating the file. File creation,
model streaming, permissions interaction, active-task cancellation, completion race
and successful model-session restart have not passed. A native
conversation created without authentication is not evidence of model access.
OpenCode and Hermes integration remain unverified and out of scope here.

## Architecture and changes

The production path remains CLI → HTTP → coordinator/planner → session manager →
registry → generic ACP adapter → ACP v1 client → shared supervisor → official
Claude ACP → Claude Agent SDK. There is no internal/providers/claude package or
second protocol/process/lifecycle implementation. Codex defaults are unchanged.

The domain catalog now recognizes claude. Existing versions 1–4 constrain the
SQLite provider list, so new migration 0005 extends that CHECK while preserving
all session columns, lifecycle statuses and related memory data. Existing SQL
migrations are untouched. The shared migration runner is unchanged.

A version-four database with linked memory reproduced SQLite's retained deferred
violation counter during DROP/rename table replacement. Migration 0005 explicitly
checks the final physical foreign keys using a CHECK-guarded count before resetting
that counter. Tests verify data preservation, repeatability, foreign-key validity,
and atomic rejection/rollback when a pre-existing dangling reference exists.
See [ADR 0011](../decisions/0011-register-claude-through-generic-acp.md).

## Installed runtime and pin

| Component | Actually inspected/installed |
| --- | --- |
| Windows | NT 10.0.26300.0 amd64 |
| Go | 1.27.4 windows/amd64 |
| Node | 22.13.1; adapter requires Node >=22 |
| npm installer | 11.3.0 in the elevated installation execution; initial shell reported 10.9.2 |
| ACP adapter | @agentclientprotocol/claude-agent-acp 0.108.1, stable release v0.108.1 |
| Official Agent SDK dependency | @anthropic-ai/claude-agent-sdk 0.3.326 |
| Bundled native Claude CLI | 2.1.326, confirmed by --cli --version |
| Installation method | Isolated npm prefix/cache/config; no global install; lifecycle scripts disabled |

Official sources: [adapter repository](https://github.com/agentclientprotocol/claude-agent-acp),
[pinned release](https://github.com/agentclientprotocol/claude-agent-acp/releases/tag/v0.108.1),
and [npm package](https://www.npmjs.com/package/@agentclientprotocol/claude-agent-acp).
The standalone Windows archive was preferred but its transfer timed out after
180 seconds with only 7,536,896 of 232,779,819 bytes received. An earlier slow
PowerShell transfer was stopped. Partial archives were never extracted/executed.
The official npm fallback succeeded and retains its exact package lock outside
the repository. No preview package or arbitrary fork was installed.

Reproducible installation shape (not global):

```powershell
npm install --prefix ABSOLUTE_ISOLATED_TOOL_DIRECTORY --save-exact --ignore-scripts --no-audit --no-fund @agentclientprotocol/claude-agent-acp@0.108.1
```

The actual installation additionally used an isolated empty npm userconfig and
cache. Its tool root is under the directory referenced by:

```powershell
$phase = Get-Content (Join-Path $env:TEMP 'orchestrator-phase13e-current.txt')
$entry = Join-Path $phase 'npm-tools\node_modules\@agentclientprotocol\claude-agent-acp\dist\index.js'
& 'C:\Program Files\nodejs\node.exe' $entry --version
& 'C:\Program Files\nodejs\node.exe' $entry --cli --version
```

Temporary tools/evidence may expire. For a persistent deployment, install the same
pin into an operator-owned tool directory and update the configured absolute path.
Standalone releases require their bundled claude executable alongside the adapter.
CLAUDE_CODE_EXECUTABLE is a documented override for an existing native CLI; it was
not used here. No global Claude configuration was changed by the agent.

## ACP v1 and independent probe

CLAUDE_AGENT_ACP_PROTOCOL=v1 was explicitly supplied. No v2 negotiation, draft
methods or schema changes were needed. The probe used the existing Go ACP client
and shared supervisor with interactive stdin; stdout belonged only to ACP and
stderr was independently drained without exposing its content.

Observed result:

```json
{
  "protocol_version": 1,
  "agent_info": {
    "name": "@agentclientprotocol/claude-agent-acp",
    "version": "0.108.1",
    "title": "Claude Agent"
  },
  "auth_methods": [],
  "load_session": true,
  "native_session_id": "1753d1f5-9b65-4016-9d13-05398043d643",
  "new_session_succeeded": true,
  "root_observed": true,
  "root_succeeded": true,
  "cleanup_confirmed": true,
  "cleanup_authoritative": true,
  "cleanup_scope": "windows_job"
}
```

There is no canonical persisted orchestrator ID for this independent protocol
probe. Initialization and native session creation succeeded without a prompt.
Closing stdin allowed normal root exit; Job accounting separately confirmed zero
active owned processes. This is real adapter/process evidence, not model execution
or proof about every possible future tool/subagent process.

## Authentication and model readiness

The installed CLI's supported commands were inspected:

```powershell
& 'C:\Program Files\nodejs\node.exe' $entry --cli auth --help
& 'C:\Program Files\nodejs\node.exe' $entry --cli auth status --help
& 'C:\Program Files\nodejs\node.exe' $entry --cli auth login --help
```

The supported JSON status command returned exit 1, loggedIn=false, authMethod=none.
Only those fields and subscription type were retained, not account identity.
No authentication was performed automatically. The required external step is:

```powershell
& 'C:\Program Files\nodejs\node.exe' $entry --cli auth login
```

CLI help also supports --claudeai, --console and --sso. Select the flow appropriate
to an eligible account and billing setup. [Claude authentication documentation](https://code.claude.com/docs/en/authentication)
describes account-dependent login options. Consumer subscription access is not
the same as an API entitlement. For products built on the SDK, follow the
[official SDK authentication guidance](https://code.claude.com/docs/en/agent-sdk/overview),
including its restrictions on offering claude.ai login to third-party users.
Never paste keys/tokens into chat, repository examples or logs.

The real initialize response advertised no authentication methods to this minimal
client. Pinned source confirms terminal login methods are capability-dependent;
this client truthfully advertises no terminal-auth service. Keep auth_method_id
unset instead of inventing an advertised method or launching login in the daemon.
External CLI authentication can be checked again after restarting processes; its
actual persistence and model usability are still pending user login verification.

No model was hardcoded or selected. Session/model options, availability, billing
and response success must be checked after authentication. The generic adapter
currently uses the agent's configured/default model and does not set optional
ACP model/mode config options. API keys are supported by the SDK authentication
path, but no key was available or exercised here.

## Generic opt-in configuration

The [example](../../configs/claude-acp.example.json) uses the real repository
schema and a placeholder standalone executable. For this actually installed npm
runtime, override it as follows:

```powershell
$phase = Get-Content (Join-Path $env:TEMP 'orchestrator-phase13e-current.txt')
$entry = Join-Path $phase 'npm-tools\node_modules\@agentclientprotocol\claude-agent-acp\dist\index.js'
$testRoot = Join-Path $env:TEMP ('claude-orchestrator-test-' + [guid]::NewGuid().ToString('N'))
$work = Join-Path $testRoot 'workspace'
New-Item -ItemType Directory -Path $work | Out-Null
$definition = Get-Content .\configs\claude-acp.example.json -Raw | ConvertFrom-Json
$definition.executable = 'C:/Program Files/nodejs/node.exe'
$definition.args = @($entry)
$definition.directory = $work
$env:ORCHESTRATOR_ACP_CONFIG = $definition | ConvertTo-Json -Depth 5 -Compress
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex,claude'
$env:ORCHESTRATOR_HTTP_ADDR = '127.0.0.1:8080'
$env:ORCHESTRATOR_SQLITE_PATH = Join-Path $testRoot 'sessions.db'
$env:ORCHESTRATOR_SHUTDOWN_TIMEOUT = '90s'
go run ./cmd/orchestrator serve
```

This is the prepared deployment procedure, not a claim that authenticated model
execution has passed. If Codex is absent from PATH, set CODEX_EXECUTABLE to its
existing installation. Keep the database outside the workspace. No provider is
silently enabled and no credentials appear in this example. The task supplies
its explicit absolute native cwd, separate from the launch directory.

Existing provider-list availability means registered/executable resolved; doctor
reports HTTP liveness. Neither implies authenticated/model-ready. Inspect stages
and real outcomes instead. No diagnostics/API meaning was silently changed.

## Pending end-to-end and permission verification

After login, the full milestone still requires normal CLI/HTTP submission of:

```text
Create a file named ORCHESTRATOR_CLAUDE_OK.txt containing exactly the text CLAUDE_E2E_OK. Do not modify any other files.
```

Independently compare exact file bytes, the before/after workspace manifest,
canonical/native IDs, persisted completed state, one terminal event and cleanup
evidence. Real task/session IDs, the output file and event sequence do not exist
yet; none are fabricated from the independent probe or controlled-agent tests.
SSE is live-only, so the integration harness must subscribe before prompt
progress or explicitly synchronize capture; late subscription cannot replay.

Default ACP permissions remain denied. Explicit callback policies must validate
offered IDs, survive callback mutation and recheck cancellation at dispatch.
Those guarantees are covered by existing controlled regressions. No real Claude
file-write/terminal permission or explicit selection has been exercised yet.
Do not bypass permissions or enable unrestricted SDK access to force a passing
coding test. If an approved provider-side policy is used, limit it to the
specific isolated test action and record it independently from ACP denial.

Four boundaries differ: orchestrator intent, ACP permission decisions, SDK tool
policy, and OS containment. Process ownership is not filesystem/network isolation.
Pinned adapter source routes ACP cancelled permission outcomes to SDK denial;
the installed runtime behavior still needs an authenticated task test. Consult
[Claude permission documentation](https://code.claude.com/docs/en/permissions)
for installed-version rule semantics instead of assuming every tool has the same
path matcher. No global permission settings were weakened.

## Streaming, tool calls and subagent limitations

The unchanged generic mapping uses provider.output with reported kind/data;
process.completed/failed/interrupted follows drained accepted updates. Known and
unknown variants preserve opaque numeric lexemes, while sensitive keys and _meta
are recursively removed. This is not byte-identical raw protocol capture.

No real model chunks, tool calls/progress/results, plan updates or nested subagent
transcripts have been observed. The adapter's richer subagent/AIR features require
capability negotiation; this minimal v1 client does not advertise those extensions.
The generic adapter does not publish invented subagent events, and its native-ID
isolation rejects foreign-session updates. _meta-based nested transcript data is
not promised through the existing sanitizer. No domain expansion is justified by
unverified feature claims. ToolEvents and execution Resume remain false.

## Cancellation, persistence and recovery

The manager persists intent before RequestInterrupt. ACP session/cancel is a
notification, not termination proof. Confirmed interruption requires the existing
prompt/root/cleanup evidence; forced termination without protocol confirmation is
failed/unconfirmed. Successful foreground completion wins the relevant race.
Root outcome and cleanup uncertainty remain separate. Windows cleanup requires
authoritative Job count zero; Unix retains non-authoritative group evidence.

Real long-running Claude cancellation, acknowledgment, terminal uniqueness,
descendant cleanup, completion race and authenticated restart remain pending.
The independent idle-process probe demonstrates normal root exit and Job cleanup
only. No exhaustive goroutine-leak or filesystem-boundary claim is made.

Native conversation load was advertised, but not exercised for real history.
The generic adapter supports explicit capability-gated load_session_id for a new
task, never automatic execution replay. Resume=false keeps manager recovery
authoritative. Conversation loading, an interrupted execution and canonical
orchestrator recovery are distinct. Terminal SQLite persistence through the
Claude identifier is verified using a controlled agent, not a real model task.

## Fresh verification and audit evidence

| Environment | Exact command | Actual result |
| --- | --- | --- |
| Windows amd64, Go 1.27.4 | `go test -count=1 -timeout 180s ./...` | Passed |
| Same Windows environment | `go test -count=10 -timeout 180s ./internal/acp ./internal/providers/acp ./internal/process ./internal/providers/codex` | Passed |
| Same Windows environment | `go vet ./...` | Passed |
| Same Windows environment | Changed-Go-file `gofmt -l`; `git diff --check` | Passed, no formatting output |
| Same Windows environment | Native Job descendant/inheritance/stack-growth accounting probes, `-count=1` | Passed using real controlled OS processes; live count 1 was unconfirmed and terminated count 0 confirmed |
| Same Windows environment | `go test -race -count=1 ./internal/providers/acp` | Did not execute: CGO_ENABLED=0 |
| Native Ubuntu 24.04.5 under WSL2 kernel 6.6.87.2 amd64, Go 1.26.0 | `go test -race -count=1 -timeout 240s ./...` | Passed |
| Same Linux environment | `go test -race -count=10 -timeout 240s ./internal/acp ./internal/providers/acp ./internal/process` | Passed |
| Same Linux environment | `go vet ./...` | Passed |
| Real Claude ACP 0.108.1 on Windows | External Go probe overlay with `-v -count=1 -timeout 75s ./internal/app -run '^TestClaudeIndependentProbe$'` | v1 initialize/new-session/normal root exit/authoritative Job cleanup passed; no prompt |
| Real Claude model | Coding, streaming, permissions, cancellation, restart | Blocked: no authentication/model access established |

All test runs above are fresh, not cached results or compile-only checks.
No real Claude runtime was installed/executed on Linux; the Linux results cover
Go protocol, controlled subprocess and repository behavior. Codex regressions are
controlled tests in this phase, not a new live Codex run. The legacy CIM-based
Codex descendant test may skip under host access restrictions; direct native Job
tests provide separate process evidence. No broad console-close, filesystem or
network-isolation guarantee is inferred from those tests.

Test classifications:

- Configuration/domain checks are unit tests. The new config example cannot
  silently enable Claude or replace Codex.
- `TestClaudeConfigurationUsesSharedAdapterAndPersistentIdentity` uses a controlled
  ACP subprocess, the production generic provider builder/registry/manager, a
  temporary SQLite database, distinct canonical/native identities and one terminal
  completion event. It is not a Claude model task.
- Migration regressions independently reject the original provider CHECK with
  raw SQL, preserve populated version-four sessions/memories after upgrade, and
  verify corrupted-reference rollback. Existing migration repeatability and
  lifecycle tests also pass.
- The real pinned-adapter probe is opt-in through a Go overlay kept outside Git;
  ordinary tests never require an installed agent/account or model/network call.

The original domain/configuration rejection and provider CHECK failure were
reproduced before correction. The first draft of migration 0005 also reproduced
the deferred-counter commit failure with real linked data, which the guarded
foreign-key check corrected. No existing test assertion was weakened: the
expected migration count changed from four to five because a fifth migration now
exists.

## Worktree and remaining acceptance

### Authentication-checkpoint continuation: fresh Windows evidence

The continuation used the existing pinned installation and generic adapter. No
installation, process-runtime implementation or production source was changed.
The CLI task was executed from an external acceptance harness: production
`serve` composition, a built production CLI, loopback HTTP, coordinator/planner,
manager, registry, generic ACP, shared supervisor and an isolated SQLite database
and workspace. No provider test double replaced Claude in this attempt.

| Observation | Actual result |
| --- | --- |
| Canonical session | `ses_1c5944a6934922b1dcc5d2fc741ab3d2` |
| Native session | `4aed5d4f-4d1a-41e5-baed-49b3ecd31819` |
| SSE subscription | Connected while persisted state was `starting`, at `2026-11-18T18:19:25.3101167Z` |
| CLI task acceptance | Accepted |
| Actual SSE frames | Two `provider.output` available-command updates, followed by one `process.failed`; no model text/tool update observed |
| Output inspection | `ORCHESTRATOR_CLAUDE_OK.txt` absent; isolated workspace remained empty |
| Persisted state | `failed`, error code `provider_execution_failed` |
| Root observation | Observed; exit code 3221225786 after adapter finalization requested termination; this code alone does not diagnose the original prompt failure |
| Cleanup evidence | `authoritative=true`, `confirmed=true`, `scope=windows_job`, `termination_requested=true`, `output_truncated=false` |
| Terminal event count | Exactly one |
| Graceful server shutdown | Returned without an error |

A separate minimal diagnostic prompt through the same generic adapter returned
JSON-RPC error `-32000`; the underlying message contained an authentication marker.
Its root was observed and authoritative cleanup confirmed. Only error code and
allowlisted marker-presence booleans were recorded; raw stderr and untrusted error
messages were not published. A passing diagnostic test means failure classification
and cleanup were observed, not successful model execution. Together with the exact
installed CLI's `loggedIn=false` / `authMethod=none` status, this leaves model
authentication unresolved. It does not establish billing or model entitlement.

The server was then restarted against the same database through production
`serve`. Recovery logged `inspected=1`, `terminal_skipped=1`, `reconciled=0`,
`errors=0`. The public session API returned the identical failed session, including
its native ID; the session list contained exactly one record. The task was not
replayed. This verifies persistence/restart of a real **failed** attempt, not
persistence of a successful Claude coding task. The restart shut down cleanly.

Fresh continuation commands on Windows amd64 / Go 1.27.4:

```powershell
go test -count=1 -timeout 180s ./internal/providers/codex ./internal/session ./internal/storage/sqlite ./internal/api ./internal/app
go test -count=1 -timeout 180s ./...
go vet ./...
git diff --check
```

Both test commands passed uncached; vet and the normal repository diff check also
passed (Git emitted existing line-ending conversion warnings). These include controlled permission/cancellation and Codex
regressions; they do not substitute for real authenticated Claude permission and
cancellation tests. The earlier Linux race results above are prior-checkpoint
evidence, not new Linux executions during this continuation. No new live Codex
task was run. Real active-Claude cancellation, permission decisions, coding output
and completion/cancellation races remain blocked rather than passed.

External, opt-in Go overlays preserved the coding attempt, diagnostic and restart
checks without adding account-dependent tests to ordinary package discovery:

```powershell
go test -overlay $codingOverlay -v -count=1 -timeout 180s ./internal/app -run '^TestClaudeRealCodingAcceptance$'
go test -overlay $failureOverlay -v -count=1 -timeout 80s ./internal/app -run '^TestClaudeModelFailureClassification$'
go test -overlay $restartOverlay -v -count=1 -timeout 60s ./internal/app -run '^TestClaudeFailedTaskRestartEvidence$'
```

The first command failed its real acceptance assertion, as required by the missing
file and failed session. The latter two passed their diagnostic/restart assertions.
The overlay paths and environment inputs are preserved in the external harnesses;
`%TEMP%/orchestrator-phase13e-resume-current.txt` points to their evidence directory.
It contains `coding-report.json`, `coding-events.json`, `coding-session.json`,
`failure-classification.json`, `restart-report.json` and command logs. Credentials
were not captured. The requested follow-up is to authenticate the **same installed
CLI**, then repeat the still-unaccepted real-provider scenarios; signing into a
different Claude application is not proof of this CLI's readiness.

### Subsequent authentication-checkpoint preflight

After the next report that the exact bundled CLI had been authenticated, readiness
was checked again before launching any task. Both the adapter's `--cli auth status
--json` delegation and a direct invocation of its bundled native `claude.exe`
reported `loggedIn=false`, `authMethod=none`, with configuration directory
`%USERPROFILE%\.claude`. A separate check outside the sandbox returned the same
result under the same Windows identity. Inspection of the pinned wrapper confirmed
that `--cli` forwards to the bundled executable with inherited stdio; this check
did not identify a wrapper or sandbox explanation. Credential contents were not
read or printed. The user was asked to compare the three non-secret status fields
in the terminal where login succeeded, including any custom configuration path.

The requested `loggedIn=true` gate was therefore not met. No additional model task,
tool-permission test or active-task cancellation was attempted in this preflight;
the earlier failed task and its cleanup/restart evidence remain historical results.
This is an unresolved authentication-environment discrepancy, not a newly proven
ACP or orchestrator defect, and no production correction was made.

Fresh Windows amd64 / Go 1.27.4 `go test -count=1 -timeout 180s ./...` and
`go vet ./...` passed. These include controlled Codex and generic ACP regressions;
they do not establish authenticated Claude model access. Linux and live Codex were
not rerun in this preflight. Sanitized readiness checks, inventory and fresh test
logs are outside Git, under the directory referenced by
`%TEMP%/orchestrator-phase13e-authcheck-current.txt`. Only this document changed
during this preflight; the existing migration files and other work were preserved.

HEAD remains `522bef800d4cfbc3671ec61659e105ab67d0a62b`.
Existing modifications/untracked files are preserved. Previous migrations,
including pre-existing untracked 0004, are unchanged. No provider-neutral port,
ACP foundation, process supervisor, Codex implementation, session manager or
application composition production code changed. Nothing was staged or committed.

Added: configs/claude-acp.example.json, new config/app/migration regression tests,
migrations/0005_add_claude_provider.sql, ADR 0011 and this document.
Modified: internal/domain/agent.go, the migration-count expectation in the existing
SQLite test, and the decision index. No file was removed. Installation files,
lockfile, sanitized protocol probe and metadata inventory are outside the
repository under `%TEMP%/orchestrator-phase13e-current.txt`'s directory.

The milestone remains incomplete until authentication permits the actual coding
task and independent file inspection, real event capture, permission tests,
long-running cancellation/cleanup, completion race and persisted restart checks.
Continue that same workflow after login; do not substitute controlled tests or
unauthenticated native-session creation for these requirements.
