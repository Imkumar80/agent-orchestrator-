# 0015: Answer ACP permission requests by policy

- Status: Accepted
- Date: 2026-12-24

## Context

The first runs with a real agent (codex-acp 2.18.0) showed two problems. The agent's
starting mode, which decides what it may do without asking, was not the same in every
folder. And every permission request was answered with the outcome `cancelled`, which
ACP reserves for a cancelled turn.

## Decision

- An ACP definition may name a `mode`. It must be offered by the agent, like `model`.
- `permission_policy` is `deny` by default. `allow_edits` approves one edit at a time
  when all its paths are inside the task's directory and outside `.git`.
- A refusal selects the agent's `reject_once` option. `cancelled` is used for
  cancelled turns, or when the agent offers no way to refuse.
- No setting approves commands, network access or permanent permissions.

## Consequences

- A task that needs more than its policy allows fails, and the error says so.
- The policy relies on the agent's own description of the action. It is consent, not
  a sandbox; isolation remains the agent's job.
- ACP types stay inside the ACP client and adapter. Ports and domain are unchanged.
