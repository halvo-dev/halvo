# AGENTS.md – Rules for contributors and coding agents

These rules apply to every contributor, human or coding agent (Claude Code, Codex and others). In case of conflict, the ADRs in `docs/decisions/` take precedence over this file. If you find a conflict, report it in your pull request instead of resolving it on your own.

The section numbers are stable: code, comments and lint messages cite them (for example "AGENTS.md §6").

## 1. What Halvo is

Halvo is an open-source game server platform (panel + daemon), an alternative to Pterodactyl/Pelican, focused on Minecraft networks (Paper/Velocity). v1 = parity with Pelican 1.0 without plugins (ADR-0004, ADR-0005).

- Stack: Go (panel and daemon, one module), PostgreSQL, React + TypeScript (SPA), Docker. Details: `docs/architecture/`.
- License: AGPL-3.0 with a Contributor License Agreement (ADR-0015, `CONTRIBUTING.md`).

## 2. Read before working

1. The issue or pull request you work on.
2. The affected contracts in `contracts/` and the relevant parts of `docs/architecture/`, especially `docs/architecture/threat-model.md`.
3. If the target directory has its own `AGENTS.md`, it applies in addition (the nearest one wins on details, never against §6).

Specs and task files are maintainer notes and are not part of this repository. Code and comments cite them by ID only (`SPEC-0012 D21`, `TASK-0139`).

## 3. Commands

```bash
task gen      # Generate code from contracts/ (OpenAPI, Proto, permissions, error codes)
task lint     # Go, TS, import boundaries, repository checks
task test     # Unit and integration tests (testcontainers)
task e2e      # Playwright against panel + daemon
task attack   # Attack corpus and short fuzzing run
```

A pull request runs only the CI jobs and packages its change can affect; `main` runs everything, and a release needs a green full run on its commit. Security-critical paths (§6), migrations, the installer, CI files and lockfiles always run everything. Print the plan with `go run ./tools/ci/testselect plan -base origin/main` ([`docs/dev/ci.md`](docs/dev/ci.md)). A red `main` is fixed at once or reverted.

Before every pull request: `task gen lint test` green locally. Changes to the security-critical paths (§6) also need `task attack`.

Checks that need the maintainers' internal notes (specs, task files, release evidence) print `internal notes not present: <check> skipped` and pass; CI and maintainers run them in full.

## 4. Hard boundaries

- **Keep a pull request to one change.** Something else is broken? Open an issue, do not fix it on the side.
- **Never edit generated code** (`gen/`, `web/api-client/`, `web/ws-types/`, `web/permissions/`): change the contract in `contracts/` and run `task gen`. Contract changes are additive unless an ADR says otherwise; describe them in the pull request.
- **No new third-party package** without saying so in the pull request. The license must be AGPL-compatible and allowed in [`docs/licenses.md`](docs/licenses.md).
- **Import boundaries:** `internal/panel` and `internal/daemon` never import each other; both may only import `internal/shared` and `gen/`.
- **No domain state in Go variables** that must survive a restart. It belongs in PostgreSQL (panel) or the local daemon DB (ADR-0026).
- **No merge, no push to `main`, no release, no signing** by contributors or agents. Maintainers do that (ADR-0024).

## 5. What Halvo deliberately does not adopt

- **No Wings compatibility** (ADR-0007).
- **No code from the Pelican panel** (AGPL, third-party authors, no CLA). Not even reworded or "just the idea" line by line. Wings and Pterodactyl are MIT; take code from there only with a license notice and only after a maintainer agreed in the issue.
- Known bugs and "Do not adopt" items from `docs/parity/v1-parity-list.md` (sections D and E) must not be rebuilt.

## 6. Security rules (binding, ADR-0027)

Halvo must isolate servers of **other, paying tenants** on the same node from each other. The main attacker is a server owner or subuser running arbitrary code in their own container. Rationale and evidence: `docs/architecture/threat-model.md` §6.

