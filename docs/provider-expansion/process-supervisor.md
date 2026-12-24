# Shared process supervisor (Phase 13B)

## Boundary and API

`internal/process` extracts the private Codex OS runtime. Codex selects its
executable, arguments, sandbox, environment and prompt, parses output, confirms
startup and interprets outcomes. The shared package knows no provider protocol,
domain session, publisher, database, HTTP server or ACP client. No dependencies
were added. The adapter's private runtime interface remains only as an injection
seam; its production implementation delegates to this package.

```go
p, err := (process.Supervisor{}).Start(process.Spec{
    Context: ctx, Executable: executable, Args: args,
    Directory: workdir, Environment: environment,
    InteractiveStdin: true,
})
// On successful Start, the caller must eventually Close p.
// Read stdout and stderr concurrently; write protocol input through p.Stdin().
root, waitErr := p.Wait(ctx)
cleanup := p.WaitCleanup(ctx)
```

The zero-value Supervisor uses a two-second cleanup deadline. A positive
CleanupTimeout changes only this process infrastructure policy. Spec.Environment
is a replacement environment, with nil inheriting the parent. Adapters resolve
executables and select arguments without shell interpolation. Stdin is either
a finite, caller-owned Reader or an owned interactive pipe, never both. The
finite reader must itself be cancellable/finite: arbitrary blocked user Readers
cannot be forcibly stopped by Go. Closing the process does not close arbitrary
caller-owned input sources.

| Operation | Ownership and semantics |
| --- | --- |
| Start | Returns only after native startup succeeds; Windows containment precedes resume. A cancelled startup is rejected. Lifetime context cancellation requests termination. |
| Stdin / CloseStdin | Interactive writer, or nil for finite input. Closing stdin is idempotent and communicates EOF only. A blocked write can be interrupted by CloseStdin/Close. |
| Stdout / Stderr | Runtime-owned handles with one reader per stream; different streams can be consumed concurrently. Consumers report EOF/errors and leave resource release to Process.Close. |
| Wait | Any number of concurrent callers observe the same root Outcome. Its returned error is a caller wait error; Outcome.Err records execution error. Caller cancellation does not terminate the process. |
| Terminate | One shared platform request, without waiting for root or cleanup confirmation. Repeated/concurrent calls share the result. It is not evidence that descendants exited. |
| WaitCleanup | Observes the shared, bounded reconciliation that begins on natural or requested root exit. Caller deadlines bound only observation. Root success is never replaced by cleanup failure. |
| Drain | Waits for exactly two ReaderResults on a channel buffered for both. Deadline closes owned resources, marks OutputTruncated, and bounds a second finalization wait. Reader errors remain separate. No reader goroutine is created by Drain. |
| Close | Releases resources once, safely racing root waiting. Early Close requests termination and can report unconfirmed cleanup. It does not replace WaitCleanup. |

Process resources remain caller-owned until Close, even after natural exit.
Closing exposed raw readers independently may produce a later close error;
consumers should use the process ownership operations instead. Native wait and
handle cleanup failures are retained. A caller's cleanup wait timeout means
unknown evidence, not zero active processes. The caller can retry observing
the shared cleanup result. The bounded reconciliation itself is not retried.

## Lifecycle

```mermaid
sequenceDiagram
    participant A as Provider adapter
    participant P as Shared supervisor
    participant O as OS / owned tree
    participant M as Session manager
    A->>P: Start(Spec)
    P->>O: Contained platform startup
    P-->>A: Process / streams
    A->>P: Write stdin; consume stdout/stderr
    Note over A: Parse provider protocol and startup
    opt Cancellation or parser failure
        A->>P: Terminate
        P->>O: Request owned-tree termination
    end
    O-->>P: Root exit (independent of readers)
    P-->>A: Wait returns root Outcome
    P->>O: Reconcile descendants / obtain cleanup evidence
    P-->>A: WaitCleanup returns separate CleanupOutcome
    A->>P: Drain reader results; Close
    Note over A: Interpret provider outcome; publish provider events
    A-->>M: Provider Wait outcome
    M->>M: Persist authoritative terminal status
```

Root exit triggers reconciliation even if an adapter is not yet waiting.
Descendants retaining output handles cannot prevent root observation. Drain
is separate because only the adapter knows when protocol consumers finished.
Codex still waits for cleanup and readers before its single terminal provider
event; the manager's persistence and shutdown policies are unchanged.

## Platform guarantees

