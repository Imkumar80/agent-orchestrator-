# Generic ACP subprocess adapter

This is the record of the original phase. For real-agent results, modes and the
current permission policies, see [real-acp.md](real-acp.md) and ADR 0015.

Phase 13C connects the audited ACP v1 foundation and shared process supervisor
to the existing provider port. No OpenCode or Hermes runtime has been verified
by this phase. Controlled Go subprocesses exercise the protocol without model
accounts, provider installations, or network calls.

## Ownership and startup

`internal/providers/acp` owns initialization, explicit authentication selection,
native conversation identity, foreground prompts, permissions and event mapping.
`internal/acp` owns framing, correlation and notification fences.
`internal/process` exclusively owns OS startup, containment, waiting and cleanup.
The session manager owns canonical identity, durable cancellation intent,
terminal persistence and canonical session events. No shared foundation or
provider-neutral port was changed.

The adapter requires an injected `ports.EventPublisher`. Its constructor checks
configuration and executable resolution; it does not launch or authenticate.
`Start` launches one contained subprocess per canonical session, connects its
stdin/stdout to ACP, drains stderr independently, initializes protocol version 1,
optionally authenticates with an explicitly selected advertised method, and
creates a native session with the task's working directory. The optional launch
directory does not change that native session directory. Windows batch wrappers
are rejected: configure a real executable, or Node with explicit script arguments.
No shell interpolation or installation is performed.

Startup returns only after initialization and session creation succeed and the
initial foreground execution is reserved. `Start` submits the initial task via
the adapter's `Send` path because the existing manager calls Start followed by
Wait. Startup deadlines propagate to process startup and partial failures run
bounded transport/process cleanup. Prompt completion is asynchronous.

Canonical and native IDs are separate. Native IDs are validated and limited to
4096 bytes. Identical native strings on separate subprocess connections are not
the same conversation. Duplicate canonical registrations are rejected. Each
execution owns exactly one process and one foreground turn; concurrent or later
prompts on that execution are rejected. Closed execution metadata remains for
late Wait/Inspect calls; heavy closed protocol/process references are released.
Metadata retention currently grows with the number of sessions in the daemon.

## Prompt, output and terminal ordering

The ACP prompt remains pending while session updates arrive. The foundation's
notification fence runs before prompt resolution. A single adapter worker
consumes accepted updates in order and drains its bounded queue before the
finalizer publishes one provider execution terminal event. Queue exhaustion,
publication failures, malformed messages and drain truncation are observable
failures, not successful completion. An injected publisher must honor context
cancellation; an uncooperative publisher can prevent complete output delivery,
which is reported rather than publishing a terminal event ahead of that worker.

All ACP update variants use the existing `provider.output` event with payload:

```json
{"stream":"stdout","kind":"agent_message_chunk","data":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}
```

Message/thought chunks, tool calls and updates, plans, modes, session information
and unknown variants retain their reported kind and data. The adapter does not
invent message-completion or tool-success events. Tool status remains reported
data. Terminal provider events use existing `process.completed`, `process.failed`
or `process.interrupted` types with safe status, stop reason, root-result and
cleanup-evidence metadata. Canonical session events/persistence remain manager
responsibilities. Session mismatches fail the execution instead of crossing
canonical streams. Events are in-memory and have no replay guarantee.