| Rule | Summary (source and rationale: threat model §6) |
|---|---|
| S-01 | Every write API checks every changed field server-side via `authz.Check`. The frontend only hides things. Permission matrix tests generated from `contracts/permissions.yaml`. |
| S-02 | Data path tokens have a required field `scope`; every daemon endpoint requires exactly its own scope. Generated negative test per endpoint and scope. |
| S-03 | Permission change, subuser removal, password change, account deletion, suspension and server deletion create a revocation event; the daemon terminates running SFTP, WebSocket and download sessions. E2E test. |
| S-04 | Every RPC between daemon and panel is bound to the node identity; queries and reports about servers of other nodes are rejected. Negative test per RPC. |
| S-05 | Egg templating: the context contains only an allowlist of server values, never daemon config, tokens or secrets; substitution in a single pass, never recursive. Fuzz test with placeholders in variable values. |
| S-06 | Reserve disk space before writing, enforced in `internal/daemon/fs` for all write paths (API, SFTP, archive, installer output, restore); the daemon keeps a minimum reserve on the disk and stops writes before reaching it. |
| S-07 | Every parser for user-controlled data has size, depth and time limits (configs, archives, egg import, WebSocket messages). |
| S-08 | Daemon endpoints and SFTP: handshake and read timeouts, connection limits per IP and token, fuzzing of the protocol handlers. |
| S-09 | Never rate-limit with a global key; login lockouts per account and IP, time-limited. |
| S-10 | TOTP: store consumed time steps per user, reject reuse. Recovery codes are single-use. |
| S-11 | Check quotas (servers, databases, backups, allocations) in the same transaction with a row lock or constraint. Concurrency test. |
| S-12 | No injection: user values never become file paths, template or module names, or SQL without parameters. They are never passed as a shell argument; as an argument to an external program they come only after `--`, so they cannot become an option. Shell only in the container. |
| S-13 | Secrets have their own Go type that renders as `[redacted]` in slog, JSON and error messages; no request bodies in the log. CI check for log calls with password fields. |
| S-14 | The daemon checks the Docker, runc and kernel versions at startup and periodically against a signed, shipped vulnerability list and only warns (ADR-0030). |
| S-15 | Containers reach neither the host ports of the daemon/panel nor link-local metadata addresses; other outgoing traffic stays open. |
| S-16 | The security-critical paths (list below) change only with a maintainer's review (`CODEOWNERS`) and a green attack corpus. |

**One way per problem** (the most important lesson from the reference projects):

- Server files only via `internal/daemon/fs` (os.Root + openat2).
- Outbound HTTP only via `internal/shared/safehttp` (SSRF protection).
- Permissions only via `authz.Check`, permissions only from `contracts/permissions.yaml`.
- Tokens only via `internal/shared/tokens`.
- Errors to the outside only with codes from `contracts/errors.yaml`.
- No network calls inside DB transactions; daemon commands only via jobs (transactional outbox).

**Security-critical paths** (S-16, protected via `.github/CODEOWNERS`, checked by `tools/repocheck`): `internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/clientip`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`. This list is the source; the threat model (S-16), 01 §1, 03 §1 and 06 §7 repeat it unchanged.

Security measures are **never** turned off to get a test green (seccomp, AppArmor, cap-drop, no-new-privileges, limits, checks). Tests are never skipped or deleted to get green.

Found a vulnerability? Do not open a public issue; follow `SECURITY.md` or contact the maintainers privately.

## 7. Core requirement: installation

Installation and setup must be significantly simpler than with Pterodactyl/Pelican (ADR-0021):

- **One command** installs everything, including Docker and PostgreSQL; the operator installs nothing beforehand.
- After that, a **setup wizard in the browser**; no config file by hand.
- Every new feature that needs a setting gets a sensible default and a UI for it. It must never break the one-command path.
- Acceptance: fresh Ubuntu/Debian server → the first Minecraft server runs in under 10 minutes.

## 8. Code and tests

- Go: standard library first (`net/http`, `log/slog`), pgx + sqlc, goose migrations following expand/contract (backward-compatible for self-update rollback).
- Frontend: data fetching only via the generated client from `contracts/openapi/`; no `dangerouslySetInnerHTML` without a sanitizer.
- Every behaviour change has a test. Bugs get a failing test first.
- Tests are deterministic (no `sleep`, clocks via `testing/synctest` or an injected clock).

## 9. Pull requests

- One branch per change; small, scoped commits with Conventional Commit messages.
- In the pull request: what changed, which tests cover it, which security rules (§6) were touched, what is deliberately left open.
- Ambiguity → do not guess. State the assumption openly in the pull request, or ask in the issue first.
- Your first pull request asks you to accept the CLA (`CONTRIBUTING.md`).

## 10. Language

Halvo is an international project. Everything checked into this repository is written in **English**: documentation, ADRs, code, comments, identifiers, file and folder names, commit messages, branch names and PR titles and descriptions. The only exception is product content that is deliberately localized (UI translations).
