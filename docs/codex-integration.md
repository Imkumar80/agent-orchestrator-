# Real Codex CLI integration verification

This is an opt-in manual integration procedure. The ordinary Go test suite uses controlled fake executables and never requires a Codex account or network access. A real run can incur model usage and must only target a disposable workspace.

## Current verification status — Phase 12B.4

Real end-to-end execution passed on Windows NT 10.0.26300.0 amd64, Go 1.27.4, Codex CLI 0.169.0, authenticated through ChatGPT. The normal `agent-orchestrator serve` and `task create` commands exercised HTTP, the coordinator and deterministic planner, session manager, provider registry, Codex adapter, native Job Object runtime, event broker, SSE and SQLite. Configuration used a fresh temporary database and Git workspace, loopback port 52039, only Codex enabled, memory disabled and a 15-second shutdown window. Sandbox and approval settings remained the adapter defaults (`workspace-write`, `never`); no bypass mode or global configuration change was used.

The final-build task `ses_b5169336dd58b1bd1bf3945cfc0d0bd6` returned exactly `ORCHESTRATOR_E2E_OK`, with `thread.started`, `turn.started`, `item.completed`, `turn.completed` and exactly one `process.completed`. Created at 2026-11-17T21:40:32.4984518Z, it completed at 21:40:38.6092994Z. The native thread reference was persisted. CLI inspection, HTTP responses and supplementary read-only SQLite queries agreed on IDs, status, timestamps and empty success errors. The fixture README hash was unchanged; the prompt prohibited filesystem inspection/modification and external tools, and only an agent-message item was observed.

Real cancellation of `ses_11808a9ee0667e4dce973a718e9296d8` observed persisted `running` then `cancelling`, followed by `interrupted` with `user_cancelled`. The API reported acknowledgment, and SSE delivered exactly one `process.interrupted` with authoritative confirmed `windows_job` cleanup and `termination_requested: true`. These flags come from the production zero-active query; the API does not expose a separate raw active-count metric. The final session timestamp was 2026-11-17T21:40:39.2038358Z.

The API cannot subscribe before task creation because session IDs are server-generated and unknown sessions return 404. The test watched persisted `starting` sessions during an in-flight CLI request and subscribed before the real `thread.started` event. Both raw SSE framing and the normal CLI event stream were verified; streams closed after terminal delivery. A second subscriber disconnected without cancelling execution. Events remain in-memory and non-replayable. On server shutdown, SSE connections close before session cleanup, so clients must inspect persisted session state after restart rather than expect a shutdown terminal event on those closed connections.

Restart preserved completed and interrupted sessions and native references. Recovery logged before HTTP listening; a final restart inspected and skipped 12 terminal records with no errors and no resumed work. A synthetic stale-running SQLite fixture (no real orphan process) became `interrupted` with `recovery_unavailable`, verifying that Codex's unsupported resume is not faked. A second daemon using the live test database was rejected by the lease. Lease count was one while serving and zero after clean shutdown. This does not constitute a live crash/orphan recovery test.

Active shutdown with connected SSE clients passed after the fixes below: session `ses_4083be0bc4d5f39dfd7dfdd2a21d8119` persisted `interrupted` with `application_shutdown`, the streams closed cleanly, the server exited 0 about 29 ms after the targeted console signal, and SQLite remained readable with the lease released. Application code orders HTTP draining, tracked-session cleanup, broker shutdown, lease release and database close. No per-stage external instrumentation was added; exit status, stream closure, persisted state and database/lease inspection corroborated that sequence.

### Defects reproduced and corrected during real verification

1. Confirmed Codex interruption emitted `process.interrupted` but `Wait` returned nil. The session manager therefore persisted `completed`. Codex now returns `context.Canceled` for confirmed interrupted execution; blocking `Interrupt` and `Close` retain their successful return behavior. A deterministic adapter-to-manager regression verifies persisted interruption. Original failed session evidence was retained, not rewritten.
2. Codex inherited the daemon's console process group, so a server shutdown signal could stop the provider before manager intent was recorded. Native startup now includes `CREATE_NEW_PROCESS_GROUP` while preserving suspended startup, job assignment and containment. Real manager-owned shutdown then persisted the correct interruption state.
3. HTTP shutdown waited for open SSE streams, while session cleanup that would stop execution followed HTTP draining. A connected-stream test reached the 15-second deadline and exited 1. HTTP shutdown now releases its own SSE subscriptions before draining, without cancelling accepted execution directly. A regression verifies subscription cleanup, repeated shutdown and the independent execution context; the real scenario was rerun successfully.