Buffers default to 64 entries (configurable 1–4096). Event publication defaults
to a one-second deadline. Individual event payloads are bounded to 1 MiB, below
the CLI SSE limit; a larger update is replaced by a `truncated` marker with its
size and beginning. Messages may have up to 8 MiB by default. A full buffer slows
the agent down through its own pipe instead of failing it; only a consumer that
makes no progress at all ends the execution. Lines on stdout that are not JSON
are published as `non_protocol_output`; malformed JSON still fails the execution.
Credential-shaped keys and `_meta` are removed recursively from update data. The one
exception is the command output and exit code that codex-acp puts in the `_meta` of a
`tool_call_update` (`terminal_output_delta` and `terminal_exit`). Output over 128 KiB in
one update keeps its start and end, and is marked `truncated`.
In all agent text, known API key formats and authorization values are replaced by
`[redacted]` before an event is published, also when terminal codes or invisible
characters split them. Codex events are treated the same way. Other assignments, like
`password = ...`, are kept, because agents show source code. A key split across two
events is not recognised. This does not guarantee that model-generated text or command
output contains no secrets.
Prompts, environment values and raw protocol errors are not logged by the adapter.
Errors retain underlying causes for `errors.Is`/`errors.As` but render safe codes.
Stderr is always drained and counted; an optional programmatic diagnostic setting
retains only the last 8192 bytes, excluded from JSON, logs and events by default.

## Permissions and authentication

Default permission policy is deny. Programmatic callback delegation is explicit,
receives canonical identity and a cancellable context, and cannot select an
unoffered option. The foundation snapshots offered IDs and rechecks cancellation
at response dispatch. Unknown permission kinds remain denied. Cancellation closes
the adapter permission context. Callbacks must cooperate with that context.
There is no interactive prompt or auto-approval policy in environment configuration.
Client filesystem and terminal capabilities are not advertised.

Authentication methods are discovered during initialize. An empty AuthMethodID
performs no authentication; a configured ID must be advertised before Authenticate
is called. No credentials are read, printed or automatically selected by the
adapter. An agent may already be authenticated externally or reject session
creation; registration does not establish authentication readiness.

## Cancellation, root result and cleanup

RequestInterrupt records adapter intent after the manager has persisted canonical
intent, cancels permissions and sends session/cancel once. That notification is
not acknowledgment of execution stop or OS cleanup. A configured shutdown deadline
bounds waiting for the prompt. Ignored cancellation escalates through the shared
supervisor, never through duplicated process code.

An `end_turn` response means foreground success and wins a concurrent cancellation.
Root exit alone, including exit code zero, is not ACP task completion. Refusal,
token limits, missing/unknown stop reasons and protocol loss are failures.
Confirmed interruption requires ACP `cancelled`, cancellation intent, observed
root exit and successful supervisor cleanup evidence. Forced termination without
that protocol outcome is reported failed/unconfirmed, not successful interruption.
In particular, cancellation immediately after Start can race prompt dispatch;
the implementation conservatively reports uncertainty if no cancelled response
is obtained. Operators must not interpret accepted cancellation as confirmed stop.

After a valid successful turn, cleanup uncertainty does not overwrite foreground
success; Inspect and Close expose the independent cleanup error. Root observation
is independent of EOF. Finalization closes stdin, waits for root, escalates if
necessary, observes cleanup, closes protocol resources and bounds output drain.
Windows evidence uses Job Object accounting; Unix evidence retains the shared
supervisor's non-authoritative process-group scope. Repeated/concurrent Close and
Interrupt share the finalizer. Caller deadlines bound waits; they do not silently
discard cleanup obligations. No full process-tree guarantee is inferred from ACP.

## Resume and capabilities

Capabilities advertise Streaming, Interruption and MemoryContext only. Interactive
execution, Resume and ToolEvents remain false. Protocol tool updates are retained,
but no richer negotiated tool capability is promised. Memory is bounded upstream
and delivered as a separate untrusted-reference section before the unchanged
user-task section.

Explicit LoadSessionID is available only for a NEW execution when the agent
advertises loadSession. Simultaneous use of the same configured native conversation
in this adapter instance is rejected. Loading conversation history does not resume
an old execution. `Resume` remains unsupported, and recovery never replays work.

## Opt-in application configuration

Codex remains the default. One generic ACP subprocess definition can be supplied
through strict `ORCHESTRATOR_ACP_CONFIG` JSON, with its name also explicitly listed
in `ORCHESTRATOR_ENABLED_PROVIDERS`:

