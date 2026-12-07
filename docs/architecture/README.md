# Halvo v1 – Technical Architecture (draft)

- **As of:** 2026-11-22 · **Status:** draft for review by Jonas
- **Applies to:** Halvo Panel and Halvo Daemon v1 (parity with Pelican 1.0 without plugins, [ADR-0005](../decisions/0005-parity-baseline-pelican-1-0.md))
- **Rank:** This draft is a proposal. It does not change any ADR. What Jonas decides here is recorded as a new ADR (from ADR-0019 on). Until then, the ADR wins in case of conflict.

## How to read this

Every section is marked:

- **Recommendation** – this is what I propose; unless Jonas objects, it counts as a working assumption for specs.
- **To decide (Jonas)** – a real fork in the road with options. These points have an ID `E-xx` and are asked as multiple-choice questions.
- **Fixed (ADR)** – already decided, only placed in context here.

Every statement about the state of the art has a source with retrieval date (all retrieved on 2026-11-22, list in [sources.md](sources.md)). The code analyses of the reference projects (maintainer notes, not in the public repository) are a reference and a bug list, **not a template**.

## Sub-documents

| File | Content |
|---|---|
| [01-panel-backend.md](01-panel-backend.md) | Structure, HTTP/API, database, jobs, auth, permissions, audit |
| [02-panel-daemon-contract.md](02-panel-daemon-contract.md) | Connection direction, protocol, enrollment, tokens, state reconciliation |
| [03-daemon.md](03-daemon.md) | Layout, Docker, hardening, file sandbox, SFTP, console, stats, transfers |
| [04-backups-restic.md](04-backups-restic.md) | restic integration, deletion protection (decided, ADR-0022), recovery key (decided, ADR-0023) |
| [05-frontend.md](05-frontend.md) | Build, routing, data fetching, UI, console, editor, i18n, accessibility |
| [06-cross-cutting.md](06-cross-cutting.md) | Configuration, secrets, observability, releases/self-update, installation, tests, security process |
| [08-latest-features.md](08-latest-features.md) | Latest versions (Go 1.27, PostgreSQL 19, React 19.3, TypeScript 7, Vite 8 …) and what Halvo uses from them |
| [09-installation.md](09-installation.md) | One-command install and setup wizard in the browser (requirement from Jonas, 2026-11-22) |
| [threat-model.md](threat-model.md) | Threat model v1: trust boundaries, STRIDE, lessons from reference-project CVEs, security rules S-01 to S-16 |
| [sources.md](sources.md) | All sources with date |

## System overview

```
                 Browser (React SPA)
                   │            │
     HTTPS (REST,  │            │  HTTPS/WSS directly to the node (data path):
     cookie session│            │  console, upload/download, backup download
                   ▼            ▼  with short-lived Ed25519 token (aud = node)
 ┌──────────────────────┐   ┌───────────────────────────────┐
 │ Halvo Panel (1 binary)│   │ Halvo Daemon (1 binary, root)  │
 │ ─ HTTP API + SPA     │◄──┤ ─ outbound ctrl channel (E-01)│
 │ ─ worker (River)     │   │ ─ Docker runtime (interface)  │
 │ ─ scheduler          │   │ ─ file sandbox, SFTP :2022    │
 │ ─ token signing      │   │ ─ console, stats, installer   │
 └─────────┬────────────┘   │ ─ restic (pinned binary)      │
           │                └──────┬─────────────┬──────────┘
           ▼                       ▼             ▼
      PostgreSQL              Docker Engine   Backup target
  (single source of truth)    (≥ 29, cgroup v2) (via append-only
                                               gateway, E-03)
```

## Guiding principles

1. **The panel is the single source of truth.** The daemon only holds derived state and reports observed state back (desired/actual with a generation counter, see 02).
2. **No network calls inside DB transactions.** Everything that concerns the daemon goes into the queue as a job in the same transaction (transactional outbox) and is idempotent.
3. **Contracts first.** OpenAPI (browser/automation ↔ panel), Protobuf (panel ↔ daemon), the permission catalog, the egg schema and WebSocket events live as files in `contracts/`. Code is generated from them. Contracts are changed only by a dedicated PR reviewed by Jonas.
4. **One way per problem.** One HTTP client with SSRF protection, one write path for files, one permission check, one fetch pattern in the frontend. This is the most important lesson from the reference projects (parity list D1–D3).
5. **Security-critical code is small, isolated and tested twice** (unit + fuzzing + attack corpus): file sandbox, archives, config parsers, token verification, SSRF.
6. **Modular monolith instead of microservices.** Two binaries (panel, daemon), internally cleanly split modules with enforced import boundaries. That helps agents more than network boundaries do.
7. **Boring, well-documented technology** that agents have a lot of training knowledge about, except where security demands something better.
8. **Names in one place** (binary names, paths, Go module), so that a rename stays cheap ([ADR-0016](../decisions/0016-trademark-search-later.md); the rename from Keel to Halvo followed in [ADR-0032](../decisions/0032-product-name-halvo.md)).

## Stack at a glance

