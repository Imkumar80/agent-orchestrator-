# RCM Phase 2/3: technical feasibility

## Verdict by stage

| Stage (paper) | Feasible here? | Status |
| --- | --- | --- |
| Capture and store originals, deterministic IDs, hash check, session isolation, restart recovery | Yes, independent of provider | **Built** (`internal/rcm`, SQLite migration 0010) |
| Capture of Codex `command_execution` output as it streams | Yes, passively, via a wrapped `EventPublisher` | **Built** (`rcm.CapturingPublisher`); capture only |
| Stage 0: completed-branch observations -> references | Only where the orchestrator owns the context | **Built** as `CompactClosedBranches`; exercised only by the scripted harness |
| Stage 2: older main-context observations -> references | Same condition | **Built** as `CompactOlder`; harness only |
| Stage 1 / Stage 3: summarization | Needs an LLM call (forbidden for this task) and, for real agents, context control | **Not built.** The harness's `truncate` arm is a deterministic lossy stand-in, not Stage 1/3 |
| Agent-facing `branch` / `return_branch` / `load` tools | Needs a tool channel into the agent | **Not built** for real agents. `rcm_load` is simulated in the harness; read access exists over HTTP |

## Why Codex cannot be compressed through the current adapter

See `01_architecture_assessment.md` section 3. The adapter reads `codex exec --json`
stdout after Codex has executed the tool and appended its output to the model
context. There is no request/response hook, no mid-turn input (`Send` is
unsupported), and no MCP/tool configuration passed. Replacing text in Codex's own
history would mean editing its private rollout files. Result: with Codex, RCM
today yields durable, hash-verified copies of command output (useful for audit and
for noticing repeated output), and **zero** reduction in tokens.
Not verified against a live Codex run: the `item.completed` / `command_execution`
JSON shape the capture parser expects comes from the format used in this repo's own
tests (`item.completed` exists there) plus public docs; the `command_execution`
fields are unconfirmed, and unknown shapes are ignored.

## Smallest change that would make real compression possible

Pick one (none implemented):

1. **Client-side tools over ACP**: advertise `fs`/`terminal` in `ClientCapabilities`
   (today `ClientCapabilities{}`), serve them in the orchestrator, and pass results
   through `Manager.Intercept`. Agents that honour the capability then never see the
   raw output. Medium effort; depends on each ACP agent actually delegating its tools.
2. **Orchestrator-owned agent loop** (direct model API provider): the loop appends
   tool results itself, so `Intercept`, `CompactClosedBranches` and `CompactOlder`
   apply directly. Largest change, and it adds a provider that spends tokens.
3. **Orchestrator-hosted MCP server** providing `rcm_load`: only useful in
   combination with (1) or (2), because the original is still in the agent's context.

## Other risks

- A reference is only useful if the model loads it. The harness arm `B2` (never loads)
  shows the failure mode, which turns into task failure when re-reading is impossible.
- Storage grows with every compacted observation; there is no retention or size cap yet.
- Bookmarks may contain secrets from tool output and are stored as plain text in the
  same SQLite file as sessions. Same trust boundary as session data, but no redaction.
- Capture is best effort: a failed store increments `Skipped` and never blocks events.
- Events over 1 MiB are replaced by a preview marker before they reach the capture
  point, so very large outputs are not captured (no truncated copy is stored).
