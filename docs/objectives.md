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
| `--reviews N` | Let an agent review the verified work, and again after fixes, at most this often (default 0: none) |
| `--reviewer NAME` | The agent that reviews (default: the last of `--agents`) |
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

## Review

With `--reviews N`, an agent looks at the finished work after its tests passed.
You can also ask for one at any time before `accept`:

```powershell
agent-orchestrator objective review OBJECTIVE_ID --agent claude
agent-orchestrator objective findings OBJECTIVE_ID                 # all reviews
agent-orchestrator objective findings OBJECTIVE_ID --finding F1    # one in full
agent-orchestrator objective fix OBJECTIVE_ID                      # all open defects
agent-orchestrator objective fix OBJECTIVE_ID --finding F2 --finding F3
agent-orchestrator objective dismiss OBJECTIVE_ID --finding F4 --reason "intended"
```

**One real review was run** (Claude Haiku 5.5, 167,600 tokens reported), before the
reviewer was asked to save its answer step by step. It was stopped by its budget, so
it was inconclusive. Everything else about reviews was tested with fake agents. The
token estimate was checked against that review, but with an order rebuilt from its
saved transcript, not with recorded usage updates. In two later small runs it was
recorded live and matched the reported total (Claude 114,988, Codex 69,660). How good a real model's reviews
are is not known.

- **The reviewer starts fresh.** It gets the objective, the tasks with their
  conditions, the change, the test output, earlier findings and the project's
  memory. It does not get what the coding agents said about their work. The fixed
  instructions do not say which kind of bug to expect, but the objective, earlier
  findings or approved memories may. `objective context` shows exactly what it got.
- **Only the reviewer must be enabled** on the server when nothing but a review is
  left. Fixes and new plans still need all agents of the objective.
- **What it writes is saved as it works.** If it is stopped or lost, the findings it
  had written stay, checked like any others. That is never a finished review.
- **It cannot change your project through Git.** It works in its own clone without
  a remote, which is thrown away. If the verified work changes meanwhile, the
  review fails and says so. The clone is not a sandbox: an agent without one of its
  own can still write elsewhere on your computer.
- **A finding is a `defect` only if** it gives evidence and quotes code that is in
  the reviewed commit. Otherwise it is a `concern`, with a note. This shows that the
  code exists, not that the finding is right.
- **It decides nothing.** The work stays `verified`, and `accept` is always yours.
  `accept` warns about open findings.
- **`fix` is an ordinary task,** tested and integrated as usual. The findings then
  become `addressed`, which means that the tests passed, not that the problem is
  proven gone. A new review runs if `--reviews` allows it. After five rounds of
  fixes, use `replan`.

| Outcome | Meaning |
| --- | --- |
| `passed` | It finished and found nothing to act on |
| `findings` | There is at least one finding above `informational` |
| `inconclusive` | It ended without a usable or complete answer, or was stopped or failed after it had written something, which is kept |
| `failed` | It ended with an error, ran out of time or was stopped, and had written nothing |
| `unknown` | Nobody can tell how it ended, for example after a server restart. Findings it had saved are kept |
| `not_run` | It never started, for example because the budget was used up |

Only `passed` counts as a review without findings. Reviews count towards
`--budget`. A review is also stopped when another model request as large as its last
one would not fit. Tokens and time are shown; the agents do not report their model or
price, so those are not.

## Project memory

Every repository has its own memory. Agents get it when they plan, work or review.

```powershell
agent-orchestrator objective memory list
agent-orchestrator objective memory add --kind procedural --content "Never edit generated files"
agent-orchestrator objective memory add --kind semantic --content "Sales lock the stock table" --file db.py
agent-orchestrator objective memory show MEMORY_ID
agent-orchestrator objective memory approve MEMORY_ID    # or reject, archive
agent-orchestrator objective context OBJECTIVE_ID        # what each agent was given
agent-orchestrator objective context OBJECTIVE_ID --of review.1
```

