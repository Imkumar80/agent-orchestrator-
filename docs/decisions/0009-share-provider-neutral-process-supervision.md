# 0009. Share provider-neutral process supervision

- Status: Accepted
- Date: 2026-11-18
- Supersedes: None (refines the runtime placement described in ADR 0008)
- Superseded by: None

## Context

Codex owns hardened Windows Job Object and Unix process-group code. Future ACP
adapters need the same OS guarantees. ACP supplies communication, not containment
or process cleanup. Copying the runtime or importing Codex would couple providers
and duplicate correctness-sensitive lifecycle mechanisms.

## Decision

Extract the OS mechanisms into internal/process, preserving the lifecycle policy
of ADR 0008. Codex becomes its first consumer. Adapters retain executable choice,
protocol parsing, startup interpretation, events and provider error mapping. The
session manager retains canonical lifecycle persistence. The supervisor owns
streams, root reaping, containment, bounded cleanup evidence, draining and release.

Keep root outcomes independent of cleanup outcomes. Preserve suspended Windows
startup, assignment before resume, pinned accounting and explicit inheritance;
preserve Unix process groups and their evidence limitations. Expose multi-waiter
root observation and explicit interactive stdin without importing provider types.

## Consequences

One implementation now supplies OS containment across providers. Platform tests
move with it; provider tests retain protocol and outcome assertions. Callers must
consume both output streams, report consumer completion and close owned resources.
No ACP provider, lifecycle schema, composition root or external API changes here.

## Alternatives considered

- Copy runtime per adapter: rejected due to duplicated security and cleanup fixes.
- Import Codex from future adapters: rejected due to provider coupling.
- Replace native Windows startup with os/exec: rejected because it loses assignment
  before execution and the established containment guarantees.

## References

- [ADR 0008](0008-separate-execution-outcomes-from-process-cleanup.md)
- [Supervisor API and lifecycle](../provider-expansion/process-supervisor.md)
- [ACP foundation](../provider-expansion/acp-v1-foundation.md)