```powershell
$env:ORCHESTRATOR_ENABLED_PROVIDERS = 'codex,opencode'
$env:ORCHESTRATOR_ACP_CONFIG = '{"name":"opencode","executable":"C:/tools/my-acp-agent.exe","args":[],"startup_timeout":"30s","shutdown_timeout":"2s","drain_timeout":"2s","event_timeout":"1s","buffer":64}'
go run ./cmd/server
```

Here `opencode` is an existing reserved provider identifier, not a supplied
OpenCode integration. Existing domain validation and SQLite CHECK constraints
permit only their existing provider names; arbitrary new names require a separate
schema/domain decision. No migration is introduced. The configuration cannot
replace built-in Codex and contains no agent-specific defaults. Other optional
fields are directory, environment overrides, auth_method_id and load_session_id.
Never put secrets in command arguments or diagnostic output.

The existing provider availability API reports registration/executable resolution,
not process launch, initialization, authentication or native-session readiness.
Those later stages are confirmed only by an actual successful session startup.
No new API availability vocabulary is invented in this phase.

## Verification and limits

Tests use the Go test executable as a controlled ACP agent. They exercise actual
contained subprocess startup, protocol streaming, partial failures, authentication
selection, permissions, foreground outcomes, cancellation, descendant-held pipes,
bounded stderr, update loss, independent sessions and concurrent close. Synthetic
cleanup faults supplement real-process tests. Temporary SQLite manager integration
checks durable success/interruption/failure, and an application integration test
uses HTTP task submission through the real composition root.

These tests establish generic behavior, not OpenCode/Hermes runtime compatibility.
There are no live model tasks, provider installs, automatic authentication,
conversation replay, multi-turn interaction, or cross-process native-load leases.
Provider-specific launch flags, authentication, permissions and cancellation must
be verified in later real-provider phases.

### Phase 13C verification evidence

All listed test runs were fresh (`-count` disables test-result caching).

| Environment | Command | Result |
| --- | --- | --- |
| Native Windows amd64, Go 1.27.4 | `go test -count=1 -timeout 180s ./...` | Passed, including controlled ACP processes and HTTP/composition integration |
| Same Windows environment | `go test -count=10 -timeout 180s ./internal/providers/acp` | Passed |
| Same Windows environment | `go vet ./...`, changed-file `gofmt -l`, `git diff --check` | Passed; no formatting output |
| Same Windows environment | `go test -race -count=1 ./internal/providers/acp` | Unavailable: CGO_ENABLED=0; command reported that race requires CGO |
| Native Ubuntu 24.04.5 under WSL2, kernel 6.6.87.2, Go 1.26.0 amd64 | `go test -race -count=1 -timeout 240s ./...` | Passed |
| Same Linux environment | `go test -race -count=10 -timeout 240s ./internal/providers/acp` | Passed |
| Same Linux environment | `go vet ./...` | Passed |
| Windows amd64, 386, arm64 targets | Adapter `go test -c`, plus `go build ./cmd/server ./cmd/orchestrator` | Passed compilation; 386/arm64 were not executed |

Windows build commands emitted nonfatal module stat-cache write-permission
warnings; each returned zero and produced the requested build/test artifact.
Linux verification used an isolated temporary official Go toolchain, because the
previous temporary installation was no longer present. An initial Linux run
exposed a controlled-agent fixture race: its permission reply completed the turn
before cancel arrived. The fixture now waits for both cancellation and permission
reply in that scenario; subsequent complete and repeated race runs passed. No
foundation or process-lifecycle code was changed to conceal that legitimate
completion-wins behavior. No live OpenCode, Hermes or Codex execution occurred.

## Phase 13C.1 independent audit

Verdict: **conditionally accepted after two reproduced high-severity defects
were corrected**. The original snapshot was not accepted unchanged. This verdict
covers the declared one-shot contract, cooperative callbacks and the tested
Windows/Linux environments. It is not OpenCode/Hermes integration acceptance or
exhaustive ACP certification.

### Worktree and provider_test.go investigation

