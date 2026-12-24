# 0013. Allow Codex over ACP and keep the built-in default

- Status: Accepted
- Date: 2026-12-24
- Supersedes: None
- Superseded by: None

## Context

Configuration rejected an ACP definition for Codex, so Codex could only run
through its own adapter while every other agent used the generic ACP adapter.
Token usage and model choice also need to work for every agent, not only Codex.

## Decision

Use the generic ACP adapter for Codex when an ACP definition named `codex` is
configured; otherwise use the built-in adapter. The ACP adapter reports usage
from the prompt response and selects a configured model before the first prompt.

A requested model that the agent does not offer, or does not switch to, fails the
start. Running on a different model would silently change cost.

ACP usage is an unstable extension. Agents differ on whether `inputTokens`
includes cached tokens, so input is derived as `totalTokens - outputTokens`.
Missing or inconsistent usage is recorded as unreported, never as zero.

## Consequences

Existing Codex setups are unchanged. Codex over ACP needs a separately installed
bridge and has only been tested against a controlled fake agent, not a real one.
The configured model applies to every task run by that provider.

## Alternatives considered

- Replace the built-in adapter: rejected until the bridge passes a real task.
- Trust `inputTokens` directly: rejected because current Codex and Claude bridges
  exclude cached tokens from it, contrary to the newer schema text.
