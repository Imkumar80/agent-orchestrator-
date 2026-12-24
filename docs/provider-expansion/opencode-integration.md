# OpenCode integration: configuration prepared, live verification blocked

## Status and tested environments

Phase 13D is **blocked for real-provider acceptance**. No OpenCode executable
was found in the installation locations checked on Windows or native Linux/WSL2.
There is no tested OpenCode version, installation method, authentication status,
model, native session ID, coding-task result or cancellation result to report.
No OpenCode process was started, no credentials were accessed, and no installation
or global configuration change was performed. This document separates preparation
from real runtime evidence.

Discovery environment: Windows NT 10.0.26300.0 amd64, Go 1.27.4; Ubuntu 24.04.5
under WSL2 kernel 6.6.87.2 amd64, Go 1.26.0 for regression verification.

Windows discovery used Get-Command/where.exe, npm's reported global module root,
and scoped checks of npm legacy/scoped OpenCode packages, common .opencode/.bun/
.local bin directories, Scoop, Chocolatey, WinGet links/packages, Program Files
and local OpenCode application directories. No configured ACP executable override
was supplied in the current environment. Linux command lookup and explicit native
bin locations also returned no executable. An installation elsewhere is possible;
supply its absolute path before continuing. Credentials/configuration stores were
not searched for authentication data.

