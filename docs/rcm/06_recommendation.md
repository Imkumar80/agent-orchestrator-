# Recommendation: MODIFY (keep the store, do not claim savings yet)

1. **Keep** the bookmark store, hash verification, session isolation, HTTP read routes
   and the passive Codex capture. They are small, off by default, tested, and harmless
   when disabled.
2. **Do not enable RCM as a token-saving feature for Codex.** Through the current adapter
   it cannot remove anything from Codex's context; capture is audit only.
3. **Modify before any real claim**: implement one of the interception options in
   `02_feasibility_report.md` (ACP client-side `fs`/`terminal` is the smallest), add a
   retention/size cap and secret redaction, then run the *same* `docs/rcm/eval/config.json`
   style comparison with a real, approved provider and record provider-reported tokens.
4. **Reject condition**: if, with a real agent, success rate falls or loads are skipped
   often enough that re-reads cancel the saving, reject.
5. Stage 1/3 (summarization) stay out until an LLM arm is explicitly approved.

Honest limits: every number in `05_results.md` is from a scripted mock I designed. Fewer
tokens there is a property of the mechanism, not evidence of better agent performance.