HEAD before/after: `522bef800d4cfbc3671ec61659e105ab67d0a62b`.
The worktree already contained extensive changes and untracked foundations,
supervisor, adapters and migration 0004. They were inventoried before editing.

The earlier output listed `internal/providers/acp/provider_test.go` among files
added by Phase 13C, followed by an empty `Unexpected modifications:` list. This
was an inventory diagnostic, not a Git claim of an unexplained modification.
The preserved Phase 13C `integrity-final.json` lists that file in NewFiles and
has empty UnexpectedModifications and Staged arrays. Git confirms there is no
tracked version of the file. The pre-13C manifest contains no ACP adapter test
file, so no committed pre-implementation tests could have been replaced there.
There is no saved intermediate test source to reconstruct every earlier edit.

The documented permission-cancellation fixture change waits for both the cancel
notification and permission reply before returning cancelled. Its test still
requires context.Canceled and the actual `permission:cancelled:` wire result.
It does not weaken that assertion to accept completion. The separate early-cancel
test deliberately allows failed/unconfirmed or interrupted, but never success;
this is a weaker protocol-delivery guarantee, explicitly documented above.
During this audit provider_test.go retained both its exact hash and timestamp.
No existing assertion was deleted or weakened.

### High: diagnostic cancellation became persisted interruption

Location: `lifecycle.go`, final outcome construction in `Provider.finalize`.
A controlled real ACP subprocess confirms cancellation while an injected output
publisher blocks until its context is cancelled. Bounded adapter drain cancels
that publisher. Its context.Canceled error entered the failed execution's cause
chain. The adapter emitted process.failed, but errors.Is(Wait, context.Canceled)
was true, so the existing manager persisted interrupted. The pre-correction
regression printed `failed=true canceled=true` and `output loss persisted as
interrupted; want failed` against a temporary SQLite database.

Correction: the execution-result boundary reserves context.Canceled identity
for the exact confirmed-interruption result. Other failures preserve diagnostic
errors.Is/errors.As behavior through a narrowly scoped wrapper, while diagnostic
cancellation cannot impersonate the port's lifecycle signal. No manager or port
changes were made. Existing structured JSON-RPC cause tests still pass.
`TestAuditDeliveryCancellationDoesNotConfirmInterruption` permanently verifies
both the waiter identity and persisted failed state.

### High: resource ownership lost after failed release

Location: `lifecycle.go`, finalizer reference release; `provider.go`, Close.
The finalizer cleared its process reference even when supervisor Close returned
an error. Subsequent Close calls returned historical diagnostics without retrying
resource release. This defeated the supervisor's audited failed-handle-close
retry contract. A decorator over an actual controlled subprocess deliberately
refused resource release, then allowed it: the original adapter still never
retried, producing `adapter abandoned process resources after failed Close`.
The test independently releases the real resources even on the failing path.
It is a real-process ownership probe with injected release failure, not a claim
that the operating system spontaneously failed CloseHandle in this audit.

Correction: retain the supervisor reference on release error and serialize later
Close retries after finalization. Clear it only after a successful release;
historical cleanup errors remain observable. The supervisor still performs all
native cleanup. `TestAuditCloseRetainsFailedResourceOwnership` is permanent.
Both new probes passed ten focused runs after correction. Persistent OS release
failure still requires a caller retry and is not falsely reported as clean.

### Medium: opaque JSON integer precision — resolved in Phase 13C.2

Location: `lifecycle.go`, Provider.consume, decoding update.Update into `any`
before credential-key filtering. Standard json.Unmarshal uses float64 for numbers.
A temporary Go overlay made the controlled subprocess emit the integer
9007199254740993 in an unknown variant's opaque data. The actual adapter published
9007199254740992. The independently captured failure includes that changed payload.
No repository fixture or test file was overwritten by the probe.