| Kind | What it is | Who gets it |
| --- | --- | --- |
| Episodic | Earlier objectives, failed attempts and review findings. Read from the history, so nobody can write it | Related tasks |
| `semantic` | A fact about the project | Related tasks, or everyone with `--always` |
| `procedural` | How work is done here | Everyone |
| `prospective` | Something left to do | Related tasks |

- **Agents can only propose,** at most three at a time. Each proposal must quote a
  file or the objective word for word, or it is dropped. It is used only after you
  approve it.
- **Rules are never left out.** Together they may have 8,000 bytes; adding more is
  refused. If they cannot be read, no agent starts.
- **Related** means the same files or enough of the same words, at most 8 items and
  6,000 bytes. The search does not understand meaning, so "cancel" does not find
  "cancellation".
- **Old knowledge is marked.** If a file that a memory or finding is about changed
  since, the agent is told that it may be outdated. Give `--file` for this to work.
- **To change a memory,** add a new one with `--replaces ID`. The old version stays
  in the history.
- A project is a Git repository in one place. Moving it starts an empty memory.
- The server's own `memory` command is separate. Its global memories are offered
  to tasks of every project, objectives included.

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
6. **Review,** if you asked for it. Then it waits for your decision.

When something goes wrong:

| Event | What happens |
| --- | --- |
| Tests fail, or a conflict | The output goes back to the same task, up to `--attempts` |
| An agent fails, does not start or changes nothing | Another agent from `--agents` takes over, if there is one |
| A task fails for good | Tasks that need it are blocked; the others go on. `resume --retry TASK` tries again |
| An agent reports that the plan is wrong | Running tasks finish, then a new plan waits for your approval |
| The budget is reached | Agents are stopped and the objective pauses. `resume --budget N` goes on |
| The coordinator stops or crashes | `resume` goes back to the same sessions. Finished agent work is not repeated |
| A review or a fix fails, or you cancel it | The work stays verified as it was. `review` and `fix` start a new one |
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
  An agent that can run commands freely could even run `approve` or `accept` itself.
- **Your test command and Git hooks run code that agents wrote,** with your
  permissions, before you have reviewed it. For stronger isolation, run
  everything in a virtual machine or container.
- **The history is stored** in `agent-orchestrator/objectives.db` in your user
  cache directory, with prompts and test output. It stays on your computer.

## Limitations

- Progress needs a running command. Close the terminal, and you must `resume`.
- A budget can be passed by one or more model requests, because usage is known only
  after a request started. Claude and Codex over ACP report their total at the end
  of a turn. Until then it is estimated and shown as estimated.
- An estimate is not a bill, and can be too high or too low. ACP usage updates name no
  request, so the server tells requests apart by the order of updates and output.
  Repeated updates are not counted twice, and one before any output is counted. Work of
  an agent's own subagents, compaction, a request without visible output, or a
  repetition after new output can still make it wrong. If the server itself crashes,
  the estimate of a running agent is lost and shown as not reported.
- An agent that says nothing while it works is only stopped by `--agent-timeout`, and
  one that never reports a total pauses an objective that has a budget.
- A changed test file is only reported by `show`, not refused.
- Planning tends to give most tasks to the first agent. Use `--assign` to change
  that.
- `log --activity` shows the tools that agents used, but not all: the server's
  events are live only, and at most 1,000 are kept for each attempt.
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
| Independent review | Missing | Optional, by any agent |
| Memory of a project | Missing; the server's memories have no project scope | `objectives.db` |
| Durable plan and history | Missing; sessions only | `objectives.db` |
| Resuming a session after a server restart | Supported in the core, by no adapter | Unchanged. The task becomes `uncertain` |

See decisions [0017](decisions/0017-coordinate-objectives-from-the-cli.md) and
[0018](decisions/0018-review-and-project-memory-in-objectives.md) for the reasons
behind the design.
