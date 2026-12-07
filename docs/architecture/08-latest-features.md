# 08 – Latest versions and features (as of 2026-11-22)

Part of [Architecture v1](README.md). What the current releases of the chosen technologies bring and what Halvo concretely uses from them. All sources retrieved on 2026-11-22.

## Backend and daemon

### Go 1.27 (August 2026) – [Release Notes](https://go.dev/doc/go1.27)

| New | Value for Halvo |
|---|---|
| Methods can have their own type parameters (generic methods) | Type-safe repositories/helpers without detouring through free functions |
| `encoding/json/v2` and `encoding/json/jsontext`: stricter defaults (rejects invalid UTF-8 and duplicate keys), significantly faster unmarshal | **Use** for egg import and all inputs: duplicate keys are a classic trick for bypassing validation |
| `crypto/mldsa` (post-quantum signatures, FIPS 204), also in TLS 1.3 | Build the release manifest so that an ML-DSA signature can be added later (06 §4) |
| HTTP/2 server with priorities per RFC 9218, `Server.MaxHeaderValueCount` | Additional limit against header floods at the daemon |
| `httptest.NewTestServer` with in-memory network for `testing/synctest`, `synctest.Sleep` | Reconnect, timeout and throttle tests without real waiting time |

### Go 1.26 (February 2026) – [Release Notes](https://go.dev/doc/go1.26)

| New | Value for Halvo |
|---|---|
| Green Tea garbage collector as default (10–40 % less GC overhead) | Daemon with many console streams benefits without code changes |
| Post-quantum key exchange (`SecP256r1MLKEM768` and others) on by default in TLS | Panel↔daemon TLS is hybrid PQ-protected without any effort |
| `crypto/hpke` (RFC 9180) | Candidate for envelope encryption of secrets (06 §2) |
| `slog.NewMultiHandler` | Logs to stdout and to the panel log view at the same time |
| Crypto functions ignore the `rand` parameter and always use a secure random source | One less class of bugs in key generation |
| Randomized heap base address on 64-bit | Hardening, especially if cgo (SQLite) were used; we use pure Go |

### Go 1.25 (August 2025) – [Release Notes](https://go.dev/doc/go1.25)

- `os.Root` greatly extended (`Rename`, `Symlink`, `Chmod`, `MkdirAll`, `RemoveAll` …) → foundation of the file sandbox (03 §4).
- `http.CrossOriginProtection`: CSRF protection via Fetch Metadata without tokens → panel middleware (01 §2).
- `testing/synctest` stable; `GOMAXPROCS` respects cgroup CPU limits.

### PostgreSQL 19 (2026-11-19) – [Release](https://www.postgresql.org/about/news/postgresql-19-released-3449/)

| New | Value for Halvo |
|---|---|
| `INSERT … ON CONFLICT DO SELECT` ("get or create" with `RETURNING`) | Idempotent creation (e.g. egg upsert on re-import) in one statement |
| `REPACK (CONCURRENTLY)` replaces `VACUUM FULL`/`CLUSTER` without locks | Maintenance of the activity tables without downtime |
| Improved scaling of `LISTEN/NOTIFY` | Important if we later coordinate multiple panel instances via `NOTIFY` (E-07) |
| Faster foreign key checks, planner improvements, JIT off by default | Free performance |
| SNI for TLS, warning for `md5` auth | Compose setup with `scram-sha-256` |

**Recommendation:** Because PG 19 is three days old and sqlc still has to learn the new syntax, **PostgreSQL 18 remains the default**, the **minimum stays PostgreSQL 17**, and 19 is also tested in CI. All v1 schemas and queries must run on PG 17; PG 18 and PG 19 features are not used in v1 SQL.

### PostgreSQL 18 (September 2025) – [Release](https://www.postgresql.org/about/news/postgresql-18-released-3142/)

PG 18-only SQL features are **optional when PG ≥ 18, not used in v1 SQL**, because the minimum is PG 17 (01 §4). Operational improvements (asynchronous I/O, planner) need no SQL and apply automatically.


