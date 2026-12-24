# Local MVP release

The single-user **Codex MVP** has passed a real coding task through guided setup,
server startup and the normal CLI/HTTP/coordinator/manager/provider/supervisor
path. This does not complete other providers or the advanced multi-agent roadmap.

## Build local archives

With Go 1.26 or newer on PATH, run from the repository:

```powershell
go run ./cmd/package
```

The Go command runs fresh host tests/vet and builds Windows amd64 and Linux amd64
CLI/server ZIP archives in a new directory under `.dist/releases/`. It refuses
an existing output directory. To choose another new destination:

```powershell
go run ./cmd/package -out C:\path\new-local-release -targets windows/amd64,linux/amd64
```

Each archive has an explicit documentation/example allowlist and `manifest.json`
with per-file SHA-256 hashes. `SHA256SUMS` records archive hashes. The actual local
Go/SQL/module files are fingerprinted, including not-yet-committed implementation.
The recorded HEAD is a base reference; dirty working-tree state is explicit.
These are unsigned local builds, not published/tagged releases. The CLI version
remains 0.1.0. No licensing terms are changed.

Packaging tests cover content tampering, missing/invalid manifests, unexpected
entries, path traversal, target validation and local uncommitted-source hashing.
Both archive contents and manifest bytes are verified before success is reported.

Profiles, workspaces, credentials, `.env`, databases and provider installations
are not bundled. Packaging never installs agents, publishes, stages, commits,
cleans the repository or overwrites an existing release directory. Partial output
is retained on failure. Windows 386/arm64 and Linux arm64 are additional selectable
compile targets; cross-compilation alone is not runtime evidence.

No PowerShell script or execution-policy change is required. Packaging uses only
the Go standard library and the already-installed Go toolchain.

## Run a package

Extract into a new directory. Windows:

```powershell
.\agent-orchestrator.exe setup
.\agent-orchestrator.exe start
```

Linux ZIP extraction may require restoring executable permission:

```bash
chmod +x agent-orchestrator orchestrator-server
./agent-orchestrator setup
./agent-orchestrator start
```

Install/authenticate the chosen provider separately. Choose a workspace and a
loopback daemon address. Setup can save disabled drafts for later. Quitting an
owned `start` daemon runs normal graceful shutdown; an independently running
matching daemon remains owned by its original caller.

Ordinary task completion does not modify the explicit doctor-model-test ledger.
Doctor may therefore show `model=unverified` until its optional cost-approved
probe runs, even after a successful ordinary task. Authenticated providers can
accept user-submitted tasks while model readiness is unverified. Restart clears
ephemeral readiness evidence. No setup/start/ordinary-doctor action submits a
model prompt automatically.

## Real Codex acceptance: 2026-11-23

One explicitly approved model task was submitted once, with an exclusive attempt
marker to prevent duplicate submission after an interruption. No second model
task or readiness prompt was used. Future paid tests require their own approval.

| Check | Observed result |
| --- | --- |
| Setup | Built CLI configured isolated workspace/profile/database and verified Codex authentication |
| Runtime | Codex CLI 0.169.0, Node 22.13.1, Go 1.27.4, Windows NT 10.0.26300.0 amd64 |
| Canonical session | `ses_fd2f06824cf4dcc73a0190d03626b0b9` |
| Native Codex session | `01a20709-3e39-7861-9f73-edde43fbfcee` |
| Persisted outcome | `codex`, `completed`, no error |
| Creation → update UTC | `2026-11-23T06:12:55.028813Z` → `2026-11-23T06:13:21.357936Z` |
| SSE subscription | Session was `starting`, at `06:12:55.0371519Z` |
| Events | Seven provider outputs; thread start, command/tool execution and turn completion observed |
| Terminal delivery | Exactly one completion event; stream closed normally |
| Exact output | `ORCHESTRATOR_MVP_OK.txt` contained `MVP_E2E_OK`, without newline |
| Workspace changes | Only the expected file, apart from pre-created temporary `.git` metadata |
| Inspection | CLI get, HTTP session and bounded HTTP workspace preview agreed |
| Windows cleanup | Job scope; authoritative/confirmed true; output not truncated; no termination request needed |
| Subscriber disconnect | A second SSE subscriber disconnected without cancelling execution |
| Late cancellation | Already-terminal response; completed status preserved |
| Shutdown/restart | Clean owned shutdown; same-database recovery skipped the completed session; one unchanged record, no replay |

Codex retained its existing `workspace-write` sandbox and `never` approval policy.
No unrestricted sandbox or lifecycle workaround was introduced. The public
terminal payload exposes cleanup facts, not a raw root exit code or Job handle;
no independent numeric exit code is invented here.

This establishes real Windows Codex execution, streaming, natural Job cleanup,
persistence and restart. Late cancellation is not an active-cancellation test;
controlled lifecycle and containment regressions cover that separately. It does
not certify all tools/models, adversarial workspace isolation, native conversation
resume, historical event replay or Claude/OpenCode/Hermes compatibility.

Sanitized evidence and the opt-in harness are outside Git under the directory
referenced by `%TEMP%/orchestrator-mvp-final-current.txt`. Ordinary tests/package
builds never require credentials or execute paid tasks.

## Final regression correction

The subsequent native Linux race run exposed a legal `starting` → `running`
transition rejected because its wall-clock timestamp preceded the persisted
session timestamp. The unrelated output-drain error was cleanup evidence, not a
reason to weaken the cancellation test. Injecting a backwards clock reproduced
the transition and native-reference persistence failures deterministically.

The lifecycle timestamp wrapper and native-reference update now retain the
previous `updated_at` when a nonzero wall clock moves backwards. Time may remain
equal until the clock catches up; the domain already permits equality. Zero
timestamps, illegal transitions and SQLite stale-update checks remain unchanged.
No provider outcome/cancellation policy, migration, ACP foundation or process
runtime was changed by this correction.

The real task above ran before this narrow clock-resilience correction. Its
normal forward-clock behavior remains identical; the correction was verified by
permanent regressions, ten repeated clock/cancellation tests, full host tests,
native Linux race tests and vet. No second paid task was run. Release archives
are rebuilt with the correction included and carry the actual source fingerprint.
