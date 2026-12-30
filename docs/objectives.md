# Objectives: several agents on one goal

**Experimental.** Real Codex and Claude have completed four objectives in two
small projects, on Windows ([results](#results-with-real-agents)). Failures,
crashes and recovery are tested with fake agents. Nothing here shows that several
agents do better, faster or cheaper than one.

## Use it

```powershell
# 1. An agent reads the code and proposes a plan. Nothing else runs yet.
agent-orchestrator objective start --description "Add rate limiting to the API and document it" `
  --agents codex,claude --budget 2000000 -- go test ./...

# 2. Read the plan, then run it, change it or drop it.
agent-orchestrator objective approve OBJECTIVE_ID
agent-orchestrator objective approve OBJECTIVE_ID --assign docs=claude   # or with another agent
agent-orchestrator objective replan OBJECTIVE_ID --reason "Keep the config format"
agent-orchestrator objective reject OBJECTIVE_ID

# 3. Watch it from another terminal.
agent-orchestrator objective show OBJECTIVE_ID
agent-orchestrator objective log OBJECTIVE_ID

# 4. Review the diff it prints, then merge into your current branch.
agent-orchestrator objective accept OBJECTIVE_ID

# Or ask for changes. Finished tasks stay, and you approve the new plan.
agent-orchestrator objective replan OBJECTIVE_ID --reason "Two checkouts at once must not oversell"
```

Ctrl+C stops the agents and keeps the work; `objective resume` continues it.

| Option of `start` | Meaning |
| --- | --- |
| `--agents A,B` | Agents that may be used. The first one plans, and the others can take over from one that fails (default `codex`) |
| `--plan FILE` | Use your own plan instead of asking an agent |
| `--yes` | Run the first plan without asking. Revised plans still ask |
| `--parallel N` | Agents at the same time (default 3) |
| `--attempts N` | Attempts for each task (default 3) |
| `--replans N` | How often an agent may cause a new plan by reporting that the plan is wrong (default 1) |
| `--repairs N` | Repair tasks after a failed final test (default 1) |
| `--budget TOKENS` | Pause once this many tokens are used in total, planning included |
| `--test-timeout D` | Limit for each test run (default `30m`) |
| `--agent-timeout D` | Stop an agent that works on one task for this long, and use up one attempt (default `30m`) |

## Plans

```json
{"tasks": [
  {"id": "limiter", "objective": "Add a token bucket limiter",
   "files": ["internal/limit/"], "acceptance": ["Unit tests cover refill"]},
  {"id": "docs", "objective": "Document the limiter", "agent": "claude",
   "depends_on": ["limiter"], "files": ["docs/limits.md"]}
]}
```

- `files` are files, or directories ending in `/`, that the task owns. Tasks that
  could change the same file take turns. A task without `files` runs alone.
- `check` is `tests` (default) or `final`. Use `final` when the tests cannot pass
  until a later task is done. The task is then integrated **untested**, and shown
  as such, until the final test.
- `verify` replaces the test command for one task, as a list of arguments. Only
  your own plan file may use it.

The planner may also answer that the objective cannot be done, for example because
it is about code that does not exist. The objective then pauses with the reason.

A plan is refused if it has a loop, an unknown dependency or agent, a path outside
the repository, more than 12 tasks, or (from an agent) a command.

## What the states mean

An agent that says it is done proves nothing. These are recorded separately:

| Recorded | Where in `show` |
| --- | --- |
| The agent ended, and how | `AGENT ENDED` |
| It changed files | `FILES` |
| The tests passed on its work | `TESTS` |
| Its work was combined with the rest | `INTEGRATION` |
| The full tests passed on everything together | `Tests passed on`, and status `verified` |

A task is `pending`, `running`, `stopped`, `ready` (tested, not yet integrated),
`integrated`, `failed`, `blocked` (something it needs failed), `uncertain` or
`superseded` (replaced by a new plan).

## How it works

1. **Schedule.** Tasks whose dependencies are integrated start, up to
   `--parallel`, unless they could change the same files as a running one.
2. **Work.** Each task has its own worktree, made from the integrated work so far.
   The prompt holds the task, the files it owns, and short reports of the tasks it
   depends on. It does not hold other agents' prompts or conversations.
3. **Check.** Changes to files that an unfinished task owns are sent back. Changes
   to files nobody owns are allowed and noted. Then the tests run.
4. **Integrate.** If other work was integrated meanwhile, it is merged into the
   task's worktree and tested again. Only then does the integration branch move
   forward. After a conflict, the agent repeats its change on top of the new code.
5. **Finish.** The full tests run on the final commit, unless they already passed
   on exactly that commit. If they fail, one repair task gets the output and the
   likely causes: tasks that were not tested alone.

When something goes wrong:

| Event | What happens |
| --- | --- |
| Tests fail, or a conflict | The output goes back to the same task, up to `--attempts` |
| An agent fails, does not start or changes nothing | Another agent from `--agents` takes over, if there is one |
| A task fails for good | Tasks that need it are blocked; the others go on. `resume --retry TASK` tries again |
| An agent reports that the plan is wrong | Running tasks finish, then a new plan waits for your approval |
| The budget is reached | Agents are stopped and the objective pauses. `resume --budget N` goes on |
| The coordinator stops or crashes | `resume` goes back to the same sessions. Finished agent work is not repeated |
| The server restarts, or a session ends for an unknown reason | The task is `uncertain`. It never restarts by itself; `resume --retry TASK` starts it in a new worktree |

## Security

- **Approval.** You approve every plan before it runs, unless you use `--yes` for
  the first one, and every merge. Nothing is pushed.
- **Agent output is untrusted.** Plans are validated. Reports are limited in size,
  checked for known key formats, and marked as information for the next agent. This
  lowers the risk of prompt injection but cannot remove it.
- **File ownership is checked after the agent ends,** from the actual Git changes.
  It protects the result; it does not stop an agent from writing.
- **A worktree is not a sandbox.** Agents have the limits of their own sandbox and
  `permission_policy`, no others. There is no limit on network, memory or CPU.
- **Your test command and Git hooks run code that agents wrote,** with your
  permissions, before you have reviewed it. For stronger isolation, run
  everything in a virtual machine or container.
- **The history is stored** in `agent-orchestrator/objectives.db` in your user
  cache directory, with prompts and test output. It stays on your computer.

## Limitations

- Progress needs a running command. Close the terminal, and you must `resume`.
- Agents that report tokens only at the end of a turn can go over the budget. An
  agent that reports none pauses an objective that has a budget.
- A changed test file is only reported by `show`, not refused.
- Planning tends to give most tasks to the first agent. Use `--assign` to change
  that.
- Memories have no repository scope, so results are not saved as memories: they
  would be offered to tasks in unrelated projects.
- Objectives are not visible in the dashboard or the HTTP API.

## Results with real agents

Measured on 2026-12-30 on Windows, in throwaway clones. Codex used `gpt-6-luna`
with `workspace-write`; Claude used Haiku over ACP with `allow_edits`. "Hidden
checks" are tests that the agents never saw.

| Objective | Tasks | Agents | Result | Tokens (cached input) |
| --- | --- | --- | --- | --- |
| Stock reports in a small Go service | 3 | Codex, Claude | Verified after one retry; own check passed | 712,137 (600,072) |
| Validate voice messages (Python) | 1 | Codex | Verified | 158,215 |
| Safe invoices and an offline parser (own plan) | 2 at once | Codex, Claude | Verified; with the row above, 35 of 35 hidden checks | 1,331,397 |
| Change a function that does not exist | 0 | Codex | Refused by the planner, as it should be | 110,071 |
| Billing: carts, reports, voice tools, REST API, docs, CI | 4, then 2 | Codex, Claude | Verified, but 16 of 17 hidden checks; 17 of 17 after `replan` | 2,260,078 (1,929,793) |

What this showed:

- **Passing tests are not proof.** The billing work was verified, yet two
  checkouts at the same moment could sell the same stock twice, and the new CI
  command could not import the project. The agents' own tests covered neither.
  Review the diff before `accept`.
- **It uses many tokens,** mostly cached input, because every agent reads the
  project again.
- **These runs are few and small,** and each was done once. There was no
  comparison with a single agent.

## What was there before, and what changed

| Area | Before | Now |
| --- | --- | --- |
| Planner | Returned the task unchanged; more than one task was refused | Unchanged in the server. Objectives have their own planner step |
| Agent abstraction | Start, events, wait, cancel, usage, continue, capabilities | Reused unchanged through the API |
| Worktrees, tests, retries, `accept` | In `run`, for one task | Reused; the test runner is now shared |
| Dependencies, scheduling, handoffs | Missing | `internal/objective` |
| Integration of several results | Missing; `accept` merged one at a time, untested together | Tested merge queue |
| Durable plan and history | Missing; sessions only | `objectives.db` |
| Resuming a session after a server restart | Supported in the core, by no adapter | Unchanged. The task becomes `uncertain` |

See [decision 0017](decisions/0017-coordinate-objectives-from-the-cli.md) for the
reasons behind the design.
