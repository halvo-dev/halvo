# 01 – Panel Backend

As of: 2026-11-22 · Part of [Architecture v1](README.md)

## 1. Structure: modular monolith

**Recommendation.** One Go binary `halvo` with three roles that run via flag or subcommand: `serve` (HTTP API + served SPA), `worker` (jobs, scheduler) and `all` (default for small installations: both in one process). Plus CLI commands (`user create`, `user 2fa-disable`, `node …`, `migrate`, P-BASE-10) in the same binary.

Internally the panel is split into **modules by domain**. Each module has:

- `internal/panel/<module>/` with `service.go` (the module's public Go interface), `store/` (sqlc queries, own tables only), `http/` (handlers that implement the generated interfaces), `jobs/` (River workers).
- Access to other modules **only through their service interface**, never to other modules' tables or `store/` packages. Enforced by linter (`depguard`/import rules in CI) and by Go `internal/` packages.

| Module | Content (parity IDs) |
|---|---|
| `auth` | Users, login, sessions, password reset, MFA, passkeys, OAuth, API keys, SSH keys (P-AUTH-*) |
| `authz` | Permission catalog, admin roles, subuser permissions, one central check (P-PERM-*) |
| `infra` | Nodes, enrollment, allocations, tags, DB hosts, backup targets, mounts (P-INFRA-*) |
| `eggs` | Halvo egg format, import, index (P-EGG-*) |
| `servers` | Server lifecycle, desired state, build/startup, deployment, transfer control (P-SRV-*) |
| `nodelink` | Control channel to the daemon, command outbox, event intake (P-API-03, see 02) |
| `backups` | Backup metadata, locks, rotation, restore jobs (P-UI-07, D-BACKUP-06) |
| `schedules` | Schedules and tasks (P-UI-08) |
| `gamedb` | Databases for game servers on DB hosts (P-UI-06, P-SRV-09) |
| `activity` | Activity and audit log (P-CROSS-01/02) |
| `notify` | Mail, in-app, webhooks (P-CROSS-03/04, P-UI-15/16) |
| `settings` | Typed settings in the DB (P-BASE-04) |
| `system` | Health, panel logs, self-update, installer (P-BASE-03/05/06/07) |
| `platform` (shared within the panel) | DB pool, transactions, clock, config, crypto. IDs, error codes, tokens and the safe HTTP client come from `internal/shared` (`ids`, `errors`, `tokens`, `safehttp`; 07 §1) |

**Security-critical paths** (S-16, AGENTS.md §6): `internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/clientip`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`. In the panel these are the modules `auth`, `authz` and `platform/updates`.

**Why no microservice split:** one operator, one database, little load. Network boundaries would mostly add failure cases and operational overhead. What matters for agents is that a task touches exactly one module; we get that more cheaply with import boundaries.

### E-07 – One panel instance in v1? (**decided 2026-11-22: option A, [ADR-0026](../decisions/0026-panel-single-instance-stateless.md)**)

| Option | Consequence |
|---|---|
| **A: Officially one instance, but built stateless** (recommendation) | Sessions, jobs, rate limits, locks live in PostgreSQL; the control channel registry (which daemon is attached to which process) is the only thing a second instance will need later (e.g. via `LISTEN/NOTIFY`). No extra effort now. |
| B: Highly available from v1 | Multiple panel instances behind a load balancer officially supported: routing of daemon commands across instances, tests for it. Significantly more effort, no parity need (Pelican does not offer this). |
| C: One instance, state may live in memory | Simplest, but scaling later forces a rework. |

**Operators running more than one panel process** (outside the supported single instance, ADR-0026, e.g. behind a load balancer): v1 assumes that every panel process on the same database has the same listen addresses and ports (`HALVO_LISTEN`), public URL (`HALVO_PUBLIC_URL`) and database URL (`HALVO_DATABASE_URL`). The protected-tuple view that keeps game containers away from the panel and PostgreSQL is stored once per installation, not per process (SPEC-0007 D56, D71), so a process with a different listener or DSN leaves its own addresses unprotected on the nodes.

## 2. HTTP layer

**Recommendation.** Standard `net/http` with the routing of `ServeMux` (methods and path parameters since Go 1.22). No web framework such as Gin/Echo: the handlers are generated from the OpenAPI contract (E-02), middleware is a plain `func(http.Handler) http.Handler`.

Middleware chain (one place, per route group):

1. Request ID, panic recovery, structured logging with token masking
2. Security headers incl. **CSP without `unsafe-inline`**, HSTS, `frame-ancestors 'none'` (P-CROSS-05; missing in both reference projects)
3. **CSRF protection with `http.CrossOriginProtection`** (in the standard library since Go 1.25, checks Fetch Metadata `Sec-Fetch-Site`/`Origin`, needs no tokens) plus `SameSite=Lax` cookies ([Go 1.25 Release Notes](https://go.dev/doc/go1.25))
4. Authentication (session cookie **or** API key, never both evaluated at the same time)
5. Rate limit (token bucket per user/IP/route class, counters in PostgreSQL or in process, P-API-04)
6. Authorization in the handler via `authz` (not as middleware, because the resource must be loaded first → 404 instead of 403, P-PERM-04)

The SPA is served via `go:embed` from the same binary; `index.html` with a nonce-free CSP, all scripts as files.

## 3. API style and contract

**Fixed:** one API for the SPA and automation (ADR-0009). Parity requires a client API and an application API with OpenAPI docs (P-API-01/02/05).

**Recommendation on style:**

- REST with JSON, resources under `/api/client/…` (end users) and `/api/application/…` (admin/automation), one contract, two tags.
- **Errors per RFC 9457** (`application/problem+json`) with our own stable `type` catalog; correct codes 400/401/403/404/409/422/429.
- Public IDs: prefixed, time-sortable IDs (`srv_01J…`, TypeID style) based on UUIDv7. The IDs are **generated in Go** in `internal/shared/ids`, not by the database, so PostgreSQL 17 stays supported. PostgreSQL 18's native `uuidv7()` ([PostgreSQL 18 Release](https://www.postgresql.org/about/news/postgresql-18-released-3142/)) is not used as a column default. One ID form for everything (fixes "four ID schemes", D2).
- Lists: cursor pagination, `filter[...]`, `sort`, `include` only for documented relationships.
- Updates via `PATCH` (JSON Merge Patch), idempotent creation via the `Idempotency-Key` header for expensive actions (create server, backup).

### E-02 – How is the API contract created? (**decided 2026-11-22: option A, [ADR-0020](../decisions/0020-panel-api-openapi-first.md)**)

| Option | For | Against |
|---|---|---|
| **A: OpenAPI file first** (`contracts/openapi/`), Go server interfaces and TS client are generated (recommendation) | Fits "specs first". Frontend and backend agents work in parallel against the same contract reviewed by Jonas. Breaking changes detectable in CI via `oasdiff`. | YAML is long. Go generators lag behind on OpenAPI 3.1: oapi-codegen does not officially support 3.1 ([jvt.me, 05/2025](https://www.jvt.me/posts/2025/05/04/oapi-codegen-trick-openapi-3-1/)); so write 3.0.3 or use `ogen`. Check before the first spec task. |
| B: Code first with Huma v2 | Go types are the source, OpenAPI 3.1 is generated and committed to the repo ([huma.rocks](https://huma.rocks/)); less duplicate work, validation built in. | The contract only appears together with the code; parallel frontend work waits for the backend. Ties us to a smaller framework. |
| C: TypeSpec → OpenAPI | Very compact contract language, generates OpenAPI. | Additional toolchain, less agent experience, the generator problem from A remains. |

**TS client (recommendation for A):** `openapi-typescript` + `openapi-fetch` (types only, minimal runtime code) with a thin layer for TanStack Query. Alternatives with more generation: Hey API, Orval, Kubb ([comparison, dev.to](https://dev.to/nyaomaru/which-openapi-codegen-should-you-choose-openapi-typescript-vs-hey-api-vs-orval-vs-kubb-100p)).

## 4. Database access and migrations

**Fixed:** PostgreSQL only (ADR-0010).

**Recommendation:**

- **pgx v5** as driver and pool, **sqlc** generates typed Go functions from hand-written SQL. Rationale: SQL stays visible and reviewable, errors show up at generation time instead of at runtime, no ORM behavior that agents guess wrong. Comparisons from 2025/26 put sqlc ahead for PostgreSQL-only projects, GORM/ent for fast CRUD development ([Glukhov 2025](https://www.glukhov.org/post/2025/09/comparing-go-orms-gorm-ent-bun-sqlc/), [Encore 11/2026](https://encore.dev/articles/gorm-vs-sqlc)). Dynamic filters (admin lists) via a small, tested query builder in the `platform` module, not via string concatenation.
- **PostgreSQL version:** at least 17, 18 recommended (asynchronous I/O). All v1 SQL must run on PG 17: PG 18-only features (`uuidv7()`, `RETURNING OLD/NEW`, `WITHOUT OVERLAPS`, virtual generated columns) are optional when PG ≥ 18 and not used in v1 SQL (08). IDs come from Go (§3).
- **Schema per module** (`auth.users`, `servers.servers` …): makes module boundaries visible in SQL; foreign keys across schema boundaries are allowed, writes are not.
- **Migrations with goose** (SQL files, embedded in the binary, forward-only in production). Every migration follows **expand/contract**: version N adds, only N+1 removes. Reason: rollback during self-update (P-BASE-07) must work with the old binary against the new schema. CI tests "old binary against new schema".
- **States as real state machines** (P-SRV-04, D2 "catch-all column"): separate columns or enum + allowed transitions in Go, with check constraints in PG.
- **Activity log partitioned by month**; pruning = drop the old partition instead of a `DELETE` over millions of rows.
- Unique constraints for everything that is unique in the domain (allocation IP+port, primary allocation as one column on the server).

## 5. Background jobs and scheduler

**Recommendation: River** (Go job queue on PostgreSQL). Reasons: jobs are enqueued **in the same transaction** as the domain data (transactional outbox, solves P-SRV-03 and D2 "daemon calls inside DB transactions"), unique jobs, retries with backoff, periodic jobs, web UI available, MPL-2.0 license, active development (v0.51 in November 2026) ([GitHub riverqueue/river](https://github.com/riverqueue/river), [brandur.org/river](https://brandur.org/river)).

- **No Redis.** Queue, cache invalidation and locks run on PostgreSQL. One service less for operators.
- **User schedules** (P-UI-08) live in their own tables. A periodic River job (every 10–30 s) fetches due schedules with `FOR UPDATE SKIP LOCKED` and creates one unique job per run. That gives us a lock during the run, "next run" and manual runs without a second mechanism.
- **System jobs:** pruning (activity, webhooks), marking stuck backups/installations as failed, health checks, transfer batches (P-BASE-09).
- Every job that talks to the daemon carries a **command ID** and is idempotent (see 02 §5).

## 6. Authentication

**Recommendation:**

| Topic | Implementation |
|---|---|
| Sessions | Server-side in PG. Cookie `__Host-halvo_session`, `HttpOnly`, `Secure`, `SameSite=Lax`. Token = 256 bits of randomness, stored in the DB only as a SHA-256 hash. New session ID after login and after a permission change, absolute expiry + inactivity expiry, all sessions invalidated on password change (P-AUTH-01). |
| "Sudo mode" | Re-confirmation (password, passkey or TOTP) for sensitive actions: changing MFA, creating an API key, deleting the account, node enrollment. |
| Passwords | Argon2id (`golang.org/x/crypto/argon2`), length instead of composition rules, check against a bundled list of common passwords. NIST SP 800-63B-4 (final 2025) requires at least 15 characters when the password is the only factor, and 8 characters with MFA; no composition rules, no forced changes ([NIST SP 800-63B-4](https://pages.nist.gov/800-63-4/sp800-63b.html)). |
| Passkeys | `github.com/go-webauthn/webauthn` ([pkg.go.dev](https://pkg.go.dev/github.com/go-webauthn/webauthn)); discoverable credentials, login without username possible (P-AUTH-06). |
| TOTP | RFC 6238, 10 recovery codes (hashed), replay protection via the last used time step (P-AUTH-03). |
| Email MFA | One-time code, valid for 10 min, rate limit, only as a second factor (P-AUTH-04). |
| OAuth/OIDC | `golang.org/x/oauth2` + `github.com/coreos/go-oidc/v3`, always with PKCE, `state` and `nonce`. Built-in providers: generic OIDC plus Discord, GitHub, Google, Facebook, X, Bitbucket. **Note on Steam:** uses OpenID 2.0, not OAuth – its own small adapter. Linking by email only with a verified email (P-AUTH-07). |
| API keys | Format `halvo_<type>_<random>_<checksum>` (recognizable for secret scanners), only SHA-256 stored, constant-time comparison, IP/CIDR allowlist, permissions ⊆ the owner's permissions (P-AUTH-10, P-API-02, D1). |
| Captcha | Off, the built-in proof of work, Turnstile or reCAPTCHA v2; the last two with a hostname check, on login and password reset (P-AUTH-08). |
| Avatars | The picture a user uploads (`app.avatars.upload`), or the one of Gravatar or UI Avatars (`app.avatars.provider`); both off by default. The panel fetches it through `safehttp`, encodes it again and serves it under a random avatar ID to those who may see the user. A browser never contacts the service, and the service never gets an email address or a name. |
| Lockout | Exponential delay per account and per IP instead of a hard lock (prevents attackers from locking accounts out). |

## 7. Permission model (RBAC)

**Recommendation.** A **permission catalog** as the file `contracts/permissions.yaml` (group, action, description DE/EN, whether usable for subuser/admin/API key). Go constants and TS constants are generated from it (P-PERM-03 "one source for backend and frontend").

Three levels, one check:

1. **Root admin** (everything, the last root admin is protected).
2. **Admin roles:** a set of permissions `resource.action`, optionally limited to a set of nodes (P-PERM-02).
3. **Server access:** owner (everything on the server) or subuser with permissions `group.action` (P-PERM-03). You can only grant permissions you have yourself.

`authz.Check(ctx, subject, action, resource)` is the only place that decides. The subject is a user, an API key (intersection of key scopes and user permissions) or the system. The result is cached per request (P-PERM-06). No access → **404** if the user may not see the resource (P-PERM-04).

Permission changes create an event that immediately ends sessions on the daemon via the control channel (P-PERM-05, see 02 §6).

**Rejected for v1:** external policy engines (OpenFGA, Casbin, Cedar). Our model is small and fixed; an engine would be a second source of truth and harder to test.

## 8. Activity and audit log

**Recommendation.**

- One table `activity.events` (append-only for the application: the app's DB role has no `UPDATE`, `DELETE` only via partition drop), fields: time, actor (user/API key/system/daemon), event name from the catalog, subjects (several), batch ID, IP, properties (JSONB) (P-CROSS-01).
- Audit events (`audit:*`) for admin actions; redaction is type-based: fields marked as `Secret` in the code never go into the log (P-CROSS-02). No "search the JSON and hope".
- Visibility of IPs only with permission.
- Daemon events (SFTP, console) arrive batched via the control channel (D-ACT-01).

## 9. Settings

**Recommendation.** Bootstrap configuration (DB URL, listen address, path to the master key) from file/environment; all other settings typed in the DB (`settings` module), with an audit entry on save. A value from the environment locks the field in the UI (P-BASE-04). No writing to `.env`, no restart after saving (fixes Pelican pitfall D2).
