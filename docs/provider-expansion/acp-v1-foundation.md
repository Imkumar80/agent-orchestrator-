# ACP v1 client and transport foundation

## Scope and schema pin

`internal/acp` is a provider-neutral ACP **client**. It implements stable
protocol version **1**, not the draft v2 prompt lifecycle. It uses only the Go
standard library and does not register providers, launch processes, publish
orchestrator events, access SQLite, or read credentials.

The reviewed schema is
[`schema/v1/schema.json`](https://github.com/agentclientprotocol/agent-client-protocol/blob/ecd176573e2fe06ec67c4a7b223f71e11825df52/schema/v1/schema.json)
at commit `ecd176573e2fe06ec67c4a7b223f71e11825df52`.
Its downloaded SHA-256 is
`e747a7bec3c02708b70885bf3cccac5c72fa421390dd7e85758fd61e33b1ae21`.
The unstable schema and v2 schema are not implementation inputs. The types
are a hand-written client subset; the package is not a complete generated
schema validator or a claim of universal ACP conformance.

## Architecture

```text
future provider adapter
  ├─ OS supervisor: start/wait/terminate/confirm/reap
  ├─ injected Stream: protocol stdin/stdout only
  └─ acp.Client
       └─ acp.Transport: newline-delimited bidirectional JSON-RPC 2.0
```

`Stream` combines Reader, Writer and Closer. Its Close operation must return
and unblock concurrent Read and Write. An arbitrary non-cancellable reader
does not meet this contract. The adapter owns stderr separately and must not
feed logs into the protocol stream. Exactly one Client should own a Transport.

There is one reader, one serialized writer, one ordered notification worker,
and a bounded request-worker pool. Response correlation never waits for a
notification callback or request handler to finish. An agent-initiated request
can therefore coexist with a pending client prompt or make a nested outgoing
call without stopping response reads.

## Framing, correlation and failure policy

- Each frame is one UTF-8 JSON-RPC object followed by a newline. Blank lines
  are ignored. Batch JSON-RPC is not implemented.
- The default maximum JSON frame is **4 MiB**, excluding its newline; it is
  configurable between 128 bytes and 64 MiB. A bounded `bufio.Reader` framing
  loop replaces Scanner's small default token limit. No stream-wide ReadAll
  is used.
- Outgoing IDs are monotonically increasing strings scoped to the connection.
  Incoming IDs may be strings, signed int64 numbers or null, matching the
  pinned RequestId schema. String and numeric IDs have distinct correlation
  keys. ID exhaustion closes the connection rather than reusing an ID.
- Defaults: 128 pending calls; 64 entries per write/request/notification/
  diagnostic queue; four request workers; 64 typed client updates.
- Writes are serialized and protected by a write mutex. A partial write is
  completed before the next frame. Broken pipes and zero-progress writes fail
  the connection and pending calls.
- Malformed JSON receives `-32700`; invalid envelopes receive `-32600`, both
  with null ID. They also produce diagnostics. The connection can continue
  after a malformed frame, but diagnostic/dispatch/update queue overflow
  closes it with `ErrBackpressure`. Oversized or truncated frames terminate
  the connection. Errors are never converted into successful prompt results.
- Unknown/late response IDs produce `ErrUnknownResponse` diagnostics and do
  not resolve unrelated calls. Unknown notifications are ignored as JSON-RPC
  permits. Unknown incoming request methods receive `-32601`.
- Request handlers are registered through HandleRequest; notification handlers
  through HandleNotification. Payloads and remote error data stay raw JSON.
- Call contexts bound queueing, writing waits and response waits; cancellation
  removes the pending registration. It does not promise that a frame already
  being written was retracted or that remote work stopped. A blocked underlying
  writer is released by closing the Stream. This version does not implement
  automatic `$/cancel_request` propagation.
- Close is idempotent. EOF/Close fail pending calls and cancel callback
  contexts. WaitClosed bounds waiting for the package's workers to exit.
  Application-supplied callbacks must honor context cancellation; Go cannot
  forcibly terminate an arbitrary callback. Diagnostic and update channels
  close only after their senders exit.

The caller must consume Updates and transport Errors. Slow consumers cause
an explicit connection failure rather than silent protocol-data loss.

## Initialization and capability negotiation

Initialize sends protocolVersion 1, caller-supplied implementation name and
version, and an empty clientCapabilities object. Empty capabilities do not
advertise filesystem, terminal, terminal-auth, elicitation or other optional
services. Initialization may be attempted once per Client. A non-v1 response
is rejected and the transport closed; v2 messages are never interpreted as v1.

InitializeResult retains agent information, capabilities, advertised auth
methods and the complete raw response, including unknown extension fields.
The package does not inspect local auth state. Authenticate sends only an
explicitly selected, advertised agent-auth method. Terminal methods and
unknown methods return ErrUnsupported; no login command is executed.

## Session and prompt lifecycle

The baseline implements:

| Surface | Behavior |
| --- | --- |
| initialize | Required before session creation |
| session/new | Absolute cwd and required empty mcpServers list; retains native ID |
| session/load | Only when loadSession is advertised; replay updates can precede its response |
| session/prompt | One pending foreground prompt per session |
| session/cancel | Notification; does not resolve the prompt or confirm OS cleanup |
| session/update | Ordered updates with common fields and complete raw payload |
| session/request_permission | Explicit handler boundary; cancelled outcome by default |

ACP SessionID is independent of any orchestrator domain ID. Session.Info
provides that native ID, cwd, negotiated information and prompt state. There
is no implicit latest-session selection. Multiple native sessions can have
independent foreground prompts.

A v1 prompt remains pending while message/thought chunks, tools, plans,
commands, configuration changes and unknown future updates arrive. The final
response must contain a nonempty stopReason. The five known values are
end_turn, max_tokens, max_turn_requests, refusal and cancelled. Unknown string
values are preserved and are not treated as success. Completed reports true
only for end_turn; it says nothing about task correctness or OS cleanup.
Before a valid Prompt result returns, an internal notification barrier exposes
previously accepted wire updates to the typed update channel. The caller must
still consume that channel. If the barrier cannot drain because the connection
or context ends, Prompt retains the received result/raw stop reason alongside
an error rather than claiming complete delivery.

A session/cancel notification is only cancellation intent. The original
prompt response with cancelled is foreground-turn cancellation evidence.
Transport loss or caller-context cancellation leaves local prompt state
unresolved and blocks another prompt on that Session. Reconnection/adapter
reconciliation is required; this package does not silently retry or restart
work. A prompt error response concludes that RPC; a malformed response does
not establish a valid turn outcome.

Outgoing prompt content initially supports the required text and
resource_link forms. Image/audio/embedded-resource prompts, configured MCP
servers, system-prompt extensions, session resume/fork/list/delete/close,
mode/config changes, filesystem/terminal services and elicitation are not
typed high-level operations in this foundation. Their presence in the schema
does not imply this client implements them.

## Permission safety

Without a PermissionHandler, permission requests return the schema's
`{"outcome":{"outcome":"cancelled"}}` result. Unsupported filesystem and
terminal requests receive method-not-found. Nothing automatically selects an
allow option.

An explicit permission handler receives the raw request and offered options.
Its selected option must actually have been offered. The application must
obtain the user's decision; the protocol package invents no approval policy.
On Cancel, the client cancels pending permission-handler contexts for that
session. A context-cancelled handler result becomes the cancelled outcome,
even if the handler returns an approval. Queued requests for the cancelling
session are also denied. Handlers must cooperate with cancellation.

The audit hardened this boundary: option IDs are snapshotted before the
callback receives its mutable request, and a decision remains cancellation-
sensitive until the single transport writer commits its response. A cancel
already sent cannot be followed by an approval or a stale handler-error reply.
No session lock is held across a stream write. Permission bookkeeping is
released on dispatch or connection failure.

Empty client filesystem/terminal capabilities mean those client-side RPC
services are unavailable. They do not sandbox an agent's own filesystem,
shell or delegation tools. Native tool policy and OS supervision remain
adapter responsibilities. The library does not log frames or credentials;
applications must sanitize untrusted remote errors before publishing them.

## Provider compatibility evidence

No OpenCode or Hermes executable was installed, launched or authenticated for
this phase. No model task was executed. These findings are specification,
official documentation and source evidence, not experimental compatibility.

| Area | OpenCode | Hermes |
| --- | --- | --- |
| Launch | Documented `opencode acp` | Documented `hermes acp`, `hermes-acp`, `python -m acp_adapter`; optional ACP dependency required |
| Transport | Documented ACP v1 NDJSON over stdin/stdout; logs on stderr | Documented stdio JSON-RPC; logs on stderr |
| Version | Documentation explicitly identifies version 1 | Reviewed source returns the Python SDK's PROTOCOL_VERSION; actual numeric negotiation remains a runtime check |
| Sessions | Documented new/load and optional list/resume/fork/close/delete capabilities | Source advertises load, list/resume/fork; in-memory SessionManager plus persisted conversations |
| Auth | Documented opencode-login; agent auth or capability-dependent terminal auth | Documented existing Hermes provider setup and terminal setup method; do not infer OpenCode's auth method |
| Prompt/cancel | Documented pending prompt, streamed updates and cancelled stop reason | Source implements prompt/cancel and cancelled response; cancel requests hard interruption of this turn |
| Permissions/tools | Native permission requests; project config and tools still matter | Curated hermes-acp toolset includes file, terminal, memory, web and delegation features; configured extras can expand it |
| Ownership limit | Documentation says ACP starts a private server and exits on stdin close; that is not OS cleanup confirmation | Source explicitly says background delegations keep running after foreground hard interruption |

OpenCode source reviewed at v2.3.2: [agent dispatch](https://github.com/anomalyco/opencode/blob/v2.3.2/packages/cli/src/acp/agent.ts),
[service](https://github.com/anomalyco/opencode/blob/v2.3.2/packages/cli/src/acp/service.ts).
Hermes source reviewed at
`f7e2898aaefc8f967dbf7345e3999a65672fe60e`:
[server](https://github.com/NousResearch/hermes-agent/blob/f7e2898aaefc8f967dbf7345e3999a65672fe60e/acp_adapter/server.py).
See [OpenCode ACP documentation](https://opencode.ai/docs/cli/acp/)
and [Hermes ACP documentation](https://hermes-agent.nousresearch.com/docs/user-guide/features/acp/).

Optional capabilities must be negotiated on every actual connection. Native
conversation loading is not proof of reconnecting an existing execution.

## Compatibility tests and limitations

The official [acp-tck](https://github.com/agentclientprotocol/acp-tck) tests
**agents**, launching an agent subprocess and acting as its client. Its
current README targets v1 by default (v1-unstable, a superset of stable v1),
with a separate opt-in draft v2 suite. It is experimental, incomplete and not
official certification. It is not a direct conformance kit for this Go client
and was not run. No v2 TCK result is used as v1 evidence.

Tests here use controlled net.Pipe duplex connections, not real agents. They
exercise correlation, concurrent writes, bidirectional/nested requests,
notifications, errors, framing limits, blocked-write cancellation, pending
cleanup, worker shutdown, negotiation, auth selection, load replay, prompt
lifetimes, all stop reasons, unknown variants, permission denial/cancellation
and multiple-session isolation. Pinning a schema and passing these tests do
not establish complete ACP implementation or provider runtime compatibility.

## Future process-supervisor extraction (proposal only)

The existing private Codex processRuntime has the right separation of process
specification, root result, streams, tree termination, cleanup confirmation
and Close. Propose extracting only those OS mechanisms into a small neutral
internal package in a separately approved phase. Both Codex and future ACP
adapters would consume it; neither would import the other's implementation.

Preserve Windows suspended creation, exact primary-thread ownership, job
assignment before resume, no breakaway/fallback, non-inheritable base/parent
handles, exactly three inherited child duplicates, pinned accounting buffers,
authoritative zero-active confirmation and exactly-once handle closure.
Preserve Unix Setpgid, explicit pipe ownership, independent root waiting and
process-group cleanup limitations. Root success, cancellation intent,
foreground ACP stop reason, descendant termination and reader EOF remain
separate observations. Keep cleanup errors independent of execution results.

The extraction must rerun native Windows job/handle/inherited-pipe tests and
native Linux process-group/race regressions before adapter reuse. It is not
performed here. A provider adapter must additionally account for native
background work outside the owned tree; ACP cancelled and stdin EOF alone
cannot establish that cleanup.

## Verification commands

```sh
gofmt -w internal/acp/*.go
go test -count=1 ./internal/acp
go test -count=1 ./...
go vet ./...
git diff --check
go test -race -count=1 ./internal/acp
```

Race execution requires a supported platform/compiler. Provider installation,
real authentication, tool safety, cancellation and OS cleanup verification
remain later opt-in adapter acceptance work.

### Executed results (2026-11-18)

- Native Windows amd64, Go 1.27.4: focused ACP tests, the full `-count=1`
  regression suite and `go vet ./...` passed. Gofmt was applied only to the
  new Go files. Windows race execution was attempted and rejected because
  CGO is disabled; it is not a Windows race pass.
- Native Ubuntu/WSL2 amd64, Go 1.26.0: `go test -race -count=1
  -timeout 120s ./internal/acp` and the full `go test -count=1 -timeout 120s
  ./...` passed, including the final prompt/update barrier correction.
- `git diff --check` passed. Pre-existing files, Codex runtime, migration,
  composition root and root README retained their content and timestamps.
- No official TCK, real OpenCode/Hermes connection, model task or provider
  process-cleanup experiment was run. All new protocol tests use controlled
  in-memory duplex streams; no conformance certification is claimed.

## Phase 13A.3 independent audit

The original snapshot was not accepted unchanged. Deterministic probes
reproduced defects in permission option ownership, cancellation-versus-reply
ordering, exact required JSON member names, prompt-error update ordering,
unknown-update extensibility and the schema's signed-int32 error-code bound.
Corrections were confined to the new ACP package, with permanent regressions
in audit_test.go. Original failing outputs were retained outside the repository.

| Surface | Pinned required request fields | Required response fields / behavior | Capability |
| --- | --- | --- | --- |
| initialize | protocolVersion | protocolVersion must negotiate 1; optional info/capabilities/auth retained | Baseline |
| authenticate | methodId | Response object; invoked only for an explicitly selected advertised agent-auth method | Advertised method |
| session/new | cwd, mcpServers | sessionId; optional modes/configOptions remain opaque | Baseline |
| session/load | sessionId, cwd, mcpServers | Response object; no new sessionId required | loadSession |
| session/prompt | sessionId, prompt | stopReason; updates do not settle the request | Baseline |
| session/cancel | sessionId | Notification, no response or OS cleanup proof | Baseline |
| session/update | sessionId, update | Notification; exact sessionUpdate discriminator; future variants opaque | Baseline |
| session/request_permission | sessionId, toolCall, options | Cancelled outcome or selected originally offered optionId | Baseline client handler |

Known JSON members are decoded by their exact spelling; incorrectly cased
aliases cannot supply missing mandatory fields or override valid members.
Permission options validate the four stable kinds. Incoming error codes must
fit signed int32, while opaque error data is retained. Unsupported optional
operations are not advertised by ClientCapabilities.

The notification fence now applies to successful **and JSON-RPC error** prompt
responses. Proof boundary: the reader queues earlier wire notifications before
correlating a response; one notification worker processes them FIFO; the typed
prompt waits for a fence behind those notifications. A normally returned
result/error therefore does not overtake accepted updates. If transport/context
failure prevents delivery, it remains an observable delivery error and the
prompt becomes unresolved. The adapter still has to consume exposed updates
before publishing its own terminal AgentEvent; this package does not publish
or order domain events on an adapter's behalf.

The audit explicitly tests an uncooperative callback: Close cancels the
connection, bounded WaitClosed returns a context error while that callback is
blocked, and workers finish after the test releases it. This proves the stated
cooperative-callback limitation, not a forced-goroutine-kill guarantee.

Tests are unit/manual-schema and controlled duplex-stream/concurrency tests.
They are not real agent/subprocess integration tests or exhaustive generated
schema validation. Some pre-existing update-variant fixtures test opaque
preservation rather than all mandatory fields of every known variant.

Remaining limits include host-native cwd validation, unresolved prompts
requiring reconnection, and duplicate local Load rejecting an existing native
ID only after the peer RPC has run. Avoid duplicate local loads; a future
reload contract should decide whether to preflight-reject or replace an idle
local session. Per-auth-method raw snapshots are reconstructed when cloning
typed initialization state; the complete original InitializeResult.Raw remains
the authoritative source for unknown authentication metadata.

Acceptance is conditional for the declared baseline and its stream/callback/
consumer contracts. It does not certify all ACP optional surfaces or establish
OpenCode/Hermes runtime compatibility. No process-supervisor extraction,
composition change, provider installation or model task occurred.

Fresh audit verification on Windows (Go 1.27.4, amd64) passed
`go test -count=1 ./internal/acp`, `go test -count=10 ./internal/acp`,
`go test -count=1 -timeout 120s ./...`, and `go vet ./...`.
Native Ubuntu 24.04 under WSL2 (Go 1.26.0, linux/amd64) passed
`go test -race -count=1 -timeout 120s ./internal/acp`,
`go test -race -count=1 -timeout 180s ./...`, and `go vet ./...`.
These were executed, uncached test runs; the Linux runs exercised race
instrumentation. Windows race testing was attempted but could not run because
CGO_ENABLED=0. Formatting and `git diff --check` passed; the audit also checked
untracked ACP files for trailing whitespace. Initial/final file hashes and
timestamps confirm unrelated work, Codex sources and the existing migration
were preserved. Nothing was staged or committed.