Impact: opaque numeric metadata is not byte/value-exact, although string session
IDs and the reviewed lifecycle/permission fields are unaffected. This is a
confirmed medium-severity preservation defect, not a demonstrated permission or
containment bypass. Proposed narrow follow-up: decode with json.Decoder.UseNumber
before the existing recursive filtering, and make the overlay's exact-integer
assertion a permanent regression. The Phase 13C.1 audit left this medium finding
open under its correction policy. Phase 13C.2 implements that targeted correction
and verifies the previously failing cases below. Sanitized events still are not
byte-for-byte raw JSON: sensitive-key filtering, whitespace and object ordering
remain intentional transformations.

### Contract, protocol and outcome review

The exact pinned schema was fetched independently from the official repository.
Its SHA-256 matched `e747a7bec3c02708b70885bf3cccac5c72fa421390dd7e85758fd61e33b1ae21`.
The package remains a typed baseline client subset, not a full schema validator.

| Method | Audited behavior |
| --- | --- |
| Name / Capabilities | Stable configured existing domain identifier; streaming/interruption/memory only; no execution resume or interactive execution |
| Start | Validates task/cwd, launches supervisor, initializes v1, selects only explicitly configured advertised auth, creates or capability-gated loads native session, reserves initial prompt |
| Send / Wait | One foreground turn; concurrent Send rejected; Wait observes the shared final result with caller cancellation independent from process cleanup |
| Subscribe | Injected session-scoped broker; subscriber cancellation does not own agent lifetime; no replay |
| RequestInterrupt / Interrupt | Protocol request distinct from confirmed cancelled turn/root/cleanup; blocking Interrupt observes the outcome |
| Resume | Explicit unsupported error; conversation load never claims execution recovery |
| Close | Shares finalizer, reports cleanup uncertainty, now retains failed-release ownership for retry |

| ACP surface | Pinned request/response contract used |
| --- | --- |
| initialize | protocolVersion=1, clientInfo, empty clientCapabilities; version mismatch fails |
| authenticate | Explicit advertised agent methodId; object response; no terminal auth launch |
| session/new | Absolute cwd, required empty mcpServers; nonempty native sessionId response |
| session/load | Native sessionId, cwd, mcpServers; loadSession capability; response need not contain sessionId |
| session/prompt | Native sessionId and text content blocks; pending until final stopReason response |
| session/cancel | Native-session notification, not a request acknowledgment or process exit proof |
| session/update | Exact sessionId/update envelope, sessionUpdate discriminator, unknown variants retained |
| session/request_permission | sessionId/toolCall/options; cancelled or originally offered optionId selection |

The five v1 stop reasons match the pin. Only end_turn is foreground success;
unknown reasons remain in snapshots/events and fail. A failed process without
a valid foreground result fails. A bare successful root exit also does not prove
a task completed. Under ADR 0010, foreground end_turn wins a cancellation race;
a cancelled turn followed by the long-lived server exiting zero is interruption,
not successful task completion. Interpreting every server exit zero as completion
would contradict ACP foreground semantics. Cleanup failure remains independent
of successful foreground execution. No v2 asynchronous prompt receipt is used.

Startup failure tests cover missing executable/directory, broken stdin, malformed
initialization/JSON, wrong version, deadline/caller cancellation, early root exit,
missing native identity, auth-required/unadvertised auth, and new/load errors.
The code terminates/reaps owned processes and bounds transport/reader finalization.
Failed/finished canonical registrations are retained as diagnostic tombstones;
their IDs cannot be reused. This avoids stale-reference reuse but the metadata
cache has no eviction policy. Full allocation-failure injection at every Go
constructor boundary and exhaustive goroutine-count accounting are not claimed.

### Ordering, translation and permissions

The foundation reader enqueues earlier wire updates before response correlation.
Its serial notification fence precedes return of both success and RPC-error
prompt responses. The adapter separately drains exposed updates before terminal
publication. Existing fence tests deliberately block notification handlers;
permission cancellation tests block callbacks; the new persisted-outcome probe
blocks adapter publication until the bounded drain cancels it. Overflow remains
visible. No unbounded output queue was found.