Windows uses the extracted native implementation: non-inheritable base pipes,
three inheritable child duplicates, explicit STARTUPINFOEX handle list, suspended
CreateProcess, a private KILL_ON_JOB_CLOSE Job Object, assignment before resuming
the retained primary thread, and a separate console process group. Breakaway
and uncontained fallbacks remain disabled. Pinned job-accounting buffers and
exact returned-size validation remain intact. Only an authoritative active
count of zero confirms cleanup. Closing a job is fallback containment, never
confirmation. Broad console-close/logoff isolation remains unverified.

Unix retains os/exec, Setpgid, explicit output pipes and an independent cmd.Wait.
SIGKILL targets the process group. Group disappearance is observable, but is
not Windows-style authoritative proof about every descendant. Escaped groups
and platform zombie/reaping behavior remain limitations. Other Go targets keep
the prior compatibility implementation and explicitly cannot confirm tree
cleanup; building them is not a containment guarantee.

The platform source bodies were mechanically extracted. Reversing package,
neutral error/label names and removing the added stdin-pipe helper reproduces
the recorded original platform-file hashes. No low-level startup ordering was
changed. Windows now returns a neutral ExitError; the Codex boundary maps it
back into its existing ProcessError convention. Public multi-waiter observation,
interactive input and shared draining are additions, not provider capabilities.

## Verification scope

Tests use controlled Go test-binary subprocesses, not authenticated agents.
Windows native tests cover root/child/grandchild Job membership and accounting,
inherited pipes, pinned queries under stack growth, inheritance flags, partial
startup failures, termination failures, cleanup uncertainty and handle closure.
Those tests moved with the native implementation. Provider event/lifecycle
assertions remain in Codex; private API-injection cases now use equivalent
boundary decorators, while real native API failure tests remain in process.

Generic tests cover interactive input/EOF, independent stdout/stderr, exit codes,
startup validation/cancellation, concurrent waiters and termination, early Close,
repeated release, bounded draining and root success despite cleanup failure or
timeout. Unix descriptor failure tests moved; Codex inherited-pipe and lifecycle
tests continue exercising the shared implementation. No live Codex, OpenCode
or Hermes task was run. No ACP adapter or process-runtime extraction inside ACP
was introduced. See the phase report for exact fresh commands and environments.

## Executed verification

Windows NT 10.0.26300.0 amd64, Go 1.27.4:

- `go test -count=1 -timeout 180s ./...` passed.
- `go test -count=10 -timeout 180s ./internal/process ./internal/providers/codex`
  passed. Native Job Object/handle tests executed. The existing CIM-based
  TestWindowsInterruptTerminatesDescendantProcess skipped because process
  inspection is denied; it is not counted as passed containment evidence.
- The direct public-supervisor inherited-pipe regression passed ten focused
  runs; successful root exit is observed before either reader is started.
- `go vet ./...`, formatting and `git diff --check` passed.
- Windows race invocation failed before running tests: CGO_ENABLED=0. There
  is no Windows race claim.

Native Linux Ubuntu 24.04 under WSL2, kernel 6.6.87.2, Go 1.26.0 amd64:

- `go test -count=10 -timeout 180s ./internal/process ./internal/providers/codex`
  passed, including inherited-pipe regressions.
- `go test -race -count=1 -timeout 240s ./...` and `go vet ./...` passed.

These are uncached test executions. Actual subprocess tests use controlled test
binaries; failure injection and generic cleanup-uncertainty tests are synthetic.
No live agent integration was performed. Full repository builds and process/
Codex test compilation passed for windows/amd64, windows/386 and windows/arm64;
the compatibility supervisor also built for plan9/amd64. Only Windows amd64
and Linux amd64 were executed; other targets were compiled, not runtime-tested.

All pre-existing work outside the documented extraction paths retained its
contents and timestamps. This includes ACP, SQLite migrations, session manager,
composition root and root README. No files were staged or committed. Local
raw logs/manifests are outside the repository in the temporary directory named
`orchestrator-phase13b-1388e6d129e445c38417c72bc6c6febb`; they may expire.

## Phase 13B.1 independent audit

Verdict: **conditionally accepted after correction** for the tested Windows
amd64 and Linux amd64 environments and the explicit I/O cooperation contracts.
The original snapshot was not accepted unchanged. No production-readiness,
universal Windows-host or real ACP-provider compatibility claim is made.

### Reproduced Windows ownership defect and correction

High severity: startup and release paths discarded ownership before a native
close succeeded. A primary-thread handle was cleared before CloseHandle; a
child duplicate was removed from the cleanup list before CloseHandle; jobClosed
was set before a containment-fallback close; and a failed root-handle close
could not be retried after closeOnce. Startup probes observed real retained
handles. A termination/fallback probe obtained a successful kernel query showing
**one active process after Close**, while the runtime had abandoned its job.

