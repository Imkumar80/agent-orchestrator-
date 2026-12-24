# ADR 0012: Confirmed local onboarding and evidence-based readiness

Status: Accepted

## Context

The environment-only server and HTTP-client TUI already execute and monitor tasks.
They lack a resumable setup flow. HTTP liveness, executable registration, ACP
initialization, authentication and successful model use are different observations.
Productization must preserve provider lifecycle, single-daemon SQLite ownership,
explicit permissions and the shared supervisor.

## Decision

Add a versioned, user-confirmed local deployment profile; environment variables
continue to override it. Setup never collects credentials, installs agents or
submits model prompts. Provider-owned diagnostics use captured subprocesses and
the shared supervisor. Unsupported authentication checks report unknown.

`start` hosts the existing application in the foreground and connects the TUI
through HTTP. It reuses only a matching deployment fingerprint at an existing
endpoint, without claiming ownership of that daemon. Quitting an owned start
instance invokes normal graceful shutdown; independently started servers remain
running. Existing SQLite leases remain authoritative.

HTTP operational diagnostics report facts independently. Full readiness requires
every enabled provider's explicitly requested model test to have completed, plus
database/workspace checks. Model tests require a separate command, cost consent
and a real canonical task. An authenticated/initialized provider may accept an
ordinary user-submitted task while model readiness remains visibly unverified.
The generic ACP foundation and process supervisor are unchanged.

Workspace inspection is read-only, rooted with Go's os.Root and bounded. It does
not claim a file is a task result merely because it exists in the configured
workspace. Event replay remains unsupported. No database migration is needed.

## Consequences

Profiles can retain disabled drafts and multiple ACP definitions. Configuration
changes require a server restart. There is no credential store, interactive ACP
permission UI, agent installation, OS service installation or live configuration
mutation. Provider authentication support remains version-specific; unknown
providers can establish operational model evidence only through an explicit test.
Readiness evidence is in memory and must be re-established after daemon restart.

## Verification

See [productization](../productization.md) for fresh controlled-process, Windows,
Linux race and live-provider evidence boundaries. A working onboarding command
does not certify every listed provider or account's model entitlement.
