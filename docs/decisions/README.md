# Architecture decisions

This directory is the project's architecture decision log. An architecture
decision record (ADR) captures one significant choice, why the project made
it, and the consequences developers should preserve. ADRs explain the
project's design; they do not replace the implementation plan, issue tracker,
or `SKILL.md`, which remains the primary architectural specification.

## Current decisions

| ADR | Decision | Status |
| --- | --- | --- |
| [0001](0001-use-go-as-provider-neutral-control-plane.md) | Use Go as the provider-neutral orchestration control plane | Accepted |
| [0002](0002-persist-session-facts-and-derive-status.md) | Persist session facts and derive display status | Accepted |
| [0003](0003-build-a-local-first-single-daemon-mvp.md) | Build the local-first MVP around one supervised daemon | Accepted |
| [0004](0004-use-optional-deterministic-planning-for-single-task-coordination.md) | Use optional deterministic planning for single-task coordination | Accepted |
| [0005](0005-use-bounded-in-memory-session-event-broadcasting.md) | Use bounded in-memory session event broadcasting | Accepted |
| [0006](0006-keep-the-cli-on-the-http-api.md) | Keep the CLI on the HTTP API | Accepted |
| [0007](0007-use-provider-independent-sqlite-memory.md) | Use provider-independent SQLite memory | Accepted |
| [0008](0008-separate-execution-outcomes-from-process-cleanup.md) | Separate execution outcomes from process cleanup | Accepted |
| [0009](0009-share-provider-neutral-process-supervision.md) | Share provider-neutral process supervision | Accepted |
| [0010](0010-adapt-acp-foreground-turns-with-contained-subprocesses.md) | Adapt ACP foreground turns with contained subprocesses | Accepted |
| [0011](0011-register-claude-through-generic-acp.md) | Register Claude through generic ACP | Accepted |
| [0012](0012-add-confirmed-local-onboarding-and-evidence-based-readiness.md) | Confirm local onboarding and separate readiness evidence | Accepted |
| [0013](0013-allow-codex-over-acp-and-keep-the-built-in-default.md) | Allow Codex over ACP and keep the built-in default | Accepted |
| [0014](0014-harden-ownership-delivery-and-api-access.md) | Harden ownership, delivery and API access | Accepted |
| [0015](0015-answer-acp-permissions-by-policy.md) | Answer ACP permission requests by policy | Accepted |
| [0016](0016-identify-agents-by-validated-names.md) | Identify agents by validated names | Accepted |
| [0017](0017-coordinate-objectives-from-the-cli.md) | Coordinate objectives from the CLI with their own store | Accepted |
| [0018](0018-review-and-project-memory-in-objectives.md) | Review and project memory belong to objectives | Accepted |

## When to write an ADR

Write an ADR when a choice has meaningful consequences for system boundaries,
provider integration, persistence, security, reliability, or future
development and a future contributor would need the rationale. Skip routine,
local implementation details and choices already fully determined by an
existing accepted ADR or project rule.

## Workflow

1. Copy [`template.md`](template.md) to the next numbered filename, using a
   short lowercase, hyphen-separated, present-tense decision phrase.
2. Record the context and relevant alternatives before implementation when
   practical. Mark the record `Proposed` while the choice is still under
   review; use `Accepted` only once the decision has been made.
3. Keep each ADR focused on one decision. Link related ADRs and relevant
   requirements, issues, pull requests, and implementation evidence.
4. Do not silently rewrite an accepted decision's history. If the choice
   changes, add a new ADR that explains the change and marks the prior record
   as `Superseded by ADR NNNN`. A record that no longer applies for other
   reasons can be marked `Deprecated` with an explanation.
5. Update this index when adding or changing an ADR's status. Include the ADR
   number in implementation work when it helps reviewers trace the rationale.

## Statuses

- **Proposed** — being discussed; not an implementation mandate.
- **Accepted** — the project has chosen this direction.
- **Deprecated** — no longer recommended, without a direct replacement.
- **Superseded** — replaced by a later ADR; retain the historical record.

## Numbering

Use the next available four-digit number. Do not reuse numbers, even if an
ADR is later superseded. Keep filenames stable so links remain useful.