The prerequisite is a real OpenCode CLI binary, followed by user-managed model
authentication/configuration. See [official installation instructions](https://opencode.ai/docs/).
Current documentation directs Windows users to standalone platform binaries;
this phase does not run an installer. After installation, record the exact version
and help output before assuming the current online contract applies:

```powershell
$openCodeExe = (Resolve-Path -LiteralPath 'C:\tools\opencode\opencode.exe').Path
& $openCodeExe --version
& $openCodeExe --help
& $openCodeExe acp --help
```

These commands are a next-step procedure, not commands that succeeded here.
The adapter requires a native executable on Windows, not a .cmd/.bat shell shim.

## Existing architecture and opt-in configuration

No OpenCode-specific provider implementation is needed for the documented ACP
baseline. The existing composition root binds the explicitly enabled opencode
identifier to internal/providers/acp, then uses the existing registry, manager,
coordinator/planner, HTTP API and HTTP-only CLI. Protocol I/O remains in
internal/acp and process ownership remains exclusively in internal/process.
Codex retains its existing constructor and default operational-provider selection.

The checked-in [configuration example](../../configs/opencode-acp.example.json)
matches the actual strict ORCHESTRATOR_ACP_CONFIG schema. Its executable is a
placeholder and is not an assertion of installation. No sample is loaded
automatically. Set its executable to an installed binary; directory is the launch
cwd, while each native ACP session receives the explicit task working directory.

Terminal 1, after supplying the prerequisite:

```powershell
Set-Location C:\Users\kumar\Agent-Ochestrator
$testRoot = Join-Path $env:TEMP ('orchestrator-opencode-' + [guid]::NewGuid().ToString('N'))
$work = Join-Path $testRoot 'workspace'
New-Item -ItemType Directory -Path $work | Out-Null
$openCodeExe = (Resolve-Path -LiteralPath 'C:\tools\opencode\opencode.exe').Path
$definition = Get-Content .\configs\opencode-acp.example.json -Raw | ConvertFrom-Json
$definition.executable = $openCodeExe
$definition.directory = $work
$env:ORCHESTRATOR_ACP_CONFIG = $definition | ConvertTo-Json -Depth 5 -Compress
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex,opencode'
$env:ORCHESTRATOR_HTTP_ADDR = '127.0.0.1:8080'
$env:ORCHESTRATOR_SQLITE_PATH = Join-Path $testRoot 'sessions.db'
$env:ORCHESTRATOR_SHUTDOWN_TIMEOUT = '90s'
go run ./cmd/orchestrator serve
```

If Codex is not on PATH, set CODEX_EXECUTABLE to its existing installation before
starting; enabling OpenCode does not silently replace Codex. The database is
outside the agent workspace. Timeouts are per operation; the larger application
grace period accommodates multi-stage cleanup but is not evidence that a real
OpenCode shutdown finishes within it.

The example uses args ["acp"], startup 60s, shutdown 15s, output drain 5s, event
publication 1s and buffer 256. Environment overrides are supported by the existing
environment object and are inherited only by the subprocess. The example supplies
none. Do not print configuration objects containing credentials or put secrets in
arguments/repository files. Authentication selection is optional auth_method_id;
leave it unset unless an actual initialize response advertises the selected agent
method. No automatic login, installation, permission approval or model is supplied.

## Documented ACP/auth/model behavior: not experimentally verified

[OpenCode's ACP documentation](https://opencode.ai/docs/cli/acp/) describes
`opencode acp`, v1 JSON-RPC over stdin/stdout, diagnostics on stderr, a private
internal server, and exit when stdin closes. It documents opencode-login as an
authentication method, existing credentials, native session loading and cancelled
prompt stop reasons. These are research findings, not observations of an installed
version in this phase. Exact version/capabilities/auth method data must be captured
from a real handshake before acceptance.

Authentication remains a foreground operator action. Consult the installed
version's authentication help and [official ACP setup](https://opencode.ai/docs/cli/acp/).
Do not invoke interactive login from the orchestrator daemon. Codex authentication
does not prove OpenCode has usable model credentials.

[OpenCode configuration](https://opencode.ai/docs/config/) documents project model
configuration. Select a model actually available to the operator in the isolated
project using the installed version's schema; no model name is hardcoded here.
The generic adapter sends a text prompt and uses the agent's configured model;
it does not currently select ACP config options or modes. If runtime verification
requires session-level selection, propose a generic capability-gated extension
separately rather than adding OpenCode branches to orchestration.

## Permissions and workspace boundary

The generic adapter's default permission response remains cancelled/denied. Its
offered-option validation and cancellation-at-dispatch protection are unchanged.
The environment configuration exposes no auto-approval or callback policy.
Filesystem/terminal client capabilities are not advertised.

OpenCode's own [permission rules](https://opencode.ai/docs/permissions/) separately
determine which actions ask a client and which execute internally. V1/V2 rule
names differ. Denying incoming ACP requests does not prove a complete filesystem
sandbox or prevent agent-configured plugins/tools from acting without a request.
OS process containment is not filesystem access isolation. None of those real
OpenCode boundaries was verified here.

Keep deny-by-default for first verification. Do not enable unrestricted execution
to obtain a green file-creation test. If the requested write is denied, record the
denial; any subsequent safe provider-side policy must be explicitly reviewed and
restricted to the isolated test workspace/target file using the installed schema.

## Real execution procedure and evidence still required

Before model work, independently probe initialize/session creation through the
existing ACP client and supervisor, preserving sanitized version/capabilities,
stdout framing, stderr separation and owned-process cleanup evidence. This probe
has **not** run because the executable is missing. Do not reuse an arbitrary
OpenCode server or equate a process launch with ACP readiness.

After that probe and model setup, use another terminal with the exact workspace
path printed/chosen in Terminal 1:

```powershell
Set-Location C:\Users\kumar\Agent-Ochestrator
go run ./cmd/orchestrator --server http://127.0.0.1:8080 doctor
go run ./cmd/orchestrator --server http://127.0.0.1:8080 provider list --json
go run ./cmd/orchestrator --server http://127.0.0.1:8080 task create --provider opencode --workdir 'ABSOLUTE_TEST_WORKSPACE' --description 'Create a file named ORCHESTRATOR_OPENCODE_OK.txt containing exactly the text OPENCODE_E2E_OK. Do not modify any other files.' --json
go run ./cmd/orchestrator --server http://127.0.0.1:8080 session logs SESSION_ID
go run ./cmd/orchestrator --server http://127.0.0.1:8080 session get SESSION_ID --json
```

The example commands above are unexecuted instructions, not successful test
evidence. HTTP acceptance/startup is not completion. Record canonical and native
IDs separately, snapshot the workspace before/after, and independently verify
the exact output bytes and directory differences. For example:

```powershell
$output = Join-Path 'ABSOLUTE_TEST_WORKSPACE' 'ORCHESTRATOR_OPENCODE_OK.txt'
$expected = [System.Text.Encoding]::UTF8.GetBytes('OPENCODE_E2E_OK')
$actual = [System.IO.File]::ReadAllBytes($output)
if ([Convert]::ToBase64String($actual) -ne [Convert]::ToBase64String($expected)) {
    throw 'Output bytes differ from the expected text'
}
```

Do not pre-create the target file. Provider configuration files created explicitly
before the agent starts belong to the baseline manifest; no other agent-created
workspace files are expected.

### Streaming

Expected generic mapping is provider.output with a reported kind and sanitized
data, followed by one process.completed/failed/interrupted. The adapter preserves
opaque number precision and processes accepted updates before terminal delivery.
Tool status is reported data, not an invented success signal. The actual OpenCode
update sequence, permission requests, plan/mode updates and unknown variants are
all **not observed** in this phase.

SSE is live-only with no history/replay. Starting session logs after task creation
can miss fast output. A reliable integration harness must pre-subscribe by a known
canonical ID or synchronize task acceptance/subscription before allowing prompt
progress. The example interactive commands alone do not prove complete capture.
Record exact terminal counts and valid session identity in the actual harness.

### Cancellation, process cleanup, restart and history

Use a harmless text-only long-running prompt, subscribe while it is active and
cancel via `session cancel SESSION_ID --json`. Persisted intent, ACP cancelled
response, independent root outcome, supervisor cleanup evidence and exactly one
interruption event must agree. Accepted cancellation alone proves no termination.
Ignored cancellation escalates under the existing adapter policy; missing protocol
confirmation remains failed/unconfirmed even if the owned tree is forcefully
stopped. Successful foreground completion wins cancellation races.

On Windows, only authoritative zero-active Job accounting confirms owned-tree
cleanup; Unix retains its documented non-authoritative process-group scope. Do
not infer containment of separately owned servers or delegated external work.
No real OpenCode descendant membership/cleanup, ignored-cancel behavior or root
race was exercised here. Supervisor native probes and controlled ACP agents are
separate evidence, not a substitute.

Optional load_session_id loads an explicitly identified native conversation only
when loadSession is advertised. It does not resume an interrupted execution. The
adapter advertises Resume=false; manager recovery never replays old ACP work.
Test completed-session persistence and daemon lease behavior across restart using
the same temporary database when the real runtime is available. No real OpenCode
history, native load or restart experiment ran in this phase.

## Diagnostics and missing prerequisites

| Observation | Meaning / next action |
| --- | --- |
| OpenCode binary missing | Current blocker; supply a real executable, then record --version and help |
| Example path fails resolution | Replace placeholder with an existing native path; constructor lookup fails closed |
| Invalid workspace | Supply an absolute existing directory; launch cwd and native session cwd are distinct |
| Provider listed available | Existing API means registered/executable resolved, not authenticated or initialized |
| doctor healthy | HTTP process liveness only; it explicitly does not claim provider readiness |
| ACP startup/version/session error | No execution readiness; inspect safe stage/cause diagnostics and installed version |
| Authentication/model error | Configure the real agent interactively outside the daemon; never print secrets |
| Permission denial | Preserve denial; do not reinterpret it as a successful coding task |

The current API has no full staged authentication/readiness status model. No new
status meaning, doctor probe, schema or API endpoint was invented while the real
runtime was unavailable. No production-code defect was reproduced in this phase.

## Controlled tests and acceptance checklist

`TestOpenCodeExampleUsesExplicitGenericACPConfiguration` validates the checked-in
example through the actual strict configuration parser, rejects implicit enablement
and preserves Codex defaults. Existing configured-ACP HTTP/composition tests use a
controlled Go test executable, not OpenCode. Generic permission, ordering, numeric
precision, cancellation, cleanup and SQLite tests remain deterministic.

| Required live evidence | Current result |
| --- | --- |
| Exact OpenCode version and executable | Blocked: not found in checked locations |
| Authentication and usable model | Unknown; no credentials inspected |
| Independent ACP v1 initialize/new/prompt | Not run |
| CLI/HTTP coding task and exact file | Not run; no canonical/native live IDs |
| Actual message/tool/permission event capture | Not run |
| Real cancellation and authoritative Windows cleanup | Not run |
| Completion/cancellation race, native history/restart | Not run |
| Provider-specific filesystem/terminal restrictions | Not verified |

No new ADR, provider implementation, ACP/process fork, migration, configuration
loader or composition refactor is required to prepare this binding. Live acceptance
must stay blocked until the evidence above exists. Hermes remains out of scope.

### Fresh regression results in this phase

| Environment | Exact command | Classification / result |
| --- | --- | --- |
| Windows NT 10.0.26300.0 amd64, Go 1.27.4 | `go test -count=1 -timeout 180s ./...` | Unit, controlled subprocess, persistence and HTTP tests passed; includes Codex regressions |
| Same Windows environment | `go test -count=10 -timeout 180s ./internal/providers/acp ./internal/process` | Controlled ACP and native OS process tests passed |
| Same Windows environment | `go vet ./...` | Passed |
| Same Windows environment | `gofmt -l internal/config/opencode_example_test.go`; `git diff --check` | Passed, no formatting output |
| Same Windows environment | `go test -v -count=1 -timeout 30s ./internal/config ./internal/app -run 'TestOpenCodeExample\|TestConfiguredGenericACPIsOptIn\|TestConfiguredACPThroughHTTPComposition'` | Sample/opt-in parser and controlled HTTP composition passed |
| Same Windows environment | `go test -v -count=1 -timeout 30s ./internal/process -run '^TestWindowsJob(ContainsDescendantsAndReconcilesInheritedPipes\|HandleInheritanceFlags\|AccountingRemainsAuthoritativeAcrossStackGrowth)$'` | Real controlled processes: Job descendants, non-inheritable parent handles, live count 1 rejected as cleanup, terminated count 0 confirmed |
| Native Ubuntu 24.04.5 under WSL2, Go 1.26.0 amd64 | `go test -race -count=1 -timeout 240s ./...` | Passed |
| Same Linux environment | `go test -race -count=10 -timeout 240s ./internal/providers/acp ./internal/process` | Passed |
| Same Linux environment | `go vet ./...` | Passed |
| Windows / Linux | Real OpenCode success/cancellation/authentication | Blocked, not run |

All listed test executions are uncached (`-count` supplied). These are not
cross-compilation results. The pre-existing CIM-based Codex descendant test may
skip under host access restrictions; direct native Job accounting/membership
tests provide separate actual OS evidence. No fresh live Codex task was run in
this phase; its controlled regressions passed. No Windows race claim is made.

Files added: this document, configs/opencode-acp.example.json and
internal/config/opencode_example_test.go. No existing file was modified or
removed. Recorded HEAD remains `522bef800d4cfbc3671ec61659e105ab67d0a62b`.
Existing changes, untracked files and migration contents/timestamps were preserved;
nothing was staged or committed. Local integrity evidence is referenced by
`%TEMP%/orchestrator-phase13d-current.txt` and may expire.
