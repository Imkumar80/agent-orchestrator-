# Using a real ACP agent

All settings are described in [acp-runtime-configuration.md](acp-runtime-configuration.md).

Tested on 2026-12-24, on Windows 11 with Node 22.13.1: `@agentclientprotocol/codex-acp`
2.18.0, logged in through the Codex CLI, with the model `gpt-6-luna`.
Claude was tested on the same day; see [Claude](#claude). Google Antigravity has run a few
small tasks; see [Antigravity](#antigravity). No other ACP agent has been run with this
project.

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

### Codex in `read-only` mode

In this mode Codex may change a file with a shell command instead of its patch tool.
`allow_edits` approves the patch tool's edit requests inside the worktree, but refuses
commands. Observed with codex-acp 2.18.0 and `gpt-6-luna`:

| Runs in `read-only` | How Codex edited | Result |
|---|---|---|
| One solo, one beside Antigravity and Claude | Shell command, its own choice | Refused; the turn ended |
| One solo | Shell command, as the task asked | Refused; the turn ended |
| One solo | Patch tool, as the task asked | Approved; the tests passed |

- **Why a refusal ended the turn:** in the two solo refusals, whose raw messages were
  saved, the only option to refuse was `cancel` (kind `reject_once`), which stops Codex's
  turn. The run with three agents ended the same way. Codex decides which options it
  offers, so other requests may differ.
- **Not a concurrency bug:** the same thing happened in solo runs. See also
  [Three agents at once](#three-agents-at-once).
- **Not an adapter bug:** Codex itself labelled the call `execute`. The adapter kept that
  label and answered with a valid refusal.
- **Not a failed test:** the session fails, so the tests do not run. `runs.jsonl` shows
  `agent_outcome` `failed` and `verification` `not_run`.

Why Codex chose the shell is unknown, and not every `read-only` task will do so.

| You want | Use |
|---|---|
| Normal use | `workspace-write`. Codex edits its worktree without asking; review the diff before `accept`. |
| Approval of each edit by the policy | `read-only` with `allow_edits`, and add to the task: "Edit the file with your patch tool, not with a shell command." This worked in the one run that tried it, but is not guaranteed. |

Do not work around this by making `allow_edits` approve shell commands. What a command
will do cannot be told reliably from its text.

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

`setup` writes the same configuration if `claude-agent-acp` is on your `PATH`
(`npm install -g`), with `mode` set to `default` and `permission_policy` to `allow_edits`.
This has been tested only with a fake agent.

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

## Antigravity

Google's Antigravity CLI speaks ACP itself. Tested on 2026-12-25 with versions 1.6.2 and 1.6.4, on
Windows only, with a personal Google account, Gemini Hydrogen, low thinking and `default`
mode. **Only a few small tasks were run, so treat it as experimental.**

### Install and sign in

1. Install it with [Google's instructions](https://antigravity.google/docs/cli/install).
   The installer fetches the current version, which may not be the tested one, and
   normally puts it in `%LOCALAPPDATA%\agy\bin`. Version 1.6.4 was tested installed
   there, and 1.6.2 as a standalone executable.
2. Run `agy` once in a terminal and sign in with Google. Never put a key or token in the
   configuration.

### Configure and run

1. Create a separate home folder for the agent. Without it, the agent uses your own
   Antigravity settings, which may allow commands without asking.

   ```powershell
   New-Item -ItemType Directory -Force C:/tools/antigravity/home/AppData/Roaming, C:/tools/antigravity/home/AppData/Local
   ```

2. Copy `configs/antigravity-acp.example.json` and replace `YOU` in its `executable` path.
   `(Get-Command agy).Source` shows the right path in a new terminal.
3. Start the server, then check the connection and run a task from another terminal.
   `doctor --probe` calls no model, but it starts Antigravity, which may
   [refresh your Google login](#the-google-login).

   ```powershell
   $env:ORCHESTRATOR_ENABLED_PROVIDERS = "codex,antigravity"
   $env:ORCHESTRATOR_ACP_CONFIG = Get-Content -Raw my-antigravity-acp.json
   $env:ORCHESTRATOR_WORKSPACE = "C:/path/to/your/repository"  # doctor --probe needs it
   go run ./cmd/orchestrator serve
   # In another terminal:
   go run ./cmd/orchestrator doctor --probe
   go run ./cmd/orchestrator run --provider antigravity --description "DESCRIBE A REAL TASK HERE" -- go test ./...
   ```

`thinking_level` can be `low`, `medium`, `high` or `xhigh`. Without it, Antigravity used
`high`, which costs more tokens. `model` can be `gemini-4-hydrogen` or `gemini-helium`.

### Permissions

The example uses `deny`, so **the agent can answer but not edit**. For coding tasks set
`permission_policy` to `allow_edits`; commands are still refused.

**In a large repository, a refused command can end the task.** On 2026-12-26 Antigravity got
two tasks in the Hugo repository, twice each. Each time it first searched the code with
commands such as `rg`, was refused, and ended its turn after 9 to 14 seconds without changing
anything. The example's `instructions` therefore tell it to use its built-in file tools.
Older copies of the example do not have this setting, so add it to them.

With these instructions, one of the two tasks was run once more. Antigravity asked for no
commands, read the right files and changed them. **The task still did not pass:** the fix
broke 3 existing tests. It used 297,323 tokens, 244,977 of them cached input, and there was
only one attempt, so no retry was tested. No task in a large repository has passed yet.

| Antigravity mode | The agent's description |
|---|---|
| `default` | Asks before edits and commands |
| `accept-edits` | Approves workspace edits without asking |
| `auto` | Approves edits and commands it considers safe. Not recommended here. |
| `plan` | Plans before executing |

In the test tasks, `default` asked before an edit and before a command.

### The Google login

On Windows, Antigravity keeps its login in Windows Credential Manager, as
`gemini:antigravity`.

- **It can renew that login by itself whenever it starts**, including for `doctor --probe`.
  This was seen in a test: the saved token had expired and was replaced.
- `permission_policy` cannot prevent this. Antigravity does not ask.
- The separate home folder does not isolate the login. Antigravity was signed in even with
  an empty one. Any program running as your Windows user may be able to use it.
- The orchestrator never reads, copies or stores this login. `doctor` cannot check it and
  reports `auth=unknown`.
- Antigravity writes logs in its home folder, and they contain your account's email
  address. Do not share them.

### What was verified

| Behaviour | Real Antigravity | Fake agent |
|---|---|---|
| Handshake, session, model selection | Yes | Yes |
| Streaming, tokens at the end of a turn | Yes | Yes |
| An edit approved; task passes its tests and is accepted | Yes | Yes |
| A command refused | Yes, 1.6.2 | Yes |
| Cancel during a reply: `interrupted` in 0.1 s, processes ended, tokens reported | Yes, 1.6.2 | Yes |
| `thinking_level` set to `low`, and `doctor --probe` with it | Yes, 1.6.4 | Yes |
| Task that changes nothing: NOT PASSED, no retry | Yes, 1.6.4 | Yes |
| Tests fail, one retry passes them, and the result is accepted | Yes, 1.6.4, once | Yes |
| Every attempt fails its tests | No | Yes |
| Cancel during a command or an edit | No | No |
| Running beside Codex and Claude | Yes, 1.6.4, [two short runs](#three-agents-at-once) | Partly |
| A task in a large repository | Tried, [not passed](#permissions) | No |
| Server crash, Linux | No | Partly |

Two coding tasks without a retry, fixes of one and three lines, used about 26,000 and
39,000 tokens, much of it cached input. It is not known whether `--disable-telemetry`
turns off all telemetry.

### The retry test

Run on 2026-12-25 with Antigravity 1.6.4, Gemini Hydrogen, low thinking, `default` mode,
`allow_edits` and `--attempts 2`, in a disposable repository.

The task was to write a small function, `Slug`. An acceptance test outside the repository
also required a length limit that **the task deliberately did not mention**, so that the
first attempt would really fail. The agent could learn the limit only from the test output.

| | Attempt 1 | Attempt 2 |
|---|---|---|
| Change | Correct, but without the limit | Added the limit |
| `go test ./...` | Failed: `TestSlugLength` | Passed |
| Tokens | 39,103 | 40,087 |

- In total 38 seconds and 79,190 tokens: 35,508 new input, 41,917 cached input and
  1,765 output.
- Only `slug.go` changed. `accept` merged it into the disposable repository's `main`, and
  the tests passed again there.
- No processes were left, and the server stayed healthy. The Google login was not
  renewed this time.

This is **one success on a small task with a clear failure message**. It does not show how
reliable retries are in general, with vague failures or with larger tasks.

## Three agents at once

Run twice on 2026-12-25, on Windows: Antigravity 1.6.4 (Gemini Hydrogen, low thinking),
claude-agent-acp 0.119.2 (Haiku) and codex-acp 2.18.0 (`gpt-6-luna`) through one server.
Each agent had one small task in its own disposable repository, one attempt and
`allow_edits`. Antigravity and Claude used `default` mode; only Codex's mode differed
between the runs.

**First run, Codex in `read-only`: two of three passed.**

| | Antigravity | Claude | Codex |
|---|---|---|---|
| Agent outcome | `completed` | `completed` | `failed` |
| Verification | `passed` | `passed` | `not_run` |
| Permission | 1 edit approved | 1 edit approved | 1 command refused |
| File changed | `clamp.go` | `vowels.go` | None |
| Accepted | Yes | Yes | No |
| Duration | 20 s | 14 s | 32 s |
| Tokens | 39,212 | 145,998 | 15,958 |

Codex tried to write its file with a PowerShell command. `allow_edits` refused it and Codex
stopped its turn. This came from the mode and the permission policy, as in
[solo runs](#codex-in-read-only-mode); no concurrency failure was observed.

**Second run, Codex in `workspace-write`: all three passed.**

| | Antigravity | Claude | Codex |
|---|---|---|---|
| Agent outcome | `completed` | `completed` | `completed` |
| Verification | `passed` | `passed` | `passed` |
| Permission | 1 edit approved | 1 edit approved | None requested |
| File changed | `clamp.go` | `vowels.go` | `reverse.go` |
| Accepted | Yes | Yes | Yes |
| Duration | 18 s | 13 s | 30 s |
| Tokens | 38,868 | 142,980 | 49,505 |

Codex used its patch tool and did not ask. The tests passed again after each `accept`, and
all three worktrees and branches were removed.

| Both runs | First | Second |
|---|---|---|
| All three sessions created | 2.4 s | 2.1 s |
| All three sessions running | 7.0–13.4 s | 8.0–12.2 s |
| All three visibly producing output | about 1.6 s | about 0.6 s |
| Events, all with the right session ID | 140 | 212 |
| Events naming another task's files or functions | 0 | 0 |
| Health checks passed; slowest | 175 of 175; 42 ms | 165 of 165; 31 ms |
| Agent processes left | 0 | 0 |
| Total tokens, much of it cached input | 201,168 | 231,353 |

- One agent ending did not disturb the others.
- Antigravity renewed its saved Google login when it started in the second run. In the
  first run, the `doctor --probe` just before it had already done so.
- The project repository was not changed and nothing was pushed. The adapter's code was
  the same in both runs.

Both runs show three agents working through one server, but only the second completed
three tasks. They were **short runs of small tasks with little overlap**, and do not show
that this is ready for production. Not tested with real agents:

- Cancelling or crashing one agent while the others work
- A server crash with several agents running
- Several agents retrying at the same time
- Several tasks on the same agent
- Longer tasks with sustained overlap
- Linux

## Limits

- The agent reports its total at the end of a turn, and a cancelled turn may report none.
  Until then the server estimates it from the usage updates that Claude and Codex send
  over ACP, so `--budget` can stop both during a run. An estimate can be too high or too
  low, and is not a bill. In one small real run each with Claude (114,988 tokens) and
  Codex (69,660) it matched the reported total. Stopping a run by an estimate was
  tested only with fake agents.
- ACP Codex does not get the Go build cache that the built-in adapter sets up, so
  `go test` inside its sandbox may fail or rebuild everything.
- A retry with an ACP agent starts a new conversation. The agent gets the original task, the
  test output and the code of the earlier attempt, but does not remember that attempt. In
  the [retry test](#the-retry-test) the retry cost about as many tokens as the first attempt.
- A session's `completed` status means that the agent finished, **not that the tests
  passed**. The server does not know the test result; `runs.jsonl` has it for each attempt
  ([format](../../README.md#run-a-task-and-test-the-result)).
- The client offers no file-system, terminal, MCP or elicitation methods.

## Troubleshooting

| Message | What to do |
|---|---|
| `the agent does not offer the requested model` or `mode` | Use a value that the agent and your account offer |
| `... permission request(s) ... were not granted` or `were refused by policy` | Use a mode that fits the task, or `allow_edits`. For Codex, see [`read-only` mode](#codex-in-read-only-mode) |
| The model is not supported with your account | Set `model`; the bridge otherwise uses your Codex default |
| `the agent does not offer the requested thinking level for this model` | Use a level that `doctor --probe` lists, or remove `thinking_level` |
| Antigravity: `doctor` shows `Authentication: UNKNOWN` and `NOT READY` | Expected; its login cannot be checked. `run` still works, but the dashboard lets you select it only after `doctor --test-model antigravity --confirm-cost`, which uses tokens |
| `ACP executable_lookup_failed` | The `executable` path is wrong; correct it |
| Antigravity does not start, or its session fails | Run `agy` in a terminal and sign in again |
| Antigravity answers but changes nothing | Set `permission_policy` to `allow_edits`, and `instructions` as in the [example](../../configs/antigravity-acp.example.json) |
| A `.cmd` or `.bat` executable is rejected | Use `node.exe` with the script's path in `args` |

## Repeat the real test

This uses your account. It makes a temporary repository and database, and covers a
failed, a cancelled and an accepted task. It is skipped when the variable is not set.

```powershell
$env:ORCH_REAL_ACP = Get-Content -Raw my-codex-acp.json
go test -count=1 -v -timeout 8m -run TestRealACPAgent ./internal/cli
```
