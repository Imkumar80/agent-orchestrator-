# ACP runtime configuration

Any program that speaks ACP v1 over stdin and stdout can be configured. **Being
accepted by the configuration does not mean it works:** only codex-acp 2.18.0 has
been run for real ([results](real-acp.md)).

Set `ORCHESTRATOR_ACP_CONFIG` to one JSON object, or to an array with one object per
provider name, and list the names in `ORCHESTRATOR_ENABLED_PROVIDERS`. The setup
profile accepts the same object as `acp`.

| Field | Default | Meaning |
|---|---|---|
| `name` | Required | Provider name used by tasks: `codex`, `claude`, `opencode`, `hermes` or `openclaw`. The database accepts no others. |
| `runtime` | Empty | Which program this really is. Set it when the program is not the one `name` suggests; see below. |
| `executable` | Required | Path, or a name on `PATH`. Not a `.cmd` or `.bat` file. |
| `args` | None | Passed exactly as written, without a shell |
| `environment` | None | Added to, or replacing, inherited variables. Do not store secrets here. |
| `directory` | The task's | Absolute folder to launch in. The agent's session always uses the task's folder. |
| `transport` | `stdio` | The only transport implemented |
| `mode`, `model` | The agent's own | Must be offered by the agent, or tasks do not start |
| `permission_policy` | `deny` | `deny` or `allow_edits` ([details](real-acp.md#mode-and-permissions)) |
| `startup_timeout` | `2m` | For launching, connecting and creating the session |
| `shutdown_timeout`, `drain_timeout`, `event_timeout` | `2s`, `2s`, `1s` | For stopping, reading remaining output, and publishing one event |
| `buffer` | `64` | Queued updates, up to 4096 |
| `auth_method_id` | None | Advertised ACP login method to use |
| `load_session_id` | None | Earlier conversation to load, if the agent supports it |

## Runtime and login

Agents named `codex` or `claude` may see secret-looking variables of that login, such
as `OPENAI_API_KEY`. When `runtime` names a program other than `codex-acp` or
`claude-agent-acp`, it does not get them, and `doctor` does not check that login. An
empty `runtime` means the program is what `name` says.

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

**This program does not exist.** It shows the format only. It borrows the unused name
`hermes`, so tasks select it with `--provider hermes`.

```json
{
  "name": "hermes",
  "runtime": "example-agent",
  "transport": "stdio",
  "executable": "C:/tools/example-agent/example-agent.exe",
  "args": ["serve", "--acp"],
  "environment": {"EXAMPLE_LOG": "off"},
  "permission_policy": "deny"
}
```

## What an agent supports

`doctor --probe` starts the agent and creates a session without calling a model. It
shows what the agent advertises, and reports an error if the configured `mode` or
`model` is not offered. `provider list --json` includes the last probe's result.

| Feature | How it is known |
|---|---|
| Modes, models, loading sessions, other session features | Advertised by the agent |
| Streaming, cancellation, permission requests | Part of ACP v1, but no agent advertises them. Only a real task shows whether they work. An agent that ignores cancellation is terminated. |
| Token usage | Not advertised. If an agent never reports it, tokens stay blank and `run --budget` stops after the first attempt with a warning. |

Session features other than loading are shown but not used by the orchestrator.
