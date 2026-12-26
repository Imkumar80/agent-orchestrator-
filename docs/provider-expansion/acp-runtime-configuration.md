# ACP runtime configuration

Any program that speaks ACP v1 over stdin and stdout can be configured. **Being
accepted by the configuration does not mean it works:** only codex-acp 2.18.0,
claude-agent-acp 0.119.2 and Antigravity CLI 1.6.2 and 1.6.4 (a few small tasks) have been run for real ([results](real-acp.md)).

Set `ORCHESTRATOR_ACP_CONFIG` to one JSON object, or to an array with one object per
provider name, and list the names in `ORCHESTRATOR_ENABLED_PROVIDERS`. The setup
profile accepts the same object as `acp`.

| Field | Default | Meaning |
|---|---|---|
| `name` | Required | Identifies the agent in tasks, commands and the database. Any name works: up to 40 lowercase letters, digits and single dashes, starting with a letter. Capitals and surrounding spaces are corrected; other characters are refused. |
| `display_name` | Empty | Shown next to `name`. It never identifies the agent. |
| `runtime` | Empty | Label for the program behind the name, shown by `doctor` |
| `login` | See below | Whose login the agent uses: `codex`, `claude` or `none` |
| `executable` | Required | Path, or a name on `PATH`. Not a `.cmd` or `.bat` file. |
| `args` | None | Passed exactly as written, without a shell |
| `environment` | None | Added to, or replacing, inherited variables. Do not store secrets here. |
| `directory` | The task's | Absolute folder to launch in. The agent's session always uses the task's folder. |
| `transport` | `stdio` | The only transport implemented |
| `mode`, `model` | The agent's own | Must be offered by the agent, or tasks do not start |
| `thinking_level` | The agent's own | Must be offered by the agent for the selected model, or tasks do not start. Names differ between agents; `low`, `medium` and `high` are common. |
| `permission_policy` | `deny` | `deny` or `allow_edits` ([details](real-acp.md#mode-and-permissions)) |
| `instructions` | None | Text put in front of every task, up to 4000 bytes, for example what `permission_policy` refuses. It costs tokens on every task. |
| `startup_timeout` | `2m` | For launching, connecting and creating the session |
| `shutdown_timeout`, `drain_timeout`, `event_timeout` | `2s`, `2s`, `1s` | For stopping, reading remaining output, and publishing one event |
| `buffer` | `64` | Queued updates, up to 4096 |
| `auth_method_id` | None | Advertised ACP login method to use |
| `load_session_id` | None | Earlier conversation to load, if the agent supports it |

Names must be unique after correction. A name must also be listed in
`ORCHESTRATOR_ENABLED_PROVIDERS`, and an enabled name other than `codex` needs a
definition.

## Login

Agents do not inherit variables whose names look like secrets. `login` makes an
exception for one login: `codex` passes on `CODEX_*` and `OPENAI_*`, and `claude`
passes on `ANTHROPIC_*` and `CLAUDE_*`. `doctor` then checks that login too.

A custom agent gets no login unless you set one, whatever its name or runtime. For
older configurations only, the names `codex` and `claude` still imply their login when
`runtime` is empty, `codex-acp` or `claude-agent-acp`. Set `"login": "none"` to stop that.

To pass on one other secret variable, list it in `ORCHESTRATOR_AGENT_ENV`. That applies
to **all** agents.

## Working example: Codex

This is `configs/codex-acp.example.json` in short. Definitions without `runtime` and
`transport` keep working.

```json
{
  "name": "codex",
  "runtime": "codex-acp",
  "executable": "C:/Program Files/nodejs/node.exe",
  "args": ["C:/tools/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js"],
  "startup_timeout": "60s",
  "model": "gpt-6-luna",
  "mode": "workspace-write"
}
```

## Hypothetical example

**This program does not exist.** It shows the format only.

```json
{
  "name": "example-agent",
  "display_name": "Example Agent",
  "runtime": "example-cli",
  "login": "none",
  "transport": "stdio",
  "executable": "C:/tools/example-agent/example-agent.exe",
  "args": ["serve", "--acp"],
  "environment": {"EXAMPLE_LOG": "off"},
  "permission_policy": "deny"
}
```

```powershell
$env:ORCHESTRATOR_ENABLED_PROVIDERS = "codex,example-agent"
$env:ORCHESTRATOR_ACP_CONFIG = Get-Content -Raw example-agent.json
go run ./cmd/orchestrator serve
# In another terminal:
go run ./cmd/orchestrator run --provider example-agent --description "Fix ..." -- go test ./...
```

Without a known login, `doctor` reports authentication as `unknown`, and the dashboard
lists the agent but does not let you select it until a model test has passed
(`doctor --test-model example-agent`, which may cost money). `run` does not wait for that.

## What an agent supports

`doctor --probe` starts the agent and creates a session without calling a model. It
shows what the agent advertises, and reports an error if the configured `mode`, `model`
or `thinking_level` is not offered. With a `thinking_level`, it selects the configured
`model` first, because the model decides which levels exist. `provider list --json` includes the last probe's result.

| Feature | How it is known |
|---|---|
| Modes, models, thinking levels, loading sessions, other session features | Advertised by the agent |
| Streaming, cancellation, permission requests | Part of ACP v1, but no agent advertises them. Only a real task shows whether they work. An agent that ignores cancellation is terminated. |
| Token usage | Not advertised. If an agent never reports it, tokens stay blank and `run --budget` stops after the first attempt with a warning. |

Session features other than loading are shown but not used by the orchestrator.

## Database upgrade

Custom names need migration 0009, which runs when the server starts. It keeps all
sessions, memories and traces, but older builds cannot open the database afterwards.
Copy the database file first if you may go back.