The first synthetic stale fixture used six fractional timestamp digits instead of storage's nine-digit format. Recovery reported the malformed row; only that disposable fixture was corrected and retested. SQLite parsing and schema contracts were not changed.

Fresh Windows package/session/app/API tests, the full suite and vet passed. Native Ubuntu/WSL2 full race testing also passed. Windows race detection remains unavailable with CGO disabled. No cross-compilation or security-boundary penetration test was substituted for these real execution results. Complete raw test artifacts, original failures and correlation records were retained outside the repository under the temporary Phase 12B.4 evidence directory.

### Earlier verification evidence

The following historical record predates Phase 12B.4; its unverified items describe that earlier run.
Real Codex integration is **partially verified** on Windows with Go `1.27.4` and Codex CLI `0.169.0` (`codex login status`: logged in using ChatGPT). The standard npm `codex.cmd` shim was configured and the server started on loopback with a temporary SQLite database; `/health` returned `ok`. A read-only CLI task completed with `ORCH-VERIFY-2026` and `Go`, and SSE delivered actual Codex JSONL-derived output through the `process.completed` event. A separate task retrieved a global memory and returned `MEMORY-CODE-731` in its live event stream. The resulting session state was `completed`.

The Codex CLI's PowerShell shell tool failed with `CreateProcessWithLogonW failed: 5`; the first task read the fixture through an available workspace file tool instead. The sample was not modified. Live cancellation/process-tree cleanup, nonzero/timeout scenarios, server shutdown during active work, restart recovery/no-duplicate behavior, and effective filesystem/network sandbox enforcement remain **not run**. Therefore the adapter does not yet meet the full real-integration definition of done. Fake-process regression tests remain separate from these live results.

The current composition root creates the Codex adapter with its defaults: `workspace-write` sandbox and `never` approval prompts. `never` means Codex does not pause for a user approval prompt. The app does not currently expose sandbox or approval settings through environment configuration. The adapter requests the configured sandbox, but effective filesystem/network enforcement remains unverified on this Windows host because Codex's shell process creation was denied. The task below only asks Codex to read files.

## Prerequisites and preflight

