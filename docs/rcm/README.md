# Recoverable Context Management (experimental)

Read in order: `01_architecture_assessment.md`, `02_feasibility_report.md`,
`03_experimental_design.md`, `04_implementation.md`, `05_results.md`, `06_recommendation.md`.

Rerun the mock evaluation (no model, no network):

```
go run ./cmd/rcm-eval -config docs/rcm/eval/config.json -out docs/rcm/results/mock_results.json
```

Enable the feature in a server: `ORCHESTRATOR_RCM_ENABLED=true`.
