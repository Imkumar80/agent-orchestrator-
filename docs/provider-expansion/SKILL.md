# Provider Expansion Engineering Skill

## Purpose

This document defines the mandatory engineering procedure for adding, integrating, testing, and verifying AI agent providers in `agent-orchestrator`. The goal is a genuinely provider-agnostic orchestration system: the orchestrator owns lifecycle independently of the selected execution backend. Every provider integration must be operational, tested, and honest about supported capabilities.

## 1. Core architecture

The orchestrator is the control plane. It owns task validation, planning and coordination, session lifecycle, provider selection, process/runtime supervision, cancellation coordination, persistence, event delivery, memory, API/CLI, recovery, and execution policy. Providers own native execution, authentication/configuration, native identifiers, streaming protocols, provider-specific cancellation, history/resume, and event translation.

Dependency direction:

```text
CLI / HTTP API -> Coordinator -> Session Manager -> Repository / Event Publisher / Provider Registry -> AgentProvider
```

Domain and ports remain provider independent. Provider packages may depend on shared domain models and ports; shared orchestration must not import provider packages.

Non-negotiable rules:

1. Do not hardcode Codex into coordinator or session manager.
2. Do not add provider-specific assumptions to domain models.
3. Provider adapters never access SQLite or mutate orchestrator lifecycle directly.
4. Normalize provider events before exposing them publicly.
5. Advertise only implemented capabilities; never simulate unsupported operations or describe placeholders as operational.
6. Do not blindly restart work in recovery or kill processes using only a persisted PID.
7. Preserve CLI, HTTP, SQLite, and memory contracts unless a justified migration is planned.

## 2. Provider integration model

Treat the actual `ports.AgentProvider` as the starting point. Do not assume every provider supports every operation or add methods without a concrete requirement. Use existing capabilities and optional interfaces where appropriate.

Capability means implemented adapter behavior, not theoretical provider support. Relevant capabilities include streaming, resume, interactive execution, tool events, interruption, memory context, native history, and approval handling. Memory context is supported only when orchestrator-managed references are actually delivered in the provider request. Keep implementation status separate from live verification status; do not overload runtime capabilities with test-history metadata.

## 3. Session lifecycle and cancellation

The session manager owns durable lifecycle transitions; the adapter owns native cancellation and reports outcomes. Cancellation has distinct stages: request, acknowledgement, execution termination, and durable terminal transition. A successful stop response does not prove execution ended. Observe actual termination through a waiter, completion signal, or reliable reconciliation before marking a session interrupted. `context.Canceled` is not by itself proof of user cancellation: correlate it with persisted user-cancel, application-shutdown, or timeout intent. A confirmed normal completion wins every cancellation race.

Handle normal completion before or during cancellation, cancellation acknowledgement while work continues, termination after cancellation, cancellation failure, wait timeout, repeated requests, unexpected exit, and shutdown during cancellation. Do not overwrite a confirmed normal completion with `interrupted`. Add an intermediate `cancelling` state only if required by the existing transition model, and update validation, SQLite constraints/migrations, API/CLI presentation, and recovery consistently. Keep cancellation bounded by contexts/timeouts.

Recovery leaves terminal sessions unchanged, reconciles only when provider support is reliable, resumes only the same confirmed execution, and otherwise marks stale work appropriately. Never blindly restart work or kill by persisted PID. Recovery must be idempotent.

## 4. Event normalization and delivery

Expose a stable provider-neutral event contract. Normalize only reliably mapped events (for example assistant output, tool activity, approval requests, and terminal outcomes). Treat native payloads as untrusted; validate malformed data, unexpected types, identifiers, and size limits. Do not leak secrets or credentials.

Document actual delivery semantics. The current broker is in-memory and may not replay events after reconnect. Clients must reconcile against authoritative session state after missed events. Do not claim durable history/replay unless implemented and tested; design durable event storage separately.

## 5. Codex reference integration

Inspect the adapter before changing it. Relevant behaviors include executable discovery; `codex exec --json`; task prompt over stdin; working directory; sandbox and approval policy; JSON event parsing; separate stderr; startup detection; native thread mapping; normalized events; completion/failure; interruption; and process cleanup. Do not assume interactive input or resume support. Unsupported operations return the typed unsupported-operation error.

Verify using an installed, authenticated Codex CLI. Minimum scenarios: executable discovery, authentication, success and streaming, non-zero exit, malformed/unexpected output, cancellation and process-tree cleanup, shutdown during execution, persistence, SSE terminal behavior, restart recovery, memory delivery, working-directory enforcement, and sandbox/approval behavior. Fake executables support deterministic tests but do not replace live verification. Document tested CLI version and environment.

## 6. OpenCode candidate

Do not implement until Codex lifecycle and cancellation are sufficiently verified. Prefer its native server API when suitable. Inspect the installed version's `/doc`/OpenAPI and live behavior; candidate routes and port numbers are investigation leads only. Verify server ownership, authentication/exposure, session creation, prompt semantics, async status, abort versus actual termination, event reconnect, model/workdir/permission settings, and error translation.

Operational acceptance requires correct server discovery/connection, native session tracking, task submission, normalized streaming, actual completion/failure detection, safe interrupt/reconciliation, recovery behavior, and unit/integration/regression tests.

## 7. Hermes Agent candidate

Inspect the actual installed version and supported API. Prefer a supported native API over terminal parsing. Verify authentication, server address, run/native identifiers, event protocol, stop acknowledgement versus termination, continuation/history, model/tool settings, and error/timeouts. Never map “stopping” directly to terminal interruption. Require complete execution, streaming, completion, failure, cancellation, and supported recovery verification before claiming operational status.

