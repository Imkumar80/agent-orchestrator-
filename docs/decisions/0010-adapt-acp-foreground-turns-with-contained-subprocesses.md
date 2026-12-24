# ADR 0010: Adapt ACP foreground turns with contained subprocesses

Status: Accepted

## Context

ACP v1 communication and shared process ownership are implemented separately.
The existing session manager starts one task and waits for its execution outcome.
ACP agents may remain alive after a foreground turn, so process exit cannot stand
in for prompt completion. Existing domain/SQLite provider identifiers are closed.

## Decision

Use one generic ACP subprocess per canonical task session. The adapter composes
the existing protocol client and shared supervisor, initializes before returning
startup acceptance, and automatically submits the original initial task. Drain
accepted updates before publishing the provider terminal result. Require explicit
permission delegation and authentication selection; default permissions to denial.

Treat end_turn as foreground success and cancelled plus intent and cleanup
evidence as interruption. Keep prompt, root and cleanup outcomes independent.
Forced cleanup without protocol confirmation remains unconfirmed/failure. Native
conversation loading is explicit and does not advertise execution resume.

Application configuration may explicitly bind an existing otherwise-disabled
provider slot to a generic ACP executable. Do not introduce arbitrary provider IDs
or migrations, replace Codex, enable agents by default, or imply that a reserved
name proves real-provider compatibility.

## Consequences

The manager and shared port remain unchanged. One-shot ownership is simple but
does not support interactive subsequent turns or shared multi-session processes.
Registration only proves executable resolution; per-session initialization and
authentication can still fail. Each concrete agent requires separate runtime
verification. See [adapter documentation](../provider-expansion/acp-provider-adapter.md),
[ADR 0008](0008-separate-execution-outcomes-from-process-cleanup.md) and
[ADR 0009](0009-share-provider-neutral-process-supervision.md).