| Area | Recommendation | Status |
|---|---|---|
| Backend/daemon language | Go ≥ 1.27 (generic methods, `encoding/json/v2`, `os.Root`) | Go fixed (01), version recommendation |
| Panel structure | Modular monolith, one binary (`halvo`) with API, SPA, worker | Recommendation |
| HTTP | `net/http` ServeMux (Go standard) + generated handlers | Recommendation |
| API style | REST + OpenAPI, spec first, TS client generated | **E-02** decided ([ADR-0020](../decisions/0020-panel-api-openapi-first.md)) |
| DB access | pgx v5 + sqlc, migrations with goose | Recommendation |
| PostgreSQL | ≥ 17 supported, 18 default, 19 (since 2026-11-19) also tested in CI; UUIDv7 IDs are generated in Go (`internal/shared/ids`), not with `uuidv7()` | PG fixed (ADR-0010), version recommendation |
| Jobs/queue | River (Postgres, transactional enqueue), no Redis | Recommendation |
| Auth | Server sessions in PG, passkeys (go-webauthn), TOTP, email MFA, OAuth2/OIDC | Recommendation |
| Permissions | Own permission catalog from `contracts/`, one `authz` module, no external policy engine | Recommendation |
| Panel ↔ daemon | Daemon opens the control channel outbound; ConnectRPC/Protobuf | **E-01** decided ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)); ConnectRPC recommendation |
| Browser ↔ daemon | WebSocket (console/events) + HTTP (files), Ed25519 JWT | Ed25519 fixed (ADR-0011) |
| Docker | Engine ≥ 29, Go SDK `github.com/moby/moby/client`, cgroup v2 only | **E-06** (cgroup v2) decided ([ADR-0025](../decisions/0025-cgroup-v2-only.md)); userns-remap default on new nodes ([ADR-0028](../decisions/0028-user-namespaces-default-on-new-nodes.md)) |
| File sandbox | `os.Root` + own operation layer, `openat2` where needed | Recommendation |
| Backups | restic binary (pinned), append-only gateway, deletion only by the panel per snapshot ID | **E-03**, **E-04** decided ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md), [ADR-0023](../decisions/0023-recovery-key-one-secret-per-repo.md)) |
| Frontend | Vite 8, React 19.3 + React Compiler 1.0, TypeScript 7, TanStack Router + Query, shadcn/ui (Base UI), Tailwind | React/TS fixed (ADR-0009), rest recommendation |
| Console / editor | xterm.js 6 / CodeMirror 6 | Recommendation |
| i18n | Lingui (ICU, extraction, CI check for missing strings) | Recommendation |
| Observability | `log/slog` JSON, Prometheus endpoint, OpenTelemetry tracing optional | Recommendation |
| Releases | GoReleaser, SBOM, signature for self-update | **E-05** decided ([ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md)) |
| Tests | go test + fuzzing, testcontainers-go, real Docker integration, Playwright + axe | Recommendation |

## Decisions on the draft (all made by Jonas on 2026-11-22, ADR-0019 to ADR-0026)

| ID | Question | Recommendation | Details |
|---|---|---|---|
| E-01 | Who opens the control connection panel ↔ daemon? | **Decided:** the daemon connects outbound ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)) | [02 §1](02-panel-daemon-contract.md#1-connection-direction) |
| E-02 | How is the panel's API contract created? | **Decided:** OpenAPI file first ([ADR-0020](../decisions/0020-panel-api-openapi-first.md)) | [01 §3](01-panel-backend.md#3-api-style-and-contract) |
| E-03 | How does Halvo protect backups against a compromised node? | **Decided:** append-only gateway, panel deletes per snapshot ID ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)) | [04 §3](04-backups-restic.md#3-deletion-protection-against-compromised-nodes-decided-adr-0022) |
| E-04 | How is the admin recovery key structured? | **Decided:** one secret, own key per repository ([ADR-0023](../decisions/0023-recovery-key-one-secret-per-repo.md)) | [04 §4](04-backups-restic.md#4-admin-recovery-key-decided-adr-0023) |
| E-05 | What are releases signed with for the self-update? | **Decided:** own key + Sigstore ([ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md)) | [06 §4](06-cross-cutting.md#4-releases-signatures-and-self-update) |
| E-06 | Officially support cgroup v2 only? | **Decided:** yes ([ADR-0025](../decisions/0025-cgroup-v2-only.md)) | [03 §2](03-daemon.md#2-docker-and-runtime-interface) |
| E-07 | Support the panel in v1 as a single instance only? | **Decided:** yes, built stateless ([ADR-0026](../decisions/0026-panel-single-instance-stateless.md)) | [01 §1](01-panel-backend.md#1-structure-modular-monolith) |
| E-08 | How does the panel run after the one-command install? | **Decided:** native + PostgreSQL from PGDG ([ADR-0021](../decisions/0021-one-command-install-panel-native.md)) | [09](09-installation.md) |

## Risks and tensions with earlier decisions

1. **Local backups and deletion protection are mutually exclusive.** A node with root privileges can always delete a repository on its own disk. For the target "local" (parity) there is no technical deletion protection, only a clear label in the UI. See 04 §3.
2. **Self-update with rollback (P-BASE-07) requires backward-compatible migrations.** A binary rollback does not help if the new version has already changed the schema. Solution: expand/contract migrations plus `pg_dump` before the update. This is a discipline every spec with a DB change must follow (06 §4).
3. **Self-update when the panel runs in Docker** (defused by ADR-0021: the default is native) does not work without access to the Docker socket. The panel should not get that. We meet parity there with an update notice + command (already in P-BASE-07).
4. **Large scope without a throughput test (ADR-0018).** Mitigation: first build a "walking skeleton" across all layers, then the file sandbox and egg import (07 §5).
5. **External dependencies despite "v1 local":** OAuth providers, captcha, webhooks, S3, egg index, update check. All are switched on by the operator; the update check must be possible to switch off.
6. **The browser talks directly to the node.** As with Wings, every node needs a publicly reachable port with a valid TLS certificate (ACME). This stays the case with E-01 too, because otherwise console and files would have to go through the panel.
7. **River is MPL-2.0.** MPL-2.0 can be combined with AGPL and does not change the CLA model; it is listed in the license list [docs/licenses.md](../licenses.md) (06 §6).