## 8. OpenClaw candidate

Investigate the supported Gateway protocol before adapter design. Verify connection handshake, device identity/authentication, pairing/authorization scopes, session ownership, message submission, execution events, cancellation, reconnection, heartbeat, ordering/deduplication, and history reconciliation. A WebSocket connection is not proof of authorization. Do not weaken authentication. Claim operational status only after authenticate/execute/stream/reconcile/interrupt lifecycle verification.

## 9. Kimi feasibility

Treat Kimi separately. Before implementation identify the intended product/runtime and confirm official API/CLI, long-running execution, native sessions, streaming, cancellation, resume, and compatible authentication/usage. Write a short feasibility report first; do not build on unsupported or unstable interfaces.

## 10. Security

For process adapters, use argument arrays, validate executable paths, avoid credentials in arguments, control environment variables, respect work directories and sandbox policy, and clean up owned processes only. For network adapters, prefer loopback for local servers, validate URLs, use timeouts, protect tokens from logs, authenticate server identity as appropriate, and avoid duplicate executions on reconnect. Treat provider output and memory as untrusted; prevent cross-session data/event leakage.

### Provider operation contexts and shutdown limits

Every provider operation must honor its supplied `context.Context`, including Start, Resume, Interrupt/RequestInterrupt, Close, event subscription, and execution waiting. The orchestrator supplies request or execution contexts and uses a bounded graceful-shutdown context; adapters must stop waiting and release resources when those contexts expire. Context cancellation is cooperative, not a forced goroutine kill. If an adapter ignores context, the orchestrator cannot forcibly terminate its arbitrary Go goroutines and shutdown can exceed its deadline. Process-backed adapters may terminate only their owned process tree using captured process handles or identity; Codex has owned-process-tree cleanup, but its real runtime behavior still requires live verification. Do not claim a hard shutdown guarantee for a context-ignoring provider.

## 11. Configuration and registry

Provider selection is runtime-based. Register only adapters actually constructed and available. Keep provider-specific executable/server/auth/model/runtime configuration isolated; add only options required by a real integration. Enabled but unconstructable providers fail startup clearly; never fall back silently to Codex. Disabled/unsupported adapters must not be presented as operational.

## 12. Testing

Every adapter requires:

- Unit tests for construction/configuration, capabilities, request translation, event normalization, error mapping, IDs, cancellation, completion, and cleanup.
- Contract tests for identity, capability consistency, start, unsupported operations, event/lifecycle semantics, cancellation, and errors.
- Integration tests against an actual supported provider for start/output/completion/failure/cancel/reconciliation/shutdown/restart/persistence.
- Regression coverage for Codex, lifecycle, SQLite, API, CLI, SSE, and memory isolation.

Run from the module root:

```sh
gofmt -w .
go test ./...
go vet ./...
git diff --check
```

Run `go test -race ./...` when supported and report if it could not run. Do not hide failures. Clearly identify mock versus real-provider results.

## 13. Documentation

Maintain provider docs under `docs/provider-expansion/` (Codex, OpenCode, Hermes, OpenClaw, and Kimi feasibility as applicable). Record supported version, setup/auth, configuration, protocol, implemented/unsupported capabilities, limitations, verification environment, exact tests, and live results. Do not document planned behavior as complete.

## 14. Required workflow

For each provider: inspect architecture/tests and working-tree changes; research official docs and the installed version; propose approach, protocol, interfaces, capability/lifecycle/cancellation mapping, events, configuration, security, and test plan; wait for approval before shared architecture/public contract changes; implement an isolated adapter; run unit/contract/integration/regression tests; document actual behavior; report changed files, capabilities, unsupported behavior, exact checks/results, live verification, limitations, and remaining work.

Implement one provider at a time. Do not begin the next provider until acceptance criteria for the current one are met. Missing toolchains, required documents, or provider installations are blockers: stop and report rather than claiming verification.

## 15. Provider roadmap

| Order | Provider | Priority |
| --- | --- | --- |
| 1 | Codex | Complete and verify reference integration |
| 2 | OpenCode | First additional provider |
| 3 | Hermes Agent | Second additional provider |
| 4 | OpenClaw | Third additional provider |
| Separate assessment | Kimi | Feasibility before implementation |

This is a roadmap, not a claim of existing support.

## 16. Project constraints

Preserve existing architecture and behavior. Do not replace the coordinator/session manager/SQLite/CLI/TUI, add durable event storage or a new memory architecture casually, add unnecessary dependencies or fake/placeholder providers, or edit unrelated files. Inspect status/diffs first. Do not stage or commit unless explicitly requested; never reset/discard existing changes.

## 17. Immediate priority: Phase 12A

Before new providers, harden the shared provider contract: inspect cancellation stages and races; ensure actual termination precedes terminal interruption; keep normal completion from being overwritten; make repeated cancellation safe; surface asynchronous persistence failures; report memory-context capability accurately; separate implemented behavior from live verification; preserve Codex; add sync/async cancellation regressions; and run the real toolchain. Do not add OpenCode, Hermes, or OpenClaw in this phase.

Phase 12A is complete only when async acknowledgement cannot falsely interrupt a session, actual termination is observed, normal completion wins races correctly, repeated cancellation is safe, persistence failures are diagnosable, memory capability is accurate, Codex behavior is preserved, regression tests pass, and docs match the implementation.

## Final principle

Correctness before provider count. A provider is integrated only when its real execution lifecycle is understood, mapped, tested, and verified.