| ACP update | Existing event | Preserved information |
| --- | --- | --- |
| Agent message chunk | provider.output | Kind, text/content and native update fields |
| Message completion | No invented completion event | Only actual reported updates; turn end is the final prompt response |
| Agent thought chunk | provider.output | Kind and reported content |
| Tool call / update | provider.output | Native tool ID, progress/status/content; no invented success |
| Permission request | provider.output | Request kind and option count; raw commands/options excluded |
| Plan / mode / session info | provider.output | Reported kind and update data |
| Unknown variant | provider.output | Unknown discriminator and data after documented key filtering |
| Foreground terminal result | process.completed/failed/interrupted | Canonical envelope plus stop reason and separate root/cleanup facts |

Default permissions deny. Offered IDs are snapshotted in the foundation before
callbacks; forged IDs and mutation are rejected. A dispatch-time check prevents
late approval after cancellation. Unknown option kinds cannot reach the approval
callback. Missing/erroring callbacks cannot approve. Filesystem/terminal services
are not advertised. User callbacks and injected publishers must cooperate with
context cancellation: bounded waiting is not forced termination of Go callbacks.
No process sandbox equivalence is inferred from ACP permission denial. Generated
text cannot be guaranteed secret-free by filtering keys and known formats.

Canonical/native/process identity remain separate. A known canonical ID plus a
different nonempty native ID is rejected. Native strings can repeat on independent
processes; no mapping crosses those connections. Close/Interrupt/Wait share guarded
state. Failed canonical attempts cannot be silently reused. Explicit native load
is guarded only inside this adapter instance, not across external clients/daemons.
Recovery sees Resume=false and never automatically replays an ACP task.

### Process, composition and concrete-provider limits

The adapter contains no native process starter, signals, Job APIs, SQLite access
or orchestrator lifecycle writes. Stdout/stdin belong to protocol transport;
stderr is independently drained and bounded opt-in diagnostics remain private.
The supervisor's independent root wait handles descendant-held pipes. Windows
membership, inheritance and stack-growth accounting probes executed again: three
generations were in the Job, retained handles were non-inheritable, the live
accounting probe saw one process and refused cleanup confirmation, and after
termination the kernel count was zero and confirmation true.

Config parsing is opt-in and strict; unknown names/fields, disabled bindings,
replacement of built-in Codex and invalid timeouts fail. Codex remains the default.
The HTTP availability model still means registered/executable-resolved, not
authenticated or initialized. No CLI/HTTP/schema/migration changes were needed.

