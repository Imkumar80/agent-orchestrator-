# Using a real ACP agent

All settings are described in [acp-runtime-configuration.md](acp-runtime-configuration.md).

Tested on 2026-12-24, on Windows 11 with Node 22.13.1: `@agentclientprotocol/codex-acp`
2.18.0, logged in through the Codex CLI, with the model `gpt-6-luna`.
Claude was tested on the same day; see [Claude](#claude). No other ACP agent has been
run with this project.

## Set up

1. Install the bridge in a folder of its own:

   ```powershell
   npm install --prefix C:/tools/codex-acp --ignore-scripts @agentclientprotocol/codex-acp@2.18.0
   ```

2. Log in once with `codex login`.
3. Copy `configs/codex-acp.example.json`, correct its paths, and set `model` to one
   that your account can use.
4. Start the server with it. Codex uses the ACP bridge while this variable is set,
   and the built-in adapter otherwise.

   ```powershell
   $env:ORCHESTRATOR_ACP_CONFIG = Get-Content -Raw my-codex-acp.json
   go run ./cmd/orchestrator serve
   ```

5. In another terminal, check the connection, which does not call a model, then
   run a task:

   ```powershell
   go run ./cmd/orchestrator doctor --probe
   go run ./cmd/orchestrator run --description "Fix ..." -- go test ./...
   go run ./cmd/orchestrator accept TASK_ID
   ```

## Mode and permissions

`mode` selects one of the modes the agent advertises. The task fails to start if the
agent does not offer it. Set it: without it, codex-acp started in `agent` mode in one
folder and in `read-only` in another.

| codex-acp mode | The agent's description |
|---|---|
| `read-only` | Asks before editing files or using the network |
| `workspace-write` | Edits the workspace; asks before going outside it or using the network |
| `agent` | Asks only for actions it considers potentially unsafe |
| `agent-full-access` | Not recommended here |

`permission_policy` answers the agent's questions. Nobody is asked interactively.

| Policy | Answer |
|---|---|
| `deny` (default) | Refuses everything |
| `allow_edits` | Approves single file edits when every named path is inside the task's directory and outside `.git`. Refuses the rest, including commands. Never picks "always allow". |

A policy is not a sandbox. It trusts the agent's description of the action, and it
only sees what the agent asks about. The agent's own mode decides what it asks.
Each decision is published as a `permission_request` event with the tool's kind but
not its command.

## What was verified

| Behaviour | Real codex-acp | Fake agent |
|---|---|---|
| Handshake, session, model and mode selection, `doctor --probe` | Yes | Yes |
| Streaming, token usage, completion | Yes | Yes |
| Task passes its tests and is accepted | Yes | Yes |
| Tests fail: NOT PASSED, and `accept` refuses | Yes | Yes |
| Cancel during a reply, and during a running command (its process ended) | Yes | Yes |
| `allow_edits` refuses a command; the session fails and says why | Yes | Yes |
| `allow_edits` approves an edit inside the worktree | Yes | Yes |
| `allow_edits` refuses edits to outside paths and `.git` | No | Yes |
| `session/set_mode`, for agents without configuration options | No | Yes |
| Loading an earlier session; crashes; malformed messages | No | Yes |
| Linux | No | Yes |

## Claude

Claude Code does not speak ACP itself. The official adapter does:
`@agentclientprotocol/claude-agent-acp`. Tested with version 0.119.2, Claude Code
2.1.358, a Claude subscription login and the model `haiku`.

```powershell
npm install --prefix C:/tools/claude-agent-acp --save-exact --ignore-scripts --omit=optional @agentclientprotocol/claude-agent-acp@0.119.2
claude auth login
```

`--omit=optional` skips a second copy of Claude Code, so `CLAUDE_CODE_EXECUTABLE` must
name your installed one, version 2.1.327 or newer. Copy `configs/claude-acp.example.json`,
correct its paths, then:

```powershell
$env:ORCHESTRATOR_ENABLED_PROVIDERS = "codex,claude"
$env:ORCHESTRATOR_ACP_CONFIG = Get-Content -Raw my-claude-acp.json
go run ./cmd/orchestrator serve
# In another terminal:
go run ./cmd/orchestrator run --provider claude --description "Fix ..." -- go test ./...
```

**Always set `mode`.** The adapter started in `auto`, where Claude approves actions
itself: with `permission_policy` set to `deny`, it ran a shell command without asking.
In `default` it asked before edits and before commands that change something. It ran
read-only commands without asking. The adapter also offers `bypassPermissions`; do not use it here.

| Behaviour | codex-acp 2.18.0 | claude-agent-acp 0.119.2 |
|---|---|---|
| Handshake | ACP v1 | ACP v1 |
| Mode when none is set | Varies by folder | `auto` |
| Modes | `read-only`, `workspace-write`, `agent`, `agent-full-access` | `default`, `acceptEdits`, `plan`, `auto`, `bypassPermissions` |
| Model selection | Yes | Yes |
| Streaming | Yes | Yes |
| After a refused command | Ends the turn; the session fails | Carries on; the session can still complete |
| Cancel during a reply or a command | Yes, processes ended | Yes, processes ended |
| Tokens | At the end of a turn | At the end of a turn |
| Tokens of a cancelled turn | Not always reported | Reported when a command was cancelled, not during a reply |
| Sandbox of its own | Yes | Not seen; do not assume one on Windows |

Also verified with Claude: accepted, failed and refused tasks; killing the server during
a command (its processes ended, and the session was `interrupted` after the restart);
and that with both adapters configured, each received only its own login variables.
Not verified: retries, loading an earlier session, large tasks, and Linux.

## Limits

- The agent reports tokens at the end of a turn. `--budget` therefore stops ACP runs
  only between attempts, and a cancelled turn may report no usage.
- ACP Codex does not get the Go build cache that the built-in adapter sets up, so
  `go test` inside its sandbox may fail or rebuild everything.
- The client offers no file-system, terminal, MCP or elicitation methods.

## Troubleshooting

| Message | What to do |
|---|---|
| `the agent does not offer the requested model` or `mode` | Use a value that the agent and your account offer |
| `... permission request(s) ... were not granted` or `were refused by policy` | Use a mode that fits the task, or `allow_edits` |
| The model is not supported with your account | Set `model`; the bridge otherwise uses your Codex default |
| A `.cmd` or `.bat` executable is rejected | Use `node.exe` with the script's path in `args` |

## Repeat the real test

This uses your account. It makes a temporary repository and database, and covers a
failed, a cancelled and an accepted task. It is skipped when the variable is not set.

```powershell
$env:ORCH_REAL_ACP = Get-Content -Raw my-codex-acp.json
go test -count=1 -v -timeout 8m -run TestRealACPAgent ./internal/cli
```