An additional real-API probe protected this test-owned job with
HANDLE_FLAG_PROTECT_FROM_CLOSE. Native CloseHandle failed and the job retained
one active process. After the test removed protection, the original repeated
Close still abandoned it. This was reproduced using an overlay of the exact
pre-audit source, without changing the working source back. Microsoft documents
the [protection flag](https://learn.microsoft.com/en-us/windows/win32/api/handleapi/nf-handleapi-sethandleinformation)
and [CloseHandle success/failure](https://learn.microsoft.com/en-us/windows/win32/api/handleapi/nf-handleapi-closehandle).

The narrow correction retains startup handles until successful release, marks
job/process handles closed only after successful native calls, and allows later
Close calls to retry only still-owned handles. The root waiter remains their
sole reaper, with process-handle closure serialized under the existing mutex.
Historical errors remain observable after a successful retry; a failed close
does not become cleanup confirmation. No process-creation ordering, Job limits,
pinning, signals, provider classification or Unix production code changed.

Independent historical comparison reconstructed the pre-extraction Windows,
Unix and other-platform sources from their recorded neutral-name/package
transformations and matched all three original hashes. The Windows comparison
used this audit's captured pre-correction source. These ownership defects were
already present in the preserved runtime; they were not introduced by changing
its package. Current Windows source intentionally differs by the corrections
described here; Unix source remains unchanged.

Existing close-failure fixtures previously closed the handle successfully and
then returned an artificial error. They now simulate actual failure without
release, retaining the exactly-one-successful-close assertions. Permanent audit
regressions cover both startup handle categories, failed kill-on-close fallback,
root-handle retry and the real protected-handle failure. The original source
overlay fails all ownership probes; the corrected source passes them.

### Independent ownership and memory review

| Resource | Owner and release | Inheritance / evidence |
| --- | --- | --- |
| Root process handle | Runtime; single waiter finishes before release; failed release stays owned | Non-inheritable; never rediscovered by PID |
| Primary thread | Startup owner until successful release after exact ResumeThread | Non-inheritable; assignment precedes resume |
| Job Object | Runtime until successful close, including fallback/error paths | Non-inheritable; kill-on-close, no breakaway |
| Parent stdin writer | Runtime-owned native writer; shared interactive writer also owned | Non-inheritable; finite caller Reader remains caller-owned |
| Parent stdout/stderr readers | Runtime; consumers report completion, Process closes | Non-inheritable; independent readers |
| Child stdin/stdout/stderr duplicates | Startup until native copies exist and parent copies close; failure retains cleanup ownership | Exactly three inheritable duplicates in the explicit handle list |
| Base copies of child pipe ends | Startup closes after creation; partial failures close acquired files | Non-inheritable |
| Accounting / limit buffers | Go caller, pinned across native use and callback conversion | Correct 48-byte accounting ABI, information class and returned size checked |
| Attribute-list storage | x/sys v0.47.0 native allocation plus retained typed Go pointers until Delete | Explicit list retained through CreateProcess; KeepAlive is not used instead of accounting-buffer pinning |

The inspected syscall path still creates suspended, assigns the exact process
to its private job, and resumes its retained primary thread. No uncontained
fallback exists. Root waiting precedes and is independent of output EOF.
Membership/accounting tests establish three generations in the owned job;
stack-growth accounting probes reject false zero while one process is active,
then confirm zero after termination. API/query failures and timeouts remain
unconfirmed. CREATE_NEW_PROCESS_GROUP remains set; protection from all console
close/logoff/system-shutdown events is not established.

### Concurrency, I/O and API findings

- Wait publishes one immutable root outcome through a closed completion
  channel; concurrent waiters do not consume each other's result. Cleanup is
  separately published and never replaces root success. Terminate is a request,
  not proof; an explicit delayed-cleanup probe verifies the distinction.
- Lifecycle locks, once guards and rootDone preserve one reaper and prevent
  successful native handles from being closed twice. Failed native releases
  can now be retried; persistent OS failures still report uncertainty and can
  leave resources active. There is no unlimited retry loop inside one call.
- Medium API caveat: Unix cmd.Wait also waits for os/exec's copying goroutine
  for a non-file stdin Reader. A blocked caller Reader can delay root
  observation until released, despite WaitDelay. The controlled probe releases
  it explicitly and verifies the actual exit result afterwards. Windows root
  waiting remains independent, but its copying goroutine also needs the caller
  Reader to cooperate. Future ACP adapters must use InteractiveStdin rather
  than an arbitrary indefinitely blocked Reader. CloseStdin is a no-op for
  finite-source mode; it closes only the owned interactive writer.
- Medium API caveat: Drain deadlines bound its reader waits, not arbitrary Go
  callbacks. closeOwned and truncating execute synchronously and must return
  cooperatively; no context can forcibly terminate an arbitrary callback.
  A controlled blocking-close probe documents this boundary. No production
  callback workaround or goroutine-spawning timeout was added.
- A real Windows full-pipe write was interrupted by pipe Close, with the writer
  observed finishing. Go's installed pipe Close uses CancelIoEx. Stream handles
  support concurrent operations, but one logical consumer per output remains
  a caller contract. Multiple consumers and duplicate ReaderResults are not
  detected. Drain starts no worker goroutines or unbounded queues.
- Unix retains Setpgid and group-targeted SIGKILL. Successful signalling is
  never marked authoritative evidence. Group disappearance, escaped groups,
  zombies and numeric group-identity reuse remain Unix limitations. Other
  platform compatibility builds do not establish process-tree containment.

### Codex regression and live evidence

The adapter, runtime bridge, command/sandbox/approval construction, parser,
native-session mapping and error conversion were unchanged during this audit.
Synthetic regressions continue checking errors.Is/errors.As, cancellation races,
reader EOF versus root exit, exactly one terminal event and persistence.

Codex 0.169.0 was installed and authenticated. The live audit used an empty
temporary Git workspace/database, disabled memory retrieval only in that test
process, and changed no global Codex configuration or credentials. Built CLI
commands submitted tasks and inspected sessions over HTTP. An explicitly opt-in
test hosted the normal CLI Runner serve composition and controlled its shutdown
context; it did not test delivery of a console signal to the server executable.

- Session `ses_07c886558b10593688f9c181f74fcb3c` returned exactly
  `ORCHESTRATOR_13B1_OK`, persisted completed with native thread
  `01a1ee9d-78c1-7813-87a9-5df0706b3d70`, and emitted one process.completed.
  Creation was 2026-11-18T12:24:19.0815398Z and completion
  2026-11-18T12:24:29.798756Z. SSE captured provider turn.started,
  item.completed and turn.completed before terminal completion.
- Session `ses_390d93a05d07b4582bb0dff6b4c2328e` persisted interrupted, with
  acknowledged cancellation and exactly one process.interrupted at
  2026-11-18T12:24:30.4213962Z. Its production cleanup payload reported
  termination_requested, authoritative and confirmed true, windows_job scope,
  and no truncation. This is production accounting evidence, not an additional
  external live Job-count measurement; native probes independently exercise
  the same accounting implementation.
- Both SSE connections ended. Graceful context shutdown returned without error;
  restart inspected/skipped two terminal records and preserved both statuses.
  The workspace Git status remained clean. Historical SSE replay, live crash
  recovery and active execution during console shutdown were not tested here.

### Fresh verification and integrity

Windows NT 10.0.26300.0 amd64, Go 1.27.4:

- `go test -count=1 -timeout 180s ./...` passed after correction.
- `go test -v -count=10 -timeout 180s ./internal/process` passed, including the
  real Job, handle, protected-close, stack-growth and inherited-pipe tests.
- `go test -v -count=10 -timeout 180s ./internal/providers/codex` passed. The
  legacy CIM-based inspection test skipped because access was denied; it is
  not counted as successful containment verification.
- Focused audit regressions passed ten runs; the original-source overlay
  reproductions intentionally failed and their full logs were preserved.
- `go vet ./...` and `git diff --check` passed. Windows race was attempted and
  could not run because CGO_ENABLED=0; no Windows race claim is made.

Native Ubuntu 24.04 / WSL2 kernel 6.6.87.2 amd64, Go 1.26.0:

- `go test -race -count=1 -timeout 240s ./...` passed.
- `go test -race -count=10 -timeout 240s ./internal/process` passed.
- `go test -count=10 -timeout 180s ./internal/providers/codex` passed.
- `go vet ./...` passed. These are actual native executions, not cross-builds.

Fresh process/Codex test compilation also passed for Windows amd64, 386 and
arm64. Only amd64 was executed on Windows; these builds are not additional
runtime evidence.

Only the Windows runtime, its failure fixtures, two new process audit test
files and this document changed. The temporary live test was preserved with
its logs outside Git and removed from ordinary test discovery. Unix production
and pre-existing test hashes/timestamps, ACP, Codex, migrations and unrelated
work remained unchanged. HEAD stayed
`522bef800d4cfbc3671ec61659e105ab67d0a62b`; nothing was staged or committed.
Evidence is local and may expire, under the temporary directory named
`orchestrator-phase13b1-72635a16ebcb40818e223ae6997e4d96`.
