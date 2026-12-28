# RCM Phase 4: experimental design

Question: can recoverable observation compression cut token use while keeping
long-horizon execution reliable?

## What was and was not run

Only a **scripted, deterministic mock** was run (`cmd/rcm-eval`). There is no model,
no provider and no network. It tests the mechanism (does the active context shrink,
is recovery exact, what does it cost in extra calls) and **cannot** say whether a real
agent would use references well or whether task success holds.

## Arms (same tasks, seeds and agent script for all)

| Arm | Compaction | Recall when a fact is no longer in context |
| --- | --- | --- |
| A_baseline | none (existing behaviour) | not needed |
| B_bookmark_load | RCM Stage 0 + Stage 2 | calls `rcm_load` |
| B2_bookmark_reread | RCM Stage 0 + Stage 2 | ignores references, re-reads the file |
| C_truncate_standin | keeps the first 25 % of each old observation | re-reads the file |

C is **not** conventional LLM summarization (that needs a model: *NOT RUN, needs
approval*). It is a lossy, irrecoverable control.

## Tasks (`docs/rcm/eval/config.json`, 5 seeds each)

All: 4 branches x 3 files plus 6 main-context reads (18 files of 3,000 bytes, each
holding one `FACT_i=<8 hex>` line at a seed-dependent position), then 6 fact questions.
Database is closed and reopened before the questions (restart recovery).

- `recall_stable`: the agent does not write facts down; re-reading a file works.
- `recall_ephemeral`: as above, but a second read returns "unavailable" (models output
  that cannot be reproduced). Constructed to test recoverability, in line with the
  paper's claim that gains concentrate on ephemeral observations.
- `notes_distilled`: the agent copies each fact into its reasoning, so no recall is needed.

## Metrics and their kind

| Metric | Kind |
| --- | --- |
| Input / output / total tokens | **estimated**: bytes/4, each scripted model call assumed to re-send the whole context, no prompt caching. Provider-reported tokens: **not run** |
| Tool calls, repeated observations (re-read of an already read path) | counted |
| Active context size (peak, final) | counted bytes |
| Bookmark storage bytes, retrieval count | counted (from SQLite) |
| Recovery accuracy | counted: loaded content byte-equal to original, over all loads |
| Task success | counted: all 6 answers correct |
| Execution failures | counted: harness or storage errors |

## Threats to validity

- The agent policy, the context model and the "ephemeral" rule are my construction; the
  result for B in `recall_*` follows partly from them.
- The baseline re-sends its full context each call, which overstates its cost where
  prompt caching applies, and ignores context-window overflow, which is the real reason
  to compress.
- 5 seeds change fact positions only; variance is small and no significance test is made.

## Reproduce

```
go run ./cmd/rcm-eval -config docs/rcm/eval/config.json -out docs/rcm/results/mock_results.json
```
