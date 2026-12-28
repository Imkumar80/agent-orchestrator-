# RCM results: MOCK / SCRIPTED RUN

**No model or provider was called.** Synthetic corpus and scripted agent. Means over
5 seeds. Raw data: `docs/rcm/results/mock_results.json` (machine readable, includes
every run). Token figures are **estimates** (bytes/4, full context re-sent per call).
Provider-reported tokens: **NOT RUN, needs approval**.

| Task | Arm | Success (counted) | Tool calls (counted) | Repeated obs (counted) | Est. total tokens (estimated) | Peak context bytes (counted) | Bookmark bytes (counted) | Loads (counted) | Recovery exact (counted) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| recall_stable | A baseline | 1.00 | 18 | 0 | 165,791 | 54,438 | 0 | 0 | n/a |
| recall_stable | B load | 1.00 | 22 | 0 | 67,550 | 29,739 | 39,000 | 4 | 1.00 |
| recall_stable | B2 reread | 1.00 | 22 | 4 | 67,602 | 29,823 | 39,000 | 0 | n/a |
| recall_stable | C truncate stand-in | 1.00 | 21.2 | 3.2 | 94,978 | 35,375 | 0 | 0 | n/a |
| recall_ephemeral | A baseline | 1.00 | 18 | 0 | 165,791 | 54,438 | 0 | 0 | n/a |
| recall_ephemeral | B load | **1.00** | 22 | 0 | 67,550 | 29,739 | 39,000 | 4 | 1.00 |
| recall_ephemeral | B2 reread | **0.00** | 22 | 4 | 60,267 | 18,087 | 39,000 | 0 | n/a |
| recall_ephemeral | C truncate stand-in | **0.00** | 21.2 | 3.2 | 89,843 | 25,986 | 0 | 0 | n/a |
| notes_distilled | A baseline | 1.00 | 18 | 0 | 165,800 | 54,446 | 0 | 0 | n/a |
| notes_distilled | B load | 1.00 | 18 | 0 | 42,294 | 17,747 | 39,000 | 0 | n/a |
| notes_distilled | C truncate stand-in | 1.00 | 18 | 0 | 69,113 | 25,716 | 0 | 0 | n/a |

Execution failures: 0 in every arm. Restart recovery: the database was reopened in all
bookmark runs and every load still returned the exact original (recovery 1.00, 4 loads x
5 seeds = 20 checks per recall task).

## What this does and does not show

- Shows: with an agent that follows references, active context and estimated tokens fall
  by roughly 59-75 %, at the cost of 4 extra tool calls where facts must be recalled, with
  exact recovery and no failures. A lossy shrink (C) is cheaper than A but loses
  information; when re-reading is impossible, B2 and C fail while B succeeds.
- Does not show: anything about real models. Tokens fall mainly because the baseline in
  this model re-sends everything every call. Whether a real agent loads references
  reliably, and what happens to success on real tasks, is **not measured**.
- A baseline that never overflows its window and benefits from prompt caching would show
  a smaller gap. Not modelled.
- Provider-reported tokens, real Codex runs, real LLM-summarization arm, latency: **NOT RUN, needs approval**.
