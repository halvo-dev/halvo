# Decisions (ADRs)

One file per decision. A decision is never changed silently: whoever changes it creates a new ADR and sets the status of the old one to "superseded by ADR-XXXX".

**Precedence in case of conflicts:** ADR → product documents `docs/01`–`04` → parity list → code analyses of the reference projects (maintainer notes).

## Overview

| No. | Decision | Date | Status |
|---|---|---|---|
| [0001](0001-monorepo-as-source-of-truth.md) | Private GitHub monorepo is the source of truth | 2026-11-22 | accepted |
| [0002](0002-v1-fully-local.md) | v1 fully local, Halvo account/cloud sync after v1 | 2026-11-22 | accepted |
| [0003](0003-no-profile-export-in-v1.md) | No profile export/import in v1 | 2026-11-22 | accepted, amended by 0042 |
| [0004](0004-v1-pure-parity.md) | v1 = pure parity, Pro and Free extras in v2 | 2026-11-22 | accepted |
| [0005](0005-parity-baseline-pelican-1-0.md) | Baseline: Pelican 1.0 without plugins | 2026-11-22 | superseded by 0046 |
| [0006](0006-no-plugin-api-in-v1.md) | No public plugin API in v1, registries built in | 2026-11-22 | accepted |
| [0007](0007-own-daemon-not-wings-compatible.md) | Own Halvo Daemon in Go, not Wings-compatible | 2026-11-22 | accepted |
| [0008](0008-daemon-root-with-hardened-docker.md) | Daemon as root with hardened Docker, runtime interface | 2026-11-22 | accepted |
| [0009](0009-frontend-react-typescript-spa.md) | Frontend: React + TypeScript as SPA | 2026-11-22 | accepted |
| [0010](0010-panel-database-postgresql-only.md) | Panel DB PostgreSQL only | 2026-11-22 | accepted |
| [0011](0011-trust-model-ed25519.md) | Ed25519 tokens, daemon only verifies, node auth separate | 2026-11-22 | accepted |
| [0012](0012-own-egg-format-with-import.md) | Own egg format, import from Pterodactyl/Pelican | 2026-11-22 | accepted |
| [0013](0013-backups-with-restic.md) | Backups with restic in v1 (local + S3) | 2026-11-22 | accepted |
| [0014](0014-restic-key-management.md) | restic keys in the panel per server + admin recovery key | 2026-11-22 | accepted |
| [0015](0015-license-agpl-with-cla.md) | AGPL-3.0 with CLA | 2026-11-22 | accepted |
| [0016](0016-trademark-search-later.md) | Trademark search later | 2026-11-22 | superseded by ADR-0032 |
| [0017](0017-license-keys-plans-payment-deferred.md) | License keys, plans, payment deferred | 2026-11-22 | accepted |
| [0018](0018-no-throughput-test.md) | No throughput test, build directly | 2026-11-22 | accepted |
| [0019](0019-daemon-opens-control-channel-outbound.md) | Daemon opens the control channel to the panel outbound | 2026-11-22 | accepted |
| [0020](0020-panel-api-openapi-first.md) | Panel API contract as OpenAPI file first | 2026-11-22 | accepted |
| [0021](0021-one-command-install-panel-native.md) | One-command install with web wizard; panel native with PostgreSQL from PGDG | 2026-11-22 | accepted |
| [0022](0022-backup-deletion-protection-append-only-gateway.md) | Backup deletion protection via append-only gateway, only the panel deletes by snapshot ID | 2026-11-22 | accepted |
| [0023](0023-recovery-key-one-secret-per-repo.md) | One recovery secret, own recovery key per repository | 2026-11-22 | accepted |
| [0024](0024-release-signing-own-key-plus-sigstore.md) | Release signing with own Ed25519 key plus Sigstore | 2026-11-22 | accepted |
| [0025](0025-cgroup-v2-only.md) | Nodes with cgroup v2 only | 2026-11-22 | accepted |
| [0026](0026-panel-single-instance-stateless.md) | Panel in v1 a single instance, built stateless | 2026-11-22 | accepted |
| [0027](0027-isolation-against-other-tenants.md) | Isolation must hold against other, paying tenants | 2026-11-22 | accepted |
| [0028](0028-user-namespaces-default-on-new-nodes.md) | User namespaces default on freshly installed nodes | 2026-11-22 | accepted |
| [0029](0029-two-factor-for-admins-configurable.md) | Two-factor for admins configurable as in Pelican | 2026-11-22 | accepted |
| [0030](0030-outdated-container-runtime-warn-only.md) | On a known Docker/runc/kernel vulnerability, only warn | 2026-11-22 | accepted |
| [0031](0031-english-for-everything-in-the-repo.md) | Everything in the repository is written in English | 2026-11-22 | accepted |
| [0032](0032-product-name-halvo.md) | The platform is named "Halvo" | 2026-11-22 | accepted |
| [0033](0033-performance-benchmark-gate-against-wings.md) | Performance benchmark against Wings as a gate in M3 | 2026-11-23 | accepted |
| [0034](0034-disk-limits-bind-mount-with-project-quotas.md) | Disk limits via bind mount with project quotas, no loop volumes | 2026-11-23 | accepted |
| [0035](0035-userland-proxy-off-on-new-nodes.md) | Docker userland proxy off on freshly installed nodes | 2026-11-23 | accepted |
| [0036](0036-cpu-model-weight-burst-quota-as-ceiling.md) | CPU model: weight and burst, quota only as ceiling | 2026-11-23 | accepted |
| [0037](0037-jvm-heap-derived-from-container-limit.md) | JVM heap derived from the container memory limit | 2026-11-23 | accepted |
| [0038](0038-jvm-flags-generated-from-egg-runtime-field.md) | JVM flags generated from a `runtime: jvm` egg field | 2026-11-23 | accepted |
| [0039](0039-codegen-toolchain.md) | Generate contracts with isolated Go tools and strict catalogs | 2026-11-22 | proposed |
| [0040](0040-interview-decisions-2026-11-23.md) | Contract freeze after cross-review, approved licenses, image-pull host recommendation | 2026-11-23 | accepted |
| [0041](0041-download-host-get-halvo-dev-github-releases.md) | Releases are GitHub Release assets of the public repository behind https://get.halvo.dev | 2026-12-02 | accepted |
| [0042](0042-halvo-account-local-first.md) | Halvo account comes with Pro, local restore comes first | 2026-12-02 | accepted |
| [0043](0043-cloud-storage-slots-plus-quota.md) | Pro cloud storage is three parking slots plus a small backup quota | 2026-12-02 | accepted |
| [0044](0044-cloud-backup-key-random-passkey-emergency-kit.md) | Cloud backup key is random, unlocked by passkey, with an emergency kit | 2026-12-02 | accepted |
| [0045](0045-residual-risks-and-threat-narrowing-v1.md) | Residual risks and threat narrowing for v1 (2026-12-04) | 2026-12-04 | accepted |
| [0046](0046-v1-scope-full-visible-parity.md) | v1 scope is full visible parity with Pelican 1.0 and Pterodactyl 1.x | 2026-12-15 | accepted |
| [0047](0047-runtime-parity-narrowings.md) | Runtime and node parity under the isolation rules | 2026-12-15 | accepted |
| [0048](0048-egg-export-and-opt-in-integrations.md) | Egg export in three formats, and opt-in rules for third-party integrations | 2026-12-15 | accepted |

## Older decisions, still valid

From the product overview 01 (maintainer notes; made before 2026-11-22, not recorded as a separate ADR): backend and daemon in Go · container runtime Docker · Linux only (Ubuntu/Debian LTS officially) · monorepo with pnpm and Taskfile · handoff to agents via `AGENTS.md` and task files · specs first, automated tests as quality gates, review of the generated code · ChunkWatch merges into Halvo · TurboMC paused · no web shop · support via Discord/GitHub.

## Template

```markdown
# ADR-XXXX: Title as a statement

- **Status:** proposed | accepted | superseded by ADR-YYYY
- **Date:** YYYY-MM-DD
- **Decided by:** …

## Context
## Decision
## Rejected alternatives
## Consequences
```
