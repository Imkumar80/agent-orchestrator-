# 0018. Review and project memory belong to objectives

- Status: Accepted
- Date: 2026-12-30
- Supersedes: None (extends 0017)
- Superseded by: None

## Context

Verified work still had real bugs that the agents' own tests did not cover. Each
objective also started without knowing what earlier ones in the same repository
had learned. The server's memories have no project scope, are not versioned, and
live in a database that older builds cannot open once it is upgraded.

## Decision

- **Review is a step of the coordinator,** after the final test and before the
  person's decision. It is off by default, uses the same provider-neutral call as
  tasks, and never decides anything: work stays verified whatever a review says.
- **The reviewer works in its own clone** without a remote, which is thrown away.
  Only its answer file is used. This also holds for agents without a sandbox of
  their own, as far as Git is concerned.
- **Findings are checked by code.** Without a quote that is in the reviewed
  commit, a finding is a concern, not a defect.
- **Answers are saved while the reviewer works,** and kept if it is stopped. Such a
  review is inconclusive or unknown, never passed.
- **The fixed instructions name no kind of bug to look for.** An earlier version did,
  which would have made it look better than it is. A test compares them with a copy.
- **A review stops before a request that would not fit the budget.** The adapter
  estimates tokens from ACP `usage_update` notifications until the agent reports its
  total, and marks them as estimated. The updates name no request, so it uses their
  order. `run --budget` and the dashboard use the same numbers.
- **Fixes need a person,** and are ordinary tasks with ordinary tests.
- **Project memory is in `objectives.db`** (version 2 of that file), next to the
  objectives it comes from. History is read from the saved objectives, not copied.
- **Agents propose, people decide.** A proposal must quote its source.
- **One function builds every context.** Rules are limited when they are added,
  so none is dropped later. If they cannot be read, no agent starts.

## Consequences

- The server's database and API are unchanged. Older builds refuse an upgraded
  `objectives.db`.
- There are two places with memories: the server's, for all tasks, and the
  project's, for objectives. `run` does not use project memory.
- Reviews and project memory are not in the HTTP API or the dashboard, because
  objectives are not.

## Alternatives considered

- **Add a project scope to the server's `memories` table:** it needs a migration
  of every user's main database, and the coordinator would depend on the server
  for its own history.
- **Let the reviewer block `accept`:** a model would then overrule the person.
- **Run the reviewer in a Git worktree:** worktrees share branches with the
  repository, so a reviewer could move them.
- **Search with embeddings:** needs a model or a new dependency, and nothing
  shows yet that word matching is not enough.