- `uuidv7()` natively → optional when PG ≥ 18, not used in v1 SQL: public IDs are generated in Go (`internal/shared/ids`, 01 §3).
- Asynchronous I/O, skip scan on multicolumn indexes.
- `RETURNING OLD/NEW` → optional when PG ≥ 18, not used in v1 SQL. The audit log captures old values PG 17-compatibly: read the row with `SELECT … FOR UPDATE` in the same transaction before the `UPDATE … RETURNING`.
- Temporal constraints (`WITHOUT OVERLAPS`) → optional when PG ≥ 18, not used in v1 SQL; allocation uniqueness uses plain unique constraints (01 §4).
- Virtual generated columns → optional when PG ≥ 18, not used in v1 SQL. Planner statistics survive `pg_upgrade` (faster major upgrades for operators, no SQL needed).

### Docker Engine 29 (November 2025, currently 29.10) – [Release Notes](https://docs.docker.com/engine/release-notes/29/)

- Go SDK newly available as `github.com/moby/moby/client` and `…/api`; `github.com/docker/docker` deprecated → daemon uses the new module directly.
- Minimum API 1.44; containerd image store default on new installations; cgroup v1 deprecated; nftables experimental.

### restic 0.19 (June 2026) – [Blog](https://restic.net/blog/2026-06-09/restic-0.19.0-released/)

- `check` with snapshot filters → targeted restore tests per server repository (04 §5).
- `restore --ownership-by-name`.

### River (v0.51, November 2026) – [GitHub](https://github.com/riverqueue/river)

- Now "polyglot" (clients for Go, Java, JS, Ruby, Rust) and supports SQLite alongside PostgreSQL; what matters for us: transactional enqueue, unique and periodic jobs, River UI.

## Frontend

### React 19.3 (September 2026) and React Compiler 1.0 – [React blog](https://react.dev/blog)

- **View Transitions** → candidate for smooth transitions between server pages, with `prefers-reduced-motion`; not used in v1.
- **Trusted Types** support → enforced by the panel's CSP with the app's `halvo` policy (05 §3).
- Fragment refs.
- React 19.2 (October 2025) brought `<Activity>` (hide subtrees, keep state → console stays connected when switching tabs) and `useEffectEvent` ([React 19.2](https://react.dev/blog/2025/10/01/react-19-2)); v1 uses neither (audit WEB-14).
- React Compiler 1.0 stable since October 2025 → automatic memoization, fewer performance mistakes by agents; it skips unsupported functions silently, so `pnpm compiler:check` guards against new skips (05 §1).
- React has been under the React Foundation (Linux Foundation) since February 2026 – good for long-term viability.

### TypeScript 7.0 (July 2026) – [TypeScript blog](https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/)

- Compiler rewritten in Go, 8–12× faster builds, faster and more stable editor support.
- `strict` is the default; old options (`baseUrl`, `moduleResolution: node`, ES5) removed → no disadvantage for a new project.
- **Limitation:** no programmatic API before 7.1; run tools that need it in parallel via `@typescript/typescript6`.

### Vite 8 (March 2026) – [Vite blog](https://vite.dev/blog/announcing-vite8)

- Rolldown (Rust) as the only bundler, 10–30× faster builds according to the project; Oxc instead of Babel in the React plugin; built-in devtools.

### shadcn/ui (July 2026) – [Changelog](https://ui.shadcn.com/docs/changelog/2026-07-base-ui-default)

- New projects use Base UI instead of Radix as their foundation; Radix remains supported.

### xterm.js 6.0 – [Release](https://newreleases.io/project/npm/@xterm/xterm/release/6.0.0)

- New major version under `@xterm/xterm`.

## What we deliberately do not use (yet)

| New | Why not now |
|---|---|
| PostgreSQL 19 as minimum version | Too fresh, tools (sqlc) and distribution packages lag behind |
| OpenTelemetry logs for Go | only a release candidate ([Blog](https://opentelemetry.io/blog/2026/go-logs-api-sdk-rc/)) |
| ML-DSA for release signatures | Toolchain (minisign, Sigstore) does not support it widely yet; prepare the format |
| Tools based on the TypeScript 7 API | API only arrives with 7.1 |
| React Server Components | Halvo is an SPA without a Node server; also, there were two RSC security vulnerabilities in December 2025 ([React blog](https://react.dev/blog)) |
