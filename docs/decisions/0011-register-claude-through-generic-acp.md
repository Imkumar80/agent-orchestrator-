# 0011. Register Claude through generic ACP

- Status: Accepted
- Date: 2026-11-18
- Supersedes: None (extends the recognized identifiers used by ADR 0010)
- Superseded by: None

## Context

The requested Claude integration uses the existing generic ACP adapter, but the
domain validator and SQLite sessions CHECK recognize only the previous four
provider names. Binding Claude to another provider's name would misidentify
persisted sessions. A configured executable does not establish authentication.

## Decision

Add the claude identifier to the existing domain catalog and a new versioned
migration extending the provider CHECK. Keep all existing migrations unchanged.
Register Claude only through the existing opt-in ACP configuration. Enforce v1
in the agent environment and use the shared supervisor without new provider code.
Preserve Codex defaults and keep conversation load distinct from execution resume.

## Consequences

The registry, coordinator, provider ports, manager and composition logic need no
Claude branches. Existing databases require migration 0005. That migration copies
all session facts and verifies final foreign keys before resetting SQLite's
temporary deferred table-replacement counter. Corrupt references abort and roll
back rather than bypassing integrity checks. Authentication/model readiness and
real coding/cancellation acceptance require separate runtime evidence.

## Alternatives considered

- Reuse another provider identifier: rejected because identity would be false.
- Remove provider constraints altogether: unnecessary schema/domain redesign.
- Add a Claude-specific adapter: unnecessary for the verified v1 baseline.

## References

- [Generic ACP decision](0010-adapt-acp-foreground-turns-with-contained-subprocesses.md)
- [Shared process supervision](0009-share-provider-neutral-process-supervision.md)
- [Claude integration evidence](../provider-expansion/claude-integration.md)