Install Codex using the [official Codex CLI guide](https://developers.openai.com/codex/cli/) and authenticate using its documented sign-in method. Check the installation and authentication without displaying credentials:

```powershell
go version
codex --version
where.exe codex
codex login status
codex exec --help
```

`codex login status` exits successfully when credentials are present and reports the authentication mode. Do not print `auth.json`, tokens, API keys, or secret environment values. Do not run `codex logout`, modify global `config.toml`, or change user-level permissions for this test.

The provider invocation is `codex exec --json --cd <workdir> --sandbox workspace-write -c 'approval_policy="never"' -`, with the prompt on stdin and the process working directory set to the same workspace. For Codex versions that expose `--config` rather than the older `--ask-for-approval` flag, the adapter sends the canonical `approval_policy` setting as one argument. Current CLI help documents JSONL output, `--cd`, `--sandbox`, `--config`, and `-` as the stdin-prompt sentinel. The adapter waits for `thread.started` to confirm startup, forwards JSONL stdout as opaque provider output events, forwards stderr separately, and records process completion/failure/interruption. See [Codex non-interactive mode](https://developers.openai.com/codex/cli/non-interactive-mode) and the [CLI command reference](https://developers.openai.com/codex/cli/reference/).

On Windows, the standard npm `codex.cmd` shim is resolved to its installed `@openai/codex/bin/codex.js` entry point and launched through `node.exe` directly. The adapter does not invoke `cmd.exe` to run the shim. This path was exercised with Codex CLI `0.169.0`; other npm layouts should be checked against their shim and package entry point.

The Codex adapter owns stdout and stderr pipe handles through a private process runtime. Root-process waiting runs independently of the output readers, so a descendant retaining inherited output handles cannot prevent the root from being reaped. After root exit, the runtime reconciles the platform cleanup boundary, then drains output with a bounded deadline. If readers still hold open after the deadline, the adapter closes its read handles and marks `cleanup.output_truncated` in the terminal event.

On Unix, the runtime preserves the process-group signal mechanism. It reports when the group is gone, but process groups are not an authoritative count of every possible descendant; a child that escapes its group is outside that confirmation. On Windows, the native runtime creates the process suspended with an explicit STARTUPINFOEX list containing only its stdin/stdout/stderr handles. It assigns the exact process handle to a private Job Object before resuming the exact primary thread. The job enables KILL_ON_JOB_CLOSE and does not permit breakaway. Assignment or resume failure terminates the exact suspended process and reports startup and cleanup errors; there is no uncontained fallback. After root exit or cancellation, job termination is requested once and active-process accounting is polled for zero. Only that zero count confirms cleanup (`scope: windows_job`, `authoritative: true`, `confirmed: true`). A timeout or query failure remains unconfirmed. Closing the job is a containment fallback and never proof of zero active processes. Successful root exit remains completed even if cleanup fails. An unsuccessful Windows execution is interrupted only with cancellation intent, the job termination exit code, and confirmed zero active processes.

These docs confirm the current invocation shape, not compatibility with every installed release. Save the installed version and compare `codex exec --help` before testing. If local help differs, stop and update the adapter against the installed version before attempting the live run.

## Independent audit findings and Phase 12B.3E corrections

Phase 12B.3D reproduced two defects on Windows NT 10.0.26300.0 with Go 1.27.4: retained parent pipe handles were inheritable, and a stack-backed accounting buffer crossed a callback as uintptr. The stack-growth probe returned active=0 when the kernel still counted one process, including a falsely confirmed cleanup result. The original failing evidence remains preserved outside the repository.

Phase 12B.3E replaces os.Pipe with windows.CreatePipe using nil security attributes, making both base handles non-inheritable at creation. Only the three intended child ends receive inheritable duplicates, passed through the explicit STARTUPINFOEX list and closed after startup. Retained stdout/stderr/stdin handles stay non-inheritable. Real Windows tests inspect both base and duplicate flags, confirm normal prompt/output behavior, and exercise partial duplicate, attribute-list, creation, assignment and resume failures with handle-closure checks.

The production query now pins the accounting buffer and returned-length storage with runtime.Pinner before converting an address to uintptr, and defers Unpin until the callback and native call have returned on every path. Pinning guarantees address stability; KeepAlive alone did not. The native job-limit structure passed as uintptr is pinned for the same reason. Information class, exact returned size and API errors remain checked; only an authoritative successful zero count confirms cleanup.

The permanent stack-growth regression calls the production query from an injected wrapper that grows the Go stack and then performs the real Windows API call. While a real process is active, cleanup remains unconfirmed and an independent pinned kernel query reports one. After owned-job termination and root observation, both queries report zero and cleanup is confirmed. All three original independent audit probes, without assertion changes, also passed ten runs after the correction. This is controlled Windows-process evidence, not live Codex verification.


## Native process runtime compatibility

The Windows runtime uses the existing private process-runtime contract and `golang.org/x/sys/windows` v0.47.0. It does not use `exec.Cmd`, taskkill, PID enumeration, thread enumeration, or a compatibility fallback for production Windows startup. The root process and Job Object handles remain owned by one run; the primary-thread handle and parent copies of child pipe handles close after startup. One waiter collects the root result independently of output EOF. Concurrent interruption and closure share termination and resource ownership.

The job enables only `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, with neither breakaway flag enabled. The application platform policy is Windows 10 or Windows Server 2016 and later, consistent with the Go 1.26 toolchain: [Go minimum requirements](https://go.dev/wiki/MinimumRequirements). Windows 8/Server 2012 are unsupported. Although nested Job Objects exist on those earlier releases, availability of those APIs does not establish application compatibility. The minimum platform policy is distinct from the actual tested host version below. Restrictive parent jobs or host security policies can reject assignment; startup then fails without resuming the uncontained process.

Accounting uses `JobObjectBasicAccountingInformation` and the SDK's 48-byte layout. Tests validate every field offset, field alignment, and rejected buffer sizes. A successful query must return exactly the expected structure size; malformed accounting cannot establish zero active processes. A cleanup deadline leaves `confirmed: false` with an explicit error. Resource closure uses kill-on-job-close as containment fallback but cannot retroactively confirm a zero count. Caller contexts bound their waits; the supervisor separately bounds cleanup and output draining. Reader failures and output truncation remain observable independently of the root exit result.

Controlled-process tests reuse the Go test binary; they require no Codex credentials, helper installation, or model call. They exercise actual Windows Job Objects, a child and grandchild, explicit membership checks, active counts, inherited output pipes, argument and Unicode preservation, cancellation and completion races. Injected API failures cover partial startup, accounting, termination, wait, close and timeout behavior. These are process-runtime integration tests, not live Codex integration evidence. The earlier live Codex findings above predate this native runtime.

The tested Windows host reports Windows NT `10.0.26300.0`, amd64, with Go `1.27.4`. Native Linux regression execution uses Ubuntu 24.04.5 under WSL2 with Go `1.26.0`. Windows 386 and arm64 are cross-compilation targets only; their runtime behavior, other Windows versions, and restrictive nested-job hosts remain unverified. Windows race testing requires a compatible CGO compiler; the current Windows environment has `CGO_ENABLED=0` and no GCC toolchain. Linux supports race testing. A full Linux race run initially found an unrelated test log-buffer race in `TestAsyncOutcomePersistenceFailureIsLogged`; its log capture now uses a channel so the assertion waits for an owned log entry without sharing a mutable buffer. Further verification exposed contradictory duplicate-start tests. The existing policy is preserved: startup-pending duplicates are rejected, while already-running duplicates are harmless. The concurrent success test now exercises the documented running-session case; the existing blocked-start rejection test remains unchanged. The concurrent Codex interruption test now waits until both callers enter their completion waits before releasing the root result, preserving its strict error and terminal-event assertions.

Phase 12B.3E verification executed package tests, ten repeated package runs, full tests and vet on both Windows and native Linux. Test runs used `-count=1` or `-count=10`, so these were executed results rather than cached test passes. The full Linux `go test -race -count=1 ./...` passed after the test fixes above. All new Windows Job Object tests executed successfully. The legacy `TestWindowsInterruptTerminatesDescendantProcess` remains skipped on this host because CIM process inspection is denied; its skip is not process-tree verification evidence. Windows race testing did not run because CGO is disabled. Cross-compilation passed for windows/amd64, windows/386 and windows/arm64. Windows membership-test PID markers now use completed-file rename publication, with bounded retries for Windows sharing violations; membership assertions remain unchanged. Linux's raw diff check reports pre-existing CRLF lines in README.md and SKILL.md; its CRLF-aware check passes without modifying those files. These results do not provide live Codex verification for the new runtime.

## Isolated workspace and server configuration

Use a new directory outside the project checkout, and initialize it as a Git repository because Codex non-interactive mode expects a Git workspace:

```powershell
$testRoot = Join-Path $env:TEMP 'codex-integration-test'
New-Item -ItemType Directory -Force -Path $testRoot | Out-Null
Set-Content -LiteralPath (Join-Path $testRoot 'README.md') -Value '# Disposable Codex integration fixture'
Set-Content -LiteralPath (Join-Path $testRoot 'sample.txt') -Value @'
The project identifier is ORCH-VERIFY-2026.
The application language is Go.
'@
git -C $testRoot init
git -C $testRoot status --short
```

Check that the path exists, is writable by the signed-in Windows user, and contains only the disposable fixture. Do not pass the main repository as the task working directory. Confirm the database file and parent directory are writable; point SQLite at a separate temporary file for this run.

In one PowerShell terminal, configure a loopback-only server and isolated database, then start it:

```powershell
$env:ORCHESTRATOR_HTTP_ADDR = '127.0.0.1:8080'
$env:ORCHESTRATOR_SQLITE_PATH = Join-Path $env:TEMP 'codex-integration-test.db'
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex'
go run ./cmd/server
```

Use a fresh database path or remove only a database file you created specifically for this test after shutting the server down. Do not point this procedure at your normal orchestrator database if you need to preserve its sessions.

## Basic task and live events

In another terminal, create the read-only task through the CLI:

```powershell
$testRoot = Join-Path $env:TEMP 'codex-integration-test'
go run ./cmd/orchestrator task create `
  --description 'Read sample.txt and report its project identifier and application language. Do not modify files.' `
  --provider codex `
  --workdir $testRoot
```

Record the returned session ID. Verify `GET /api/v1/sessions/{id}` or the CLI `session get` reports an initial running state, then wait for it to become `completed` or `failed`. Check that the session persisted in the isolated SQLite database and that completion/error state matches the process outcome. A successful answer should include `ORCH-VERIFY-2026` and `Go`. Compare the test workspace before and after; no file should have changed.

For a live event stream, start `session logs <session_id>` immediately after creating a long-enough task. Events are in-memory and not replayable, so subscribing after completion does not show prior events. Confirm that JSONL output and stderr events arrive in a sensible order and that the CLI exits after the terminal event. The SSE stream closes on a terminal event; it is not a durable transcript.

## Cancellation

Create a longer task against the disposable fixture with an explicit instruction not to edit files. Cancel it using:

```powershell
go run ./cmd/orchestrator session cancel SESSION_ID
go run ./cmd/orchestrator session get SESSION_ID
```

For Codex's synchronous interrupt path, confirm the session is `interrupted` after the owned process tree exits. Asynchronous adapters may report `cancelling` while stop is pending; only the observed execution outcome selects the terminal state. To inspect process cleanup, identify the Codex process by its command line and parent process while the task is running, and verify that exact process and its children exit after cancellation. Do not terminate a guessed PID or use a broad process-kill command. On Windows the adapter terminates its owned Job Object and confirms zero active processes; it does not enumerate PIDs or invoke taskkill. Deterministic Windows integration tests exercise real child and grandchild processes, inherited pipes, cancellation and assignment failure without requiring Codex credentials.

## Failure cases

Run only in the temporary database/workspace:

- **Invalid executable**: set `CODEX_EXECUTABLE` to a nonexistent temporary path and start the server. Startup should fail during provider initialization before the listener accepts tasks.
- **Invalid working directory**: submit a task using a nonexistent path. The request should fail validation and no Codex process should appear.
- **Nonzero process exit**: use a temporary executable shim only if you control it and can guarantee it is invoked instead of the real CLI. Fake-process regression tests cover nonzero exit handling; do not corrupt a real installation to trigger failure.
- **Startup timeout**: test with a controlled fake executable and short `StartupTimeout` in an opt-in Go test, not by delaying or modifying a real Codex installation.
- **Malformed JSON and large lines**: existing fake-process tests cover malformed/unexpected output handling and the configurable line limit (8 MiB by default). Preserve sanitized captures only; never save credentials or unrelated workspace output.
- **Unauthenticated state**: do not log out the real user. Mark this scenario untested unless a separately isolated Codex home with no credentials can be configured without exposing or copying the real credential store.
- **Server shutdown**: use a disposable execution and stop only the test server. Verify the session closes as interrupted and inspect the exact child process tree for cleanup.

## Memory context

Create a global semantic record in the isolated database through the CLI or API with content `The integration verification code is MEMORY-CODE-731.`. Submit a task asking only for that code, with `ORCHESTRATOR_MEMORY_ENABLED=true`. Confirm the selected memory appears in the bounded `StartRequest.MemoryContext` boundary and is labeled untrusted reference data, while the original user task remains separate. Verify the actual answer contains `MEMORY-CODE-731`. This test uses a live model response and is manual; automated tests cover retrieval, coordinator forwarding, and prompt formatting with deterministic fakes.

## Restart recovery

Start a long task in the disposable workspace and stop the orchestrator while it is active. Restart it with the same temporary database. The Codex adapter does not advertise resume, so recovery should mark the stale session interrupted and must not start duplicate work or kill a process by a persisted PID. Check the session through the CLI and review startup recovery logs. Inspect the old process tree by its verified parent/command-line relationship; do not kill a process if ownership is ambiguous.

## Compatibility and security checks

- The installed CLI's `--json`, `--cd`, `--sandbox`, `--ask-for-approval`, and stdin `-` behavior must match the adapter invocation. Current official CLI docs document these options and the `thread.started` JSONL event, but a real version-specific run remains necessary.
- `workspace-write` is the current application default. Inspect effective policy before a live run; do not use `danger-full-access` or grant extra writable roots.
- The HTTP server should bind to `127.0.0.1` for this test. Never expose the test server publicly.
- Inspect logs and captured fixtures for secrets before sharing them. Keep prompts and fixture content synthetic.
- Confirm only the temporary fixture and temporary SQLite data were involved; do not run destructive prompts against the project repository.

## Troubleshooting and status reporting

If `where.exe codex` finds nothing, configure the server's `CODEX_EXECUTABLE` only after installing the CLI in a known location. If `codex login status` fails, authenticate through Codex's supported sign-in flow; never paste tokens into commands or logs. If the session remains `starting`, inspect sanitized startup stderr and confirm `thread.started` is emitted by that CLI version. If it remains `running` after the CLI exits, inspect the persisted session lifecycle and terminal event. If SSE shows no events, the subscription may have started too late because event history is not durable.

Record each scenario as **passed**, **failed**, or **not run**, with the CLI version, final session status, event types observed, and whether the exact process tree exited. Do not label real integration verified until a real authenticated Codex run, live SSE, cancellation, final persistence, memory prompt delivery, and restart recovery have all been observed. The current machine is blocked at installation because `codex` is missing; none of those real scenarios are claimed as passed.