Current [OpenCode documentation](https://opencode.ai/docs/cli/acp/) describes v1
stdio, native session loading and cancelled stop reasons, aligning with the
baseline. Its authentication and project tool/config behavior still need actual
runtime verification. Unsupported optional requests receive method-not-found;
unknown update payloads are retained subject to filtering and size bounds.

Current [Hermes documentation](https://hermes-agent.nousresearch.com/docs/user-guide/features/acp/)
describes stdio, an optional ACP installation extra, and gateway-backed execution.
Containing a viewer/frontend process cannot establish cleanup of an independently
owned gateway or background delegation. A future Hermes integration must verify
that ownership/cancellation boundary separately. This adapter is not evidence
that either real provider is safe or operational.

### Live Codex regression and fresh verification

Codex CLI 0.169.0 reported authenticated via its supported status command. An
external opt-in Go overlay hosted normal CLI Runner serve composition; a freshly
built CLI submitted tasks over loopback HTTP. Workspace/database were isolated,
memory disabled for those test processes, and global config/credentials unchanged.

- `ses_9171b23878508a6254c81afac07b2246` returned exactly
  `ORCHESTRATOR_13C1_OK`, persisted completed and emitted one process.completed.
  Native thread: `01a1eeec-6370-7dc2-bd38-f3aa755108fc`. Creation/completion:
  `2026-11-18T13:50:30.9139351Z` / `2026-11-18T13:50:39.2973667Z`.
- `ses_61813a44778f0cd5c5936b3c9b68f0c0` persisted interrupted with acknowledged
  cancellation and one process.interrupted. Its production cleanup payload
  reported authoritative confirmed windows_job evidence. This was not a second
  external measurement of that live job; native accounting probes independently
  exercise the same implementation.
- SSE ended, context-based graceful shutdown succeeded, and restart preserved
  both terminal records. Console-signal shutdown and real crash recovery were
  not retested. No OpenCode/Hermes process was executed.

Fresh final checks after both corrections:

| Environment | Exact command | Result |
| --- | --- | --- |
| Windows NT 10.0.26300.0 amd64, Go 1.27.4 | `go test -count=1 -timeout 180s ./...` | Passed |
| Same Windows environment | `go test -count=10 -timeout 180s ./internal/providers/acp ./internal/acp ./internal/process` | Passed |
| Same Windows environment | `go vet ./...` | Passed |
| Same Windows environment | Changed-source `gofmt -l`, `git diff --check` | Passed |
| Same Windows environment | `go test -race -count=1 ./internal/providers/acp` | Did not execute: CGO_ENABLED=0 |
| Ubuntu 24.04.5 / WSL2 kernel 6.6.87.2 amd64, Go 1.26.0 | `go test -race -count=1 -timeout 240s ./...` | Passed |
| Same native Linux environment | `go test -race -count=10 -timeout 240s ./internal/providers/acp ./internal/acp ./internal/process` | Passed |
| Same native Linux environment | `go vet ./...` | Passed |

These are uncached executions. ACP duplex/schema tests are controlled tests;
adapter processes are synthetic agents; new cleanup failure is injected over a
real process; the two explicitly opt-in Codex tasks are live integration. Native
Job tests are real OS process tests. The pre-existing CIM-based Codex descendant
inspection test can skip when host inspection is denied; it is not substituted
for the actual Job membership/accounting evidence. No new cross-build evidence
or universal Windows-host guarantee is claimed by this audit.

Only provider.go, lifecycle.go, the new adapter audit_test.go and this document
changed during this audit. Original provider_test.go, ACP/process foundations,
Codex, composition/configuration, migrations and unrelated changes were preserved.
No pre-existing file was removed. Nothing was staged or committed. Temporary
schema, reproductions and live harness/logs are outside the repository in the
directory referenced by `%TEMP%/orchestrator-phase13c1-current.txt`; they may expire.

## Phase 13C.2: exact opaque JSON numbers

The production change is confined to `Provider.consume`: use a json.Decoder with
UseNumber when decoding the opaque update for recursive filtering. Numbers stay
as json.Number lexemes throughout sanitize and encoding/json serialization; the
adapter never converts them to float64 or performs arithmetic on them. A direct
RawMessage passthrough was rejected because it would bypass existing recursive
sensitive-key filtering. No protocol types, capabilities or lifecycle rules change.

The complete path is:

1. Transport receives bounded JSONL and retains params as json.RawMessage.
2. The ACP client validates the typed session envelope/discriminator and retains
   Update as json.RawMessage, copying Raw separately. Known fields remain typed.
3. The adapter decodes only Update with UseNumber, filters its tree, and places
   it under provider.output's data field.
4. json.Marshal encodes json.Number as numeric JSON using its original lexeme.
5. AgentEvent.Payload remains json.RawMessage through event/broker copies and
   subsequent event serialization. A consumer must also choose an exact numeric
   representation; decoding arbitrary JSON into float64 downstream can still lose
   precision and is outside this adapter correction.

### Precision-sensitive path inventory

| Location | Classification | Action |
| --- | --- | --- |
| lifecycle.go, consume's opaque update decoding | Opaque protocol values, previously float64 | UseNumber applied here only |
| lifecycle.go, sanitize | Recursive opaque map/array transformation | json.Number leaves are returned unchanged; key filtering retained |
| lifecycle.go, terminal metadata maps | Internally generated ints, bools and strings | No change |
| provider.go, permission metadata map | Generated kind string and option count int | No change |
| provider.go, Inspect capability clone | Typed capabilities with bool fields and RawMessage extensions | No change |
| ACP foundation envelope/update/content/error data | Typed fields plus RawMessage storage/copies | No change; no foundation edit |
| Test JSON maps/decoders | Controlled agents and assertions | New fixture uses RawMessage; exact assertions use json.Number |

No other demonstrated opaque-number conversion exists in the adapter production
paths. Generic transport Call can decode into a caller-supplied target, but this
typed ACP client uses raw/typed targets at that boundary; no transport redesign
is needed.

### Permanent regression and round-trip evidence

`TestOpaqueNumbersSurviveProviderEventRoundTrip` runs real controlled subprocesses
through initialization, native session creation, prompt/update handling and the
injected provider-neutral publisher. It checks both future_variant and tool_call
opaque data, then serializes and decodes the entire AgentEvent. Independent
json.Number tree comparisons check exact numeric lexemes and JSON value types
before and after serialization, rather than just successful parsing.

Cases cover 9007199254740993, 9007199254740995, negative large integers, int64 and
uint64 maxima, a 40-digit integer, ordinary/high-precision decimals, positive and
negative exponents (including uppercase E, explicit + and trailing mantissa
zeros), negative zero, and 1e10000/-1e-10000 beyond float64 range. Nested objects,
arrays, objects inside arrays, arrays inside objects, nulls, booleans and numeric-
looking strings are included. UseNumber imposes no int64/uint64 numeric range;
existing frame/event-size bounds remain the relevant input limits.

Before correction, the permanent regression reproduced the original rounding,
decimal/exponent changes, and float-range rejection. After correction every case
passed. Protocol version remains an int, loadSession a bool, and native/tool IDs
and tool status remain strings. Existing exact-field-name, malformed-field,
permission, cancellation and ordering regressions continue exercising unchanged
typed protocol validation. No exhaustive JSON schema certification is claimed.

### Phase 13C.2 fresh verification

| Environment | Exact command | Result |
| --- | --- | --- |
| Windows NT 10.0.26300.0 amd64, Go 1.27.4 | `go test -v -count=1 -timeout 30s ./internal/providers/acp -run '^TestOpaqueNumbersSurviveProviderEventRoundTrip$'` | Failed before correction; all four cases passed after correction |
| Same Windows environment | `go test -count=1 -timeout 180s ./internal/providers/acp` | Passed |
| Same Windows environment | `go test -count=10 -timeout 180s ./internal/providers/acp` | Passed |
| Same Windows environment | `go test -count=1 -timeout 180s ./...` | Passed |
| Same Windows environment | `go vet ./...` | Passed |
| Same Windows environment | Changed-Go-file `gofmt -l`, `git diff --check` | Passed, no formatting output |
| Ubuntu 24.04.5 / WSL2 kernel 6.6.87.2 amd64, Go 1.26.0 | `go test -race -count=1 -timeout 180s ./internal/providers/acp` | Passed |
| Same native Linux environment | `go test -race -count=10 -timeout 240s ./internal/providers/acp` | Passed |
| Same native Linux environment | `go test -race -count=1 -timeout 240s ./...` | Passed |
| Same native Linux environment | `go vet ./...` | Passed |

All test results above are fresh executions, not cached results or cross-builds.
Controlled ACP subprocesses require no installed agent, credentials or model.
No live Codex, OpenCode or Hermes task was run in this targeted phase.

Only lifecycle.go, the test-agent fixture, the new numbers_test.go and this
document changed. Existing audit_test.go, provider.go, ACP/process foundations,
Codex, configuration/composition, migrations and unrelated files retain their
pre-phase contents and timestamps. HEAD remains
`522bef800d4cfbc3671ec61659e105ab67d0a62b`; nothing was staged or committed.
Evidence/manifests are outside the repository at the directory referenced by
`%TEMP%/orchestrator-phase13c2-current.txt` and may expire.
