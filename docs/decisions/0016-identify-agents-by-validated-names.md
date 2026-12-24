# 0016: Identify agents by validated names

- Status: Accepted
- Date: 2026-12-24

## Context

Only five agent names were valid, in Go and in the database. Any other ACP agent had
to borrow one of them, which mislabelled its sessions. Two of the names also decided
which login variables an agent received.

## Decision

- Any name of up to 40 lowercase letters, digits and single dashes is valid. Input is
  trimmed and lowercased, so a name has one spelling. The registry, not the name,
  decides whether an agent exists.
- Migration 0009 replaces the database's list with a check of the characters.
- `name` identifies, `display_name` is only shown, `runtime` labels the program, and
  `login` selects login variables. Only the older names `codex` and `claude` still
  imply a login.

## Consequences

- A mistyped name is well-formed, so `run` asks the server before creating a worktree.
- Sessions of an agent that is no longer configured stay readable.
- Older builds cannot open an upgraded database.
