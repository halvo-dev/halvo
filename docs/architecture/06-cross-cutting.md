# 06 – Cross-cutting concerns

As of 2026-11-22 · Part of [Architecture v1](README.md)

## 1. Configuration

**Recommendation.**

- **Panel:** Bootstrap values (DB URL, listen address, public URL, path to the master key, log level) from flags and `HALVO_*` environment variables (flag > environment > default), set by the operator in the env file `/etc/halvo/halvo.env` (systemd `EnvironmentFile=`, `0640 root:halvo`; CLI subcommands read it with `--env-file`). Everything else in the DB (01 §9).
- **Daemon:** `/etc/halvo/halvod.env` (operator, `HALVOD_*`, same rules), `/var/lib/halvod/` (runtime, separate from the panel's `/var/lib/halvo/`, SPEC-0012 D53). There is no TOML operator file (SPEC-0012 D42, SPEC-0014 D52). The env files go through one bounded parser (`internal/shared/envfile`); unknown keys, duplicates and over-long values are an error at startup, not silently ignored.
- Never store secrets in plain text in config files: reference a file or a systemd credential (`LoadCredential=`).
- One `platform/config` package per binary; names and paths from a single constant (ADR-0016).

## 2. Secrets in the panel

**Recommendation.** Envelope encryption: A **master key** (32 bytes) lives outside the database (file 0600 or systemd credential; as a secret in Docker Compose). Data keys per record class, encrypted with the master key, contents with AES-256-GCM or XChaCha20-Poly1305, each with a key ID for rotation. Covers: restic passwords, OAuth client secrets, SMTP, DB host passwords, webhook secrets, TOTP seeds, panel signing key.

Consequence (already stated in ADR-0014): A DB backup without the master key is worthless; the installer must say so clearly and offer to back up the master key.

## 3. Observability

**Recommendation.**

- **Logs:** `log/slog` with JSON output, request ID and server ID as fields, redaction via typed `Secret` values. Since Go 1.26 there is `slog.NewMultiHandler` (e.g. console + file for the panel log view, P-BASE-06) ([Go 1.26 Release Notes](https://go.dev/doc/go1.26)).
- **Metrics:** Prometheus endpoint `/metrics` (panel and daemon, protected by a token). The most common approach for self-hosters; shipping a Grafana dashboard is v2.
- **Tracing:** OpenTelemetry for traces optionally via OTLP, **off** by default (v1 local, ADR-0002). Do not build in OpenTelemetry as mandatory for logs: the Logs API/SDK for Go is only a release candidate in 2026 ([OpenTelemetry blog](https://opentelemetry.io/blog/2026/go-logs-api-sdk-rc/)); the `otelslog` bridge can be added later.
- **Health:** `/health/live` (process is alive), `/health/ready` (DB, queue, scheduler heartbeat), `/health` with secret and details (P-BASE-05).

## 4. Releases, signatures and self-update

**Recommendation for building:**

- **GoReleaser** in GitHub Actions: reproducible builds (`-trimpath`, fixed build time), amd64/arm64, `.deb` packages, container image for the panel, **SBOM** (SPDX/CycloneDX), checksums ([GoReleaser: Signing](https://goreleaser.com/customization/sign/), [supply chain example](https://github.com/goreleaser/example-secure)).
- **Provenance:** GitHub Artifact Attestations / SLSA provenance and **keyless signing with Sigstore cosign** (identity = GitHub workflow), so anyone can publicly verify which commit a release comes from ([GitHub blog on SLSA 3 with Sigstore](https://github.blog/security/supply-chain-security/slsa-3-compliance-with-github-actions)).
- Pin actions by commit SHA, release workflow only on protected tags.

### E-05 – What does the self-update use to verify the signature? (**decided 2026-11-22: Option A, [ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md)**)

| Option | What happens |
|---|---|
| **A: Own Ed25519 release key (minisign format) + Sigstore in addition** (recommendation) | The self-update of panel and daemon verifies a minisign signature over the release manifest against public keys **built into the binary** (two slots for rotation). Works offline and without depending on Sigstore infrastructure, small verification code. Sigstore/attestations are added on top for transparency. Mandatory: the private key is kept offline by Jonas (e.g. hardware token); release signing is a manual step that no agent can perform. |
| B: Sigstore only (keyless) | No key to manage. But the self-update must build in `sigstore-go` with a TUF trust root and transparency log verification (more code, network dependency); a compromised release workflow can produce valid signatures. |
| C: minisign only | Simple, but no public provenance verification for users. |

Outlook: Go 1.27 includes ML-DSA (post-quantum signatures, FIPS 204) in the standard library ([Go 1.27 Release Notes](https://go.dev/doc/go1.27)). The manifest format should allow multiple signatures so that an ML-DSA signature can later be added alongside Ed25519.

**Self-update flow (P-BASE-07, D-SYS-10):** update check (can be disabled) → load manifest and verify signature → preflight (space, permissions, version, platform) → maintenance mode → `pg_dump` → place new binary alongside → migrations (expand/contract, 01 §4) → atomic switch via `rename` + restart via systemd → health check → on failure restore old binary and dump. Timeouts for every step. In Docker deployments: only a notice + command (README, risk 3).

## 5. Installation and packages

**Recommendation.**

- **Panel:** One-command install, native as a systemd service from `.deb`, PostgreSQL 18 from PGDG, then setup wizard in the browser ([ADR-0021](../decisions/0021-one-command-install-panel-native.md), details in [09](09-installation.md)). Docker Compose as a second, documented path (P-BASE-11).
- **Daemon:** `.deb` from a **signed APT repository** (Ubuntu/Debian LTS), plus a short install script that only sets up the repository. This also allows updates via `apt`; the self-update uses the same signed artifacts.
- PostgreSQL version: 18 as the default in the Compose file. PostgreSQL 19 has been available since 2026-11-19 ([PostgreSQL 19 Release](https://www.postgresql.org/about/news/postgresql-19-released-3449/)); test it in CI as well, make it the default only after a few patch releases.

## 6. Dependencies and licenses

- Only licenses compatible with AGPL-3.0 (MIT, BSD, Apache-2.0, MPL-2.0, ISC). The allowed licenses and the components chosen so far are listed in [docs/licenses.md](../licenses.md). CI check with `go-licenses` or `license-checker` for npm.
- Wings/Pterodactyl code (MIT) only with license notice, **no Pelican panel code** (ADR-0015).
- Renovate for updates, grouped and with automated tests; security updates immediately.

## 7. Test strategy

| Level | Tool | Mandatory for |
|---|---|---|
| Unit | `go test`, table tests; Vitest | everything |
| Fuzzing | Go-native fuzzing | path resolution, archives, config parsers, egg import, token verification |
| Time-dependent | `testing/synctest` (stable since Go 1.25, Go 1.27 with `synctest.Sleep` and in-memory network in `httptest`) ([Go 1.25](https://go.dev/doc/go1.25), [Go 1.27](https://go.dev/doc/go1.27)) | state machines, throttle, timeouts, reconnect |
| Integration DB | **testcontainers-go** with PostgreSQL, snapshot/restore per test for speed ([module docs](https://golang.testcontainers.org/modules/postgres)) | every sqlc query, every migration, migration rollback test |
| Integration daemon | real Docker on the CI runner, real containers (small test image), real restic | lifecycle, hardening (test checks the flags that are set), backup/restore |
| Contract | `oasdiff` (OpenAPI), `buf breaking` (Proto), generated code must be up to date | every PR |
| E2E | Playwright against a Compose stack with a real daemon, axe-core | core flows per milestone |
| Security | `govulncheck`, `staticcheck`, `gosec`, CodeQL, file sandbox attack corpus | every PR |

**Local Docker exposure (residual).** The panel's test PostgreSQL publishes only on `127.0.0.1` (TASK-0039), but testcontainers-go v0.45.0 has no host-IP setting for its Ryuk reaper: every test run publishes Ryuk's control port on `0.0.0.0` and `[::]`. Ryuk holds no credentials, but it removes every container matching the label filters a client sends, so a host on the local network can make it delete containers on the developer's Docker. Mitigation on a developer machine: set the dockerd default bind address, `{"ip": "127.0.0.1"}` in `~/.orbstack/config/docker.json` on OrbStack (`/etc/docker/daemon.json` with plain dockerd), and restart the Docker engine. Ports a test publishes without a host IP then bind to loopback only.

Quality gates per PR: lint, unit, affected integration tests, contract check, race detector, license check, import boundaries. For the security-critical paths (`internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/clientip`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`; AGENTS.md §6, S-16) additionally minimum coverage and a mandatory review by Jonas or, where he delegates it, by the coordinating agent (section 8).

## 8. Security process

- `SECURITY.md` and **GitHub Private Vulnerability Reporting** from the first public commit; state response times.
- **Threat model:** [threat-model.md](threat-model.md): trust boundaries browser/panel, panel/node, node/container, node/backup target; STRIDE per boundary; every spec references it.
- Branch protection, signed commits, mandatory CI. Since Jonas reviews alone: mark the security-critical paths from 06 §7 (S-16) via `.github/CODEOWNERS`. In solo mode this is a process rule, and he may delegate the review to the coordinating agent ([ADR-0045 §6](../decisions/0045-residual-risks-and-threat-narrowing-v1.md)).
- OpenSSF Scorecard in the public repo as a self-check.
