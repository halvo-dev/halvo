# Licenses of third-party components

Halvo Panel and Halvo Daemon are licensed under AGPL-3.0 with a CLA ([ADR-0015](decisions/0015-license-agpl-with-cla.md)). Every third-party component must have a license that can be combined with AGPL-3.0. This file is the license list that `AGENTS.md` §4 and the architecture draft refer to (06 §6).

## Allowed licenses

| License (SPDX) | Note |
|---|---|
| `MIT` | allowed |
| `BSD-2-Clause`, `BSD-3-Clause` | allowed |
| `Apache-2.0` | allowed (compatible with GPL-3.0 and therefore with AGPL-3.0) |
| `ISC` | allowed |
| `MPL-2.0` | allowed; file-level copyleft: changes to MPL files stay under MPL-2.0 (architecture README, risk 7) |
| `CC0-1.0` | allowed only for non-shipped tooling and data; not for shipped code (D83, coordinator on Jonas’s behalf after cross-review, 2026-11-23, TASK-0030) |
| `0BSD` | allowed; public-domain-equivalent permissive, AGPL-compatible; approved 2026-11-23 (decided by the coordinator on Jonas’s behalf, TASK-0030) |
| `PostgreSQL` | allowed; permissive, OSI-approved; may be redistributed (for example `pg_dump` in the panel image, SPEC-0012 D14, D46) when its copyright notice is kept (decided by the coordinator on Jonas’s behalf after the M6 readiness audit, 2026-11-25) |
| `OFL-1.1` | allowed only for font files bundled with the SPA (the console fonts of SPEC-0009 D25, ADR-0002); OFL-1.1 §2 lets them be bundled with any software if each copy carries the copyright notice and the license, which ships with the fonts (see TASK-0180 below); approved by the coordinator on Jonas’s behalf with the `new_dependencies` of TASK-0180, 2026-11-26 |
| `LGPL-2.1-or-later`, `LGPL-2.0-or-later` | allowed only for unmodified, dynamically linked system libraries in the panel image's `pg_dump` closure (glibc, keyutils; TASK-0113 below); the libraries stay replaceable and the source pointer ships with the image; approved by the coordinator on Jonas's behalf, 2026-11-26 |
| `Zlib`, `OLDAP-2.8`, MIT Kerberos (MIT-style), Cyrus SASL (BSD-style with attribution) | allowed only for the unmodified system libraries of the panel image's `pg_dump` closure (TASK-0113 below), each with its Debian copyright file shipped; permissive licenses whose notices travel with the image; approved by the coordinator on Jonas's behalf, 2026-11-26 |
| `Unlicense` | allowed; public-domain-equivalent permissive, OSI-approved, AGPL-compatible (like `0BSD`); first use `isbot@5.2.3` in the SPA (decided by the coordinator on Jonas's behalf under the license delegation, 2026-11-27, TASK-0165) |
| `GPL-2.0-only`, `GPL-2.0-or-later` | allowed only for the unmodified Debian packages of the daemon image (SPEC-0017 D14, TASK-0684 below); `halvod` starts these programs as separate processes and links none of their libraries; their source packages are part of every release; approved by Jonas, 2026-12-30 |
| `LGPL-2.1-or-later`, `X11`, `Beerware`, public domain, `BSD-3-Clause` with the PCRE2 exception, each in the daemon image | allowed only for the unmodified system libraries that the programs above load, each with its Debian copyright file shipped; approved by Jonas, 2026-12-30 |
| anything else | only after review by Jonas, then added here |

## Enforcement

`task license:audit` (`tools/licaudit`, TASK-0165) checks this policy on every pull request and push to `main` (`.github/workflows/release-gates.yml`): the Go module graphs of the root, release and generator modules (licenses read from each downloaded module's license files, SPDX expressions parsed, unknown grants fail closed), the production npm closure of the workspace, the benchmark bot closure and the pinned backup binaries. A transitive module that arrives with an update is therefore checked like a direct one. `task release:sbom` writes the source SPDX inventory with these concluded licenses; the per-tarball SBOMs of `tools/release` describe the binaries' embedded build information and leave Go module licenses as `NOASSERTION` on purpose, so that a second, diverging license normalizer does not exist (GA-06, TASK-0245).

Code from the Pelican panel is never allowed (AGPL, third-party authors, no CLA; AGENTS.md §5). Wings and Pterodactyl code (MIT) only with a license notice and only if the task file allows it.

## Security updates pinned by TASK-0188 (2026-11-27)

TASK-0189 / SPEC-0012 D58 also links `golang.org/x/net/idna` from
`golang.org/x/net v0.62.0` into the panel for canonical IDN origins. It uses
the same pre-cooldown release, upstream commit, `BSD-3-Clause` license and
content hash `h1:18ELalfM5+XNRwzM2nYqXsZQ9ByS1uhj2O/U7+5jqRY=` listed below;
the dependency was explicitly approved by the coordinator.

These updates apply only to modules with the GA-15 advisories; unrelated
feature updates remain outside this task. This section supersedes the
x/crypto and x/net pins and advisory status in the historical TASK-0012 and
TASK-0113 inventories below. Release times and upstream commit hashes were
checked against the Go proxy's exact-version `.info` metadata.
Every updated version predates the ADR-0039 cutoff of **2026-11-13**.
The latest x/crypto is v0.59.0; x/net v0.63.0 was released on 2026-11-17
and is only ten days old, so the fixed v0.62.0 remains the cooldown choice.
The module `LICENSE` files were inspected at the selected versions.
The `h1` values are Go module-content hashes, also recorded in the relevant
`go.sum` files; they are not hashes of the compressed download.

| Module | Version / release time (UTC) | Upstream commit | Module content hash | License / scope |
|---|---|---|---|---|
| `golang.org/x/crypto` | `v0.59.0`, 2026-11-11 07:23:42 | `6c966a7517bfc4fa0f268afb1fe663013ed932a5` | `h1:xS2jhqYbzNrpvkWP2YTDf4TJwBy3ykR03i8vFDxEc7c=` | `BSD-3-Clause`; main and release modules; addresses [GO-2026-5932](https://pkg.go.dev/vuln/GO-2026-5932) by removing the unsafe OpenPGP packages |
| `golang.org/x/net` | `v0.62.0`, 2026-10-27 19:00:16 | `3de643db506517b3e652a13cc0b56034cea6b8e6` | `h1:18ELalfM5+XNRwzM2nYqXsZQ9ByS1uhj2O/U7+5jqRY=` | `BSD-3-Clause`; explicit release-module pin (both graphs select this version); fixes [GO-2026-6866](https://pkg.go.dev/vuln/GO-2026-6866) and [GO-2026-6860](https://pkg.go.dev/vuln/GO-2026-6860) |
| `golang.org/x/term` | `v0.48.0`, 2026-11-09 16:29:12 | `91b12352ff53e31b89c322da2261ab29e7af83f1` | `h1:G6UU1eiSB8nl3DzeUGt7Mg+2SctI8tPS6Z5/mBt6cOk=` | `BSD-3-Clause`; transitive minimum of x/crypto, checksums in both modules |

**Unfixed advisory, retained pin.** `github.com/blakesmith/ar`
`v0.0.0-20190502131153-809d4375e1fb` (2019-05-02 13:11:53 UTC,
commit `809d4375e1fb`, module content hash
`h1:m935MPodAbYS46DG4pJSv7WO+VECIWUQ7OJYSoTrMh4=`, `MIT`, checked in
`COPYING`) remains the latest upstream version. [GO-2026-6905](https://pkg.go.dev/vuln/GO-2026-6905)
has no fixed version as of 2026-11-27. It affects `(*ar.Reader).Read` on
negative archive member sizes. The release tool imports ar through
`github.com/goreleaser/nfpm/v2/deb` v2.49.0; `deb.createDeb` uses
`ar.NewWriter` and `addArFile(*ar.Writer, ...)`, not the reader.
`govulncheck` v1.10.0, default symbol/callgraph analysis, run with
`-show verbose ./...` in `tools/release` on Go 1.27.4 reports **no symbol
vulnerabilities**, GO-2026-6905 only in **Package Results**, and no other
module advisories (exit 0). This is an unreachable vulnerable method,
not a claim that the dependency is fixed. Recheck this assessment if the
release tool or nfpm starts reading ar archives; upgrade when a reviewed fix
becomes available. The root module's `task vuln` also exits 0 and reports no
vulnerabilities.

## Components chosen so far

License checked in the component's own repository on **2026-11-23**, unless a pinned-version section below records a later check (license file, GitHub license detection). "Chosen in" names where the architecture picks the component; the version is fixed only when a task adds the dependency (`new_dependencies`).

| Component | Use | License | Source checked | Chosen in |
|---|---|---|---|---|
| River | job queue on PostgreSQL | `MPL-2.0` | https://github.com/riverqueue/river/blob/master/LICENSE | architecture 01 §5 |
| pgx | PostgreSQL driver | `MIT` | https://github.com/jackc/pgx/blob/master/LICENSE | architecture 01 §4 |
| go-sql-driver/mysql v1.10.1 | shipped MySQL/MariaDB host driver | `MPL-2.0` | https://github.com/go-sql-driver/mysql/blob/v1.10.1/LICENSE | TASK-0098, SPEC-0007 D14/D34 |
| filippo.io/edwards25519 v1.2.0 | shipped driver authentication dependency | `BSD-3-Clause` | https://github.com/FiloSottile/edwards25519/blob/v1.2.0/LICENSE | TASK-0098, SPEC-0007 D34 |
| sqlc | SQL → Go code generator | `MIT` | https://github.com/sqlc-dev/sqlc/blob/main/LICENSE | architecture 01 §4 |
| goose | migrations | `MIT` | https://github.com/pressly/goose/blob/main/LICENSE | architecture 01 §4 |
| restic | backups (pinned binary) | `BSD-2-Clause` | https://github.com/restic/restic/blob/master/LICENSE | ADR-0013, architecture 04 |
| restic rest-server | append-only gateway for disk targets | `BSD-2-Clause` | https://github.com/restic/rest-server/blob/master/LICENSE | ADR-0022 |
| rclone | append-only gateway in front of S3 (`rclone serve restic`) | `MIT` | https://github.com/rclone/rclone/blob/master/COPYING | ADR-0022 |
| ConnectRPC (connect-go) | panel ↔ daemon control path | `Apache-2.0` | https://github.com/connectrpc/connect-go/blob/main/LICENSE | architecture 02 §2 |
| go-webauthn | passkeys | `BSD-3-Clause` | https://github.com/go-webauthn/webauthn/blob/master/LICENSE | architecture 01 §6 |
| golang.org/x/sys (v0.50.0) | `openat2` and other syscalls in `internal/daemon/fs` | `BSD-3-Clause` | https://github.com/golang/sys/blob/master/LICENSE (mirror of go.googlesource.com/sys) | architecture 03 §4, TASK-0005 |
| React | UI library | `MIT` | https://github.com/facebook/react/blob/main/LICENSE | ADR-0009 |
| TanStack Query | server state | `MIT` | https://github.com/TanStack/query/blob/main/LICENSE | architecture 05 §1 |
| TanStack Router | routing | `MIT` | https://github.com/TanStack/router/blob/main/LICENSE | architecture 05 §1 |
| shadcn/ui | components (code copied into the repo) | `MIT` | https://github.com/shadcn-ui/ui/blob/main/LICENSE.md | architecture 05 §1 |
| Base UI | component foundation for shadcn/ui | `MIT` | https://github.com/mui/base-ui/blob/master/LICENSE | architecture 05 §1 |
| Lingui | i18n | `MIT` | https://github.com/lingui/js-lingui/blob/main/LICENSE | architecture 05 §1 |
| xterm.js | console | `MIT` | https://github.com/xtermjs/xterm.js/blob/master/LICENSE | architecture 05 §1 |
| CodeMirror 6 | file editor | `MIT` | https://github.com/codemirror/dev/blob/main/LICENSE | architecture 05 §1 |

## Versions pinned by TASK-0012 (milestone M1)

Checked on **2026-11-23** in the license file of the exact version (Go module cache, npm package) and in the upstream repository. Versions follow the ADR-0039 cooldown: the newest release at least 14 days old.

| Component | Version | License | Source checked | Use (chosen in) |
|---|---|---|---|---|
| golang-jwt | `github.com/golang-jwt/jwt/v5` v5.3.1 | `MIT` | `LICENSE` in the module; https://github.com/golang-jwt/jwt/blob/main/LICENSE | data-path tokens and node assertions, EdDSA only (SPEC-0001 D11) |
| coder/websocket | `github.com/coder/websocket` v1.8.15 | `ISC` | `LICENSE.txt` in the module; https://github.com/coder/websocket/blob/master/LICENSE.txt | console WebSocket (D10) |
| pgx | `github.com/jackc/pgx/v5` v5.12.0 | `MIT` | `LICENSE` in the module | PostgreSQL driver (01 §4) |
| River | `github.com/riverqueue/river`, `…/riverdriver/riverpgxv5`, `…/rivertype` v0.51.1 | `MPL-2.0` | `LICENSE` in each module | job queue (01 §5) |
| goose | `github.com/pressly/goose/v3` v3.29.0 | `MIT` | `LICENSE` in the module | migrations (01 §4) |
| sqlc | `github.com/sqlc-dev/sqlc` v1.31.1 | `MIT` | `LICENSE` in the module | SQL code generator, tool directive in `tools/gen/toolchain.mod` only (01 §4) |
| testcontainers-go | `github.com/testcontainers/testcontainers-go`, `…/modules/postgres` v0.45.0 | `MIT` | `LICENSE` in each module; https://github.com/testcontainers/testcontainers-go/blob/main/LICENSE | integration tests only (06 §7) |
| Moby client and API types | `github.com/moby/moby/client` v0.6.2, `github.com/moby/moby/api` v1.56.1 | `Apache-2.0` | `LICENSE` in each module; https://github.com/moby/moby/blob/master/LICENSE | Docker runtime in the daemon (03 §2) |
| modernc.org/sqlite | v1.62.0 | `BSD-3-Clause` (Go code); the transpiled SQLite C code is public domain, sqlite-vec `MIT` | `LICENSE`, `LICENSE-SQLITE`, `LICENSE-SQLITE_VEC`, `LICENSE-3RD-PARTY.md` in the module | local daemon store (03 §1) |
| golang.org/x/crypto | v0.58.0 | `BSD-3-Clause` | `LICENSE` in the module | Argon2id (01 §6) |
| oapi-codegen runtime | `github.com/oapi-codegen/runtime` v1.8.0 | `Apache-2.0` | `LICENSE` in the module; https://github.com/oapi-codegen/runtime/blob/main/LICENSE | parameter binding in the generated panel server (TASK-0007, ADR-0039; v1.9.0 and v1.9.1 are younger than 14 days) |
| oapi-codegen nullable | `github.com/oapi-codegen/nullable` v1.2.0 | `Apache-2.0` | `LICENSE` in the module; https://github.com/oapi-codegen/nullable/blob/main/LICENSE | nullable fields in generated types (TASK-0007) |
| go-jsonmerge | `github.com/apapsch/go-jsonmerge/v2` v2.0.0 | `MIT` | `LICENSE` in the module; https://github.com/apapsch/go-jsonmerge/blob/master/LICENSE | indirect, via oapi-codegen runtime |
| openapi-typescript | 7.13.0 | `MIT` | `LICENSE` in the package; https://github.com/openapi-ts/openapi-typescript | TS types from `contracts/openapi/`, dev only (01 §3, ADR-0020) |
| openapi-fetch | 0.17.0 | `MIT` | `LICENSE` in the package; https://github.com/openapi-ts/openapi-typescript | typed fetch client (01 §3, ADR-0020) |
| xterm.js | `@xterm/xterm` 6.0.0, `@xterm/addon-fit` 0.11.0 | `MIT` | `LICENSE` in each package; https://github.com/xtermjs/xterm.js/blob/master/LICENSE | console (05 §1) |
| Mock Service Worker | `msw` 3.0.4 | `MIT` | `LICENSE.md` in the package; https://github.com/mswjs/msw/blob/main/LICENSE.md | web tests, dev only (05 §1) |

**Transitive components.** Every indirect Go module that TASK-0012 adds to `go.mod` or `tools/gen/toolchain.mod` is listed with version and license under `new_dependencies` in TASK-0012 (90 modules: `MIT`, `BSD-2-Clause`, `BSD-3-Clause`, `Apache-2.0`, `ISC`, `MPL-2.0`, some under several of these). The new transitive npm packages in `pnpm-lock.yaml` (66, resolved with the same 14-day cooldown) are `MIT`, `ISC` or `Apache-2.0`, with two exceptions below.

**For review by Jonas** (outside the allowed list above, not yet approved):

- SQLite (inside `modernc.org/sqlite`): public domain dedication. **Approved by Jonas (ADR-0040).** Public domain is not a license in the list; it is compatible with AGPL-3.0.
- **Approved by Jonas (ADR-0040).** `argparse` 2.0.1 (npm, via `js-yaml` ← `@redocly/openapi-core` ← `openapi-typescript`): `Python-2.0`. Dev-time code generation only, never shipped in the SPA bundle or a binary. The PSF license is GPL-compatible.
- `type-fest` 4.41.0 and 5.10.0 (npm, via `msw`, types only): `(MIT OR CC0-1.0)`; Halvo uses it under `MIT`.

## Versions pinned by TASK-0021 (milestone M3, SPEC-0003)

Checked on **2026-11-23** in the license file and `package.json` of the exact version (Go module cache, installed npm package). Every version was released on or before 2026-11-09 (ADR-0039 cooldown; SPEC-0003 § Setup, S13). The npm packages are the complete closure of `@halvo/app`'s CodeMirror dependencies; `tools/deps` checks that `pnpm-lock.yaml` resolves exactly this list.

| Component | Version | License | Source checked | Use (chosen in) |
|---|---|---|---|---|
| pkg/sftp | `github.com/pkg/sftp` v1.13.12 | `BSD-2-Clause` | `LICENSE` in the module; https://github.com/pkg/sftp/blob/master/LICENSE | SFTP server in request-server mode (SPEC-0003 D12, D23) |
| kr/fs | `github.com/kr/fs` v0.1.0 | `BSD-3-Clause` | `LICENSE` in the module; https://github.com/kr/fs/blob/main/LICENSE | indirect, via `github.com/pkg/sftp` |
| CodeMirror state | `@codemirror/state` 6.7.6 | `MIT` | `LICENSE` in the package | editor state (SPEC-0003 D24, D39) |
| CodeMirror view | `@codemirror/view` 6.43.15 | `MIT` | `LICENSE` in the package | editor view |
| CodeMirror commands | `@codemirror/commands` 6.11.1 | `MIT` | `LICENSE` in the package | editing commands, history |
| CodeMirror language | `@codemirror/language` 6.13.1 | `MIT` | `LICENSE` in the package | language support, bracket matching |
| CodeMirror search | `@codemirror/search` 6.7.2 | `MIT` | `LICENSE` in the package | search |
| CodeMirror lang-json | `@codemirror/lang-json` 6.0.2 | `MIT` | `LICENSE` in the package | JSON mode |
| CodeMirror lang-yaml | `@codemirror/lang-yaml` 6.1.3 | `MIT` | `LICENSE` in the package | YAML mode |
| CodeMirror legacy-modes | `@codemirror/legacy-modes` 6.5.5 | `MIT` | `LICENSE` in the package | properties, TOML and shell modes |
| CodeMirror autocomplete | `@codemirror/autocomplete` 6.20.4 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/lang-yaml` |
| CodeMirror streamparser | `@codemirror/streamparser` 6.0.0 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/language` and `@codemirror/legacy-modes` |
| @lezer/common | `@lezer/common` 1.5.5 | `MIT` | `LICENSE` in the package | transitive; pinned by override (1.5.6 of 2026-11-20 fails the cooldown) |
| @lezer/highlight | `@lezer/highlight` 1.2.5 | `MIT` | `LICENSE` in the package | transitive |
| @lezer/lr | `@lezer/lr` 1.4.12 | `MIT` | `LICENSE` in the package | transitive |
| @lezer/json | `@lezer/json` 1.0.3 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/lang-json` |
| @lezer/yaml | `@lezer/yaml` 1.0.4 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/lang-yaml` |
| @marijn/find-cluster-break | `@marijn/find-cluster-break` 1.0.4 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/state` |
| crelt | `crelt` 1.0.7 | `MIT` | `LICENSE` in the package | transitive |
| style-mod | `style-mod` 4.1.4 | `MIT` | `LICENSE` in the package | transitive; pinned by override (4.1.5 of 2026-11-17 fails the cooldown) |
| w3c-keyname | `w3c-keyname` 2.2.8 | `MIT` | `LICENSE` in the package | transitive, via `@codemirror/view` |

## Data pinned by TASK-0053 (SPEC-0006)

Checked on **2026-11-24** at the exact upstream commit. Only the word-list data
is embedded; no BIP-39 implementation or wallet seed derivation is imported.

| Component | Pin | License | Source checked | Use |
|---|---|---|---|---|
| BIP-39 English word list | `bitcoin/bips` commit `0d1b892ddb21c22def4af4541bfed7a2a3480e4a`, `bip-0039/english.txt` | `MIT` | [Pinned data](https://github.com/bitcoin/bips/blob/0d1b892ddb21c22def4af4541bfed7a2a3480e4a/bip-0039/english.txt), [BIP license declaration](https://github.com/bitcoin/bips/blob/0d1b892ddb21c22def4af4541bfed7a2a3480e4a/bip-0039.mediawiki#copyright), [committed license text](../internal/shared/recovery/LICENSE.bip39) | 24-word recovery secrets (ADR-0023, SPEC-0006 D77) |

The unmodified UTF-8/LF data file has SHA-256
`2f5eed53a4727b4bf8880d8f3f199efc90e58503646d9ff8eff3a2ed3b24dbda`.
[Source metadata](../internal/shared/recovery/wordlist.source.json) records the
immutable download URL, hash and license; the recovery tests verify them.

## Eggs bundled by TASK-0573

Checked on **2026-12-28** at the exact upstream commit. The files are data that the panel embeds and imports once; no code of the Pterodactyl panel is used.

| Component | Pin | License | Source checked | Use |
|---|---|---|---|---|
| 12 default eggs of Pterodactyl | `pterodactyl/panel` v1.15.3, commit `8fd1225e316c52b2b98a8706e3c35b5ecae01925`, `database/Seeders/eggs/` | `MIT` | [Pinned license](https://github.com/pterodactyl/panel/blob/8fd1225e316c52b2b98a8706e3c35b5ecae01925/LICENSE.md), [committed license text](../internal/panel/eggs/defaults/upstream/LICENSE.md) | eggs that every install gets (`eggs.Service.SeedBundled`) |

[SOURCES.md](../internal/panel/eggs/defaults/upstream/SOURCES.md) lists every file with its path and SHA-256; the tests of the package verify them. Eleven files are unmodified. In the Forge egg one condition of the install script and the name of the image that runs it are changed; SOURCES.md says what and why. The license text is embedded together with the eggs.

## Installed by the installer, not distributed

The one-command installer (SPEC-0012 D18, D22) installs these from their upstream repositories on the operator's host; Halvo does not bundle or redistribute them (decided by the coordinator on Jonas’s behalf after the M6 readiness audit, 2026-11-25).

| Component | Use | License | Source | Chosen in |
|---|---|---|---|---|
| PostgreSQL 18 (PGDG) | panel database on the panel host | `PostgreSQL` | https://www.postgresql.org/about/licence/ | SPEC-0012 D18, TASK-0117 |
| Docker CE | container runtime on nodes, only if absent | `Apache-2.0` | https://github.com/docker/docker-ce/blob/master/LICENSE | SPEC-0012 D22, TASK-0117 |

The scripts install Docker CE as `docker-ce`, `docker-ce-cli` and `containerd.io` (`containerd`, `Apache-2.0`) and PostgreSQL as `postgresql-18` and `postgresql-client-18`, each in the version the upstream repository serves at install time. Both repositories are added with their signing keys pinned inside the scripts (PGDG `B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8`, Docker `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`; public keys, no code). From the distribution itself the scripts install only `ca-certificates`, `curl` and `openssl` when they are missing (TASK-0117).

## Non-shipped shell test helpers (SPEC-0012)

`bats-support` and `bats-assert` (`CC0-1.0`) are allowed as non-shipped shell test helpers of the installer tests (TASK-0117), under the `CC0-1.0` rule above (decided by the coordinator on Jonas’s behalf after the M6 readiness audit, 2026-11-25). TASK-0117 records their exact versions.

**Recorded by TASK-0117:** the installer tests (`deploy/install/test/`) use only bats-core and their own helpers; `bats-support` and `bats-assert` are not used, so no version is pinned. bats-core is the distribution package of each test container, installed at test time and never shipped:

| Package | Version | License | Used by |
|---|---|---|---|
| `bats` (bats-core) | Ubuntu 24.04 `1.10.0-1`, Ubuntu 26.04 `1.13.0-1`, Debian 12 `1.8.2-1`, Debian 13 `1.11.1-1` | `MIT` (https://github.com/bats-core/bats-core/blob/master/LICENSE.md) | `bats deploy/install/test` in a container per distribution (SPEC-0012 AC-07, D36) |

## Test-only fixtures of SPEC-0012 (not distributed)

Container images that only tests run; Halvo never bundles, ships or redistributes them (SPEC-0012 D36, D46(7)). Both are pinned by digest where they are used.

| Image | Version and digest | License | Used by | Chosen in |
|---|---|---|---|---|
| Pebble (Let's Encrypt ACME test CA) | `ghcr.io/letsencrypt/pebble:2.8.0@sha256:d9080f68f6cb6af8d82134ab26de0aaaf312ac9cba42aecc6d3aede6cb63007b` | `MPL-2.0` (https://github.com/letsencrypt/pebble/blob/main/LICENSE) | `go test -tags halvo_acme ./internal/panel/tlsacme/ ./internal/shared/acmecert/... ./internal/daemon/platform/` (the panel's and the daemon's ACME clients against their real TLS-ALPN-01 and HTTP-01 listeners; `internal/shared/acmecert/acmetest` starts it) | TASK-0116, SPEC-0012 D52 |
| `halvo_systemd` test image (`ubuntu:24.04` plus Ubuntu archive packages `systemd`, `systemd-sysv`, `dbus`, `ca-certificates`, `curl`, `gnupg`, `util-linux`, `postgresql-common`) | base `ubuntu:24.04@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b`, built from `internal/panel/platform/updates/helper/testdata/systemd/Dockerfile` | mixed distribution licenses (Ubuntu archive packages, each under its own license; systemd `LGPL-2.1-or-later`) | `go test -tags halvo_systemd ./internal/panel/...` (the root update helper in a privileged systemd test container) | TASK-0114, listed by TASK-0116 |
| PostgreSQL 18 from PGDG in the `halvo_systemd` image (`postgresql-18`, `postgresql-client-18` 18.7-1.pgdg24.04+5, `libpq5` 19.0-2.pgdg24.04+1) | installed at image build time, PGDG key checked against fingerprint `B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8` | `PostgreSQL` | the same `halvo_systemd` tests (the installer's database source, SPEC-0012 D18) | TASK-0114 (coordinator msg_6de60b2dc1e9), listed by TASK-0116 |

## Maintenance

- A task that adds a dependency lists it with version and license under `new_dependencies` (AGENTS.md §4). If the component is not in the table yet, the task adds a row; a license outside the allowed list needs Jonas first.
- CI checks the licenses of the actual dependency tree (`go-licenses`, `license-checker` for npm; architecture 06 §6). This table does not replace that check, it records what was chosen and why it is allowed.

## Versions pinned by TASK-0030 (SPEC-0004)

Checked on **2026-11-23** in the exact npm release metadata and installed package manifests. These are standalone benchmark bot dependencies under `test/perf/bots`, never shipped with Halvo; the full closure and its release dates are listed in TASK-0030. All production dependency versions were released on or before 2026-11-09; the pnpm 12.21.0 package-manager toolchain is inherited unchanged from the root lockfile.

| Package | Version | Released (UTC) | License | Source checked |
|---|---|---|---|---|
| `@xboxreplay/xboxlive-auth` | `5.1.0` | 2025-08-25 | `Apache-2.0` | [Exact npm release](https://registry.npmjs.org/%40xboxreplay%2Fxboxlive-auth/5.1.0), installed package manifest/license |
| `buffer-equal-constant-time` | `1.0.1` | 2013-12-16 | `BSD-3-Clause` | [Exact npm release](https://registry.npmjs.org/buffer-equal-constant-time/1.0.1), installed package manifest/license |
| `ecdsa-sig-formatter` | `1.0.11` | 2019-01-25 | `Apache-2.0` | [Exact npm release](https://registry.npmjs.org/ecdsa-sig-formatter/1.0.11), installed package manifest/license |
| `ieee754` | `1.2.1` | 2020-10-27 | `BSD-3-Clause` | [Exact npm release](https://registry.npmjs.org/ieee754/1.2.1), installed package manifest/license |
| `minecraft-protocol` | `1.68.0` | 2026-08-27 | `BSD-3-Clause` | [Exact npm release](https://registry.npmjs.org/minecraft-protocol/1.68.0), installed package manifest/license |
| `mineflayer` | `4.39.0` | 2026-09-06 | `MIT` | [Exact npm release](https://registry.npmjs.org/mineflayer/4.39.0), installed package manifest/license |
| `moo` | `0.5.3` | 2026-02-27 | `BSD-3-Clause` | [Exact npm release](https://registry.npmjs.org/moo/0.5.3), installed package manifest/license |
| `railroad-diagrams` | `1.0.0` | 2015-03-09 | `CC0-1.0` | [Exact npm release](https://registry.npmjs.org/railroad-diagrams/1.0.0), installed package manifest/license |
| `rxjs` | `7.8.2` | 2025-02-22 | `Apache-2.0` | [Exact npm release](https://registry.npmjs.org/rxjs/7.8.2), installed package manifest/license |
| `semver` | `7.8.6` | 2026-11-02 | `ISC` | [Exact npm release](https://registry.npmjs.org/semver/7.8.6), installed package manifest/license |
| `tslib` | `2.9.1` | 2026-10-30 | `0BSD` | [Exact npm release](https://registry.npmjs.org/tslib/2.9.1), installed package manifest/license |
| `uri-js` | `4.4.1` | 2021-01-10 | `BSD-2-Clause` | [Exact npm release](https://registry.npmjs.org/uri-js/4.4.1), installed package manifest/license |
| `webidl-conversions` | `3.0.1` | 2016-01-04 | `BSD-2-Clause` | [Exact npm release](https://registry.npmjs.org/webidl-conversions/3.0.1), installed package manifest/license |

## Versions pinned by TASK-0098 (SPEC-0007)

The production driver is pinned to **v1.10.1**, released 2026-09-02: the newest
release at least 14 days old on 2026-11-24 (ADR-0039). v1.10.2 was released on
2026-11-17 and is inside the cooldown. Release dates were checked in the
[upstream release API](https://api.github.com/repos/go-sql-driver/mysql/releases).
The full module dependency closure is the following two modules, as declared
by the pinned driver's `go.mod`; the exact module `LICENSE` files were read.

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `github.com/go-sql-driver/mysql` | `v1.10.1` | `h1:arlSnNLq6a5yxGxV7qg9lF4j0C+KwD6NbQyKr9QL6ME=` | MPL-2.0 | [Pinned LICENSE](https://github.com/go-sql-driver/mysql/blob/v1.10.1/LICENSE), no MPL secondary-license exclusion |
| `filippo.io/edwards25519` | `v1.2.0` | `h1:crnVqOiS4jqYleHd9vaKZ+HKtHfllngJIiOpNpoJsjo=` | BSD-3-Clause | [Pinned LICENSE](https://github.com/FiloSottile/edwards25519/blob/v1.2.0/LICENSE) |

## Versions pinned by TASK-0150 (SPEC-0009)

The panel renders the TOTP QR code itself (SPEC-0009 D36) with **`rsc.io/qr`
v0.2.0**, the newest release (2017, far outside the 14-day cooldown of
ADR-0039). The module's `go.mod` declares no requirements, so the closure is
the module alone (its own `coding` and `gf256` packages; the cgo
`libqrencode` package of the module is not imported). The `LICENSE` file of
the pinned module was read on 2026-11-25 (SPEC-0009 D86).

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `rsc.io/qr` | `v0.2.0` | `h1:6vBLea5/NRMVTz8V66gipeLycZMl/+UlFmk8DvqQ6WY=` (go.mod `h1:IF+uZjkb9fqyeF/4tlBoynqmQxUoPfWEKh921coOuXs=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright (c) 2009 The Go Authors", 3-clause BSD); https://github.com/rsc/qr/blob/v0.2.0/LICENSE |

## Versions pinned by TASK-0082 (SPEC-0009)

Passkeys (SPEC-0009 D6, D47) use **`github.com/go-webauthn/webauthn`
v0.18.2** (released 2026-09-19, outside the 14-day cooldown of ADR-0039),
the library architecture 01 §6 chose. The table is the module's full
transitive build closure as `go mod tidy` resolved it on 2026-11-25; the
`LICENSE` file of every pinned module was read in the Go module cache on
that day (SPEC-0009 D86). `github.com/google/uuid` v1.6.0 (BSD-3-Clause)
and `github.com/golang-jwt/jwt/v5` v5.3.1 (MIT, listed above) were already
required and are shared, not new. `fxamacker/cbor` is also imported
directly, by the test-only software authenticator
`internal/panel/auth/webauthntest`. No metadata provider is configured, so
`go-webauthn/x/revoke` (reached only through the metadata package) never
makes an outbound call.

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `github.com/go-webauthn/webauthn` | `v0.18.2` | `h1:0BeftmEHU7i3Dv0VFwBtidy/ba37Vcdjvqst9EYu8Sk=` (go.mod `h1:hEXaOuLxvZ3zG9miZe3ehlyeVso9AtklXG+kTn36k+A=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright (c) 2025 github.com/go-webauthn/webauthn authors", 3-clause BSD) |
| `github.com/go-webauthn/x` | `v0.3.1` | `h1:1ff37z3XfmTTomkhlURgGizLIDyOvPgTt2t9nlzKLRo=` (go.mod `h1:ZInxAynYXfBPvvm5gzKZ7geBlL23K71xASMgohHl/Rg=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright (c) 2021-2023 github.com/go-webauthn authors", 3-clause BSD); secp256k1, ASN.1, revoke |
| `github.com/fxamacker/cbor/v2` | `v2.9.4` | `h1:xwjVlxEMR3S605oUlgBjKLTTeGFciYPGYCtF/35LKGo=` (go.mod `h1:vM4b+DJCtHn+zz7h3FFp/hDAI9WNWCsZj23V5ytsSxQ=`) | MIT | `LICENSE` in the module ("Copyright (c) 2019-present Faye Amacker") |
| `github.com/x448/float16` | `v0.8.4` | `h1:qLwI1I70+NjRFUR3zs1JPUCgaCXSh3SW62uAKT1mSBM=` (go.mod `h1:14CWIYCyZA/cWjXOioeEpHeN/83MdbZDRQHoFcYsOfg=`) | MIT | `LICENSE` in the module ("Copyright (c) 2019 Montgomery Edwards⁴⁴⁸ and Faye Amacker"); via cbor |
| `github.com/go-viper/mapstructure/v2` | `v2.5.0` | `h1:vM5IJoUAy3d7zRSVtIwQgBj7BiWtMPfmPEgAXnvj1Ro=` (go.mod `h1:oJDH3BJKyqBA2TXFhDsKDGDTlndYOZ6rGS0BRZIxGhM=`) | MIT | `LICENSE` in the module ("Copyright (c) 2013 Mitchell Hashimoto") |
| `github.com/google/go-tpm` | `v0.9.8` | `h1:slArAR9Ft+1ybZu0lBwpSmpwhRXaa85hWtMinMyRAWo=` (go.mod `h1:h9jEsEECg7gtLis0upRBQU+GhYVH6jMjrFxI8u6bVUY=`) | Apache-2.0 | `LICENSE` in the module (Apache License 2.0); the TPM attestation parser, never reached because Halvo refuses every attestation format but `none` before verification |
| `github.com/tinylib/msgp` | `v1.6.4` | `h1:mOwYbyYDLPj35mkA2BjjYejgJk9BuHxDdvRnb6v2ZcQ=` (go.mod `h1:RSp0LW9oSxFut3KzESt5Voq4GVWyS+PSulT77roAqEA=`) | MIT | `LICENSE` in the module ("Copyright (c) 2014 Philip Hofer", MIT text; portions BSD-3-Clause by The Go Authors); session-data codecs |
| `github.com/philhofer/fwd` | `v1.2.0` | `h1:e6DnBTl7vGY+Gz322/ASL4Gyp1FspeMvx1RNDoToZuM=` (go.mod `h1:RqIHx9QI14HlwKwm98g9Re5prTQ6LdeRQn+gXJFxsJM=`) | MIT | `LICENSE.md` in the module ("Copyright (c) 2014-2015, Philip Hofer"); via msgp |

`go.sum` additionally records the checksums of two test-only modules of these
dependencies, which are never compiled into Halvo: `github.com/google/go-tpm-tools`
`v0.3.13-0.20230620182252-4639ecce2aba` (the TPM simulator of go-tpm's tests,
Apache-2.0) and `go.uber.org/mock` `v0.6.0` (go-webauthn's tests, Apache-2.0).

## Versions pinned by TASK-0083 (SPEC-0009)

Identity providers (SPEC-0009 D13, D44, D57, D78, D85) use
**`golang.org/x/oauth2` v0.38.0** (released 2026-11-06; Discord and GitHub,
the code exchange with PKCE; only the root package and its `internal`
package are built) and **`github.com/coreos/go-oidc/v3` v3.21.0**
(released 2026-09-01; OIDC ID token verification) with its JOSE library
**`github.com/go-jose/go-jose/v4` v4.1.9** (released 2026-11-05; selected
above go-oidc's minimum v4.1.4). All three are outside the 14-day cooldown
of ADR-0039 on 2026-11-26. The table is the build closure `go mod tidy`
resolved on 2026-11-26; the `LICENSE` file of every pinned module was read
in the Go module cache on that day (SPEC-0009 D86). `x/oauth2`'s
`google` subpackages (and their `cloud.google.com/go/compute/metadata`
dependency) are not imported, so they are neither built nor recorded in
`go.sum`. D85: go-oidc v3.21.0 does **not** check `azp` (its `Verify`
checks only that `aud` contains the client ID), so Halvo checks it itself
(`internal/panel/auth/idp_adapters.go`); go-oidc also does not check
`iat` and allows 5 minutes on `nbf`, so Halvo checks `exp`, `iat` and `nbf`
with its own 60 s skew and calls go-oidc with `SkipExpiryCheck`.

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `golang.org/x/oauth2` | `v0.38.0` | `h1:uW7XQbcu1eoiQS7uMJvLOjPMl04bTbmY1VeRPxvbspI=` (go.mod `h1:IxwZNxUULJmpBFf9K/9NTMSIfZZuvuTy1gGxhigP/58=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright 2009 The Go Authors", 3-clause BSD) |
| `github.com/coreos/go-oidc/v3` | `v3.21.0` | `h1:wZo4Q9Pum8dYEj0eMUPrqR+kvuGkeUplbLpNCkBqoWM=` (go.mod `h1:DYCf24+ncYi+XkIH97GY1+dqoRlbaSI26KVTCI9SrY4=`) | Apache-2.0 | `LICENSE` in the module (Apache License 2.0); `NOTICE` ("CoreOS Project, Copyright 2014 CoreOS, Inc") |
| `github.com/go-jose/go-jose/v4` | `v4.1.9` | `h1:pKfeQkig1NmgK4hJrZYXLEYURXfoJB61Larw0uIW4gY=` (go.mod `h1:x4oUasVrzR7071A4TnHLGSPpNOm2a21K9Kf04k1rs08=`) | Apache-2.0 (the `json` subpackage BSD-3-Clause) | `LICENSE` in the module (Apache License 2.0); `json/LICENSE` ("Copyright (c) 2012 The Go Authors", 3-clause BSD, a fork of `encoding/json`); transitive of go-oidc (the `cipher` and `json` subpackages are built with it) |

## Versions pinned by TASK-0180 (SPEC-0009)

The console fonts of SPEC-0009 D25 ship with the SPA (ADR-0002: no external
font host). Checked on **2026-11-26** in the `package.json` and `LICENSE` of
each installed package and in the npm release metadata; every version is the
newest release and outside the 14-day cooldown of ADR-0039. None of them has
dependencies, so the closure is the four packages alone. Only the woff2 files
of the latin and latin-ext subsets in weights 400 and 700 are bundled
(`web/app/src/features/console/fonts/`); each family's chunk also carries the
package's `LICENSE` text (copyright notice and OFL-1.1, §2) next to its files.

| Package | Version | Released (UTC) | License | Copyright holder (font `name` ID 0) | Reserved Font Name | Source checked |
|---|---|---|---|---|---|---|
| `@fontsource/jetbrains-mono` | `5.3.0` | 2026-07-19 | `OFL-1.1` | "Copyright 2020 The JetBrains Mono Project Authors" | none declared | package `LICENSE` and the `name` table of all 4 bundled woff2 files agree; https://github.com/JetBrains/JetBrainsMono |
| `@fontsource/fira-code` | `5.3.0` | 2026-07-19 | `OFL-1.1` | "Copyright 2014-2020 The Fira Code Project Authors" | none declared | package `LICENSE` and the `name` table of all 4 bundled woff2 files agree; https://github.com/tonsky/FiraCode |
| `@fontsource/source-code-pro` | `5.3.1` | 2026-10-11 | `OFL-1.1` | "© 2023 Adobe (http://www.adobe.com/)" | **"Source"** | the `name` table of all 4 bundled woff2 files ("… with Reserved Font Name ‘Source’"); the package `LICENSE` wrongly names "Google Inc.", so the shipped license text is prefixed with the Adobe notice (`web/app/src/features/console/fonts/source-code-pro.ts`); https://github.com/adobe-fonts/source-code-pro |
| `@fontsource/ibm-plex-mono` | `5.3.0` | 2026-07-19 | `OFL-1.1` | "Copyright 2017 IBM Corp. All rights reserved." | none declared in the installed package or files | package `LICENSE` and the `name` table of all 4 bundled woff2 files agree; https://github.com/IBM/plex |

The copyright holders and Reserved Font Names were read on 2026-11-26 from the installed `LICENSE` files and from the `name` table (IDs 0, 13, 14) of each of the 16 bundled woff2 files. The files ship **unmodified** from the packages. Halvo must never re-subset, convert or otherwise modify them and ship the result under the original name: a Modified Version may not use a Reserved Font Name (OFL-1.1 §3), and Halvo treats every family's primary name that way, declared or not.

## UI fonts bundled with the SPA: Inter and Overpass Mono

The panel's UI faces ship with the SPA (ADR-0002: no external font host; the
CSP allows only `font-src 'self'`). Neither is an npm dependency: the files are
copied into the repository and shipped **unmodified**. The files of the earlier
faces (Archivo, Martian Mono and, since the Alpenglow design of 2026-12-25, the
sans family Overpass) are removed from the SPA.

- **Inter** (text and titles): the `latin` and `latin-ext` subsets with the
  optical-size and weight axes from the npm package
  `@fontsource-variable/inter` `6.0.0`
  (`files/inter-latin-opsz-normal.woff2`,
  `files/inter-latin-ext-opsz-normal.woff2`). Checked on **2026-12-25**: both
  files are byte-identical to the ones in the published package. They live in
  `web/app/src/assets/fonts/` (hashed by the build, served under `/assets/`).
  The licence text ships as `/fonts/OFL-inter.txt`, byte-identical to the
  package's `LICENSE`. That text says "Copyright 2020", the `name` table of the
  files "Copyright 2016"; both name The Inter Project Authors.
- **Overpass Mono** (code, logs, identifiers; TASK-0277): the variable WOFF2
  subsets that Google Fonts serves (`fonts.googleapis.com/css2`, `v21`),
  downloaded on **2026-11-30**: `latin` and `latin-ext` as published, plus a
  `symbols` file requested from the same API with `text=←→≤≥⟨⟩⌘` (signs the
  `latin` subset lacks). The `symbols` file (< 4 KB, which Vite would otherwise
  inline as a `data:` URI that the CSP blocks) lives in
  `web/app/public/fonts/`. The licence text (copyright notice and OFL-1.1, §2)
  ships as `/fonts/OFL-overpass.txt`, the upstream `ofl/overpassmono/OFL.txt`
  of https://github.com/google/fonts.

Checked by reading the `name` table (IDs 0, 1, 5, 13, 14) of each file. The
Inter subsets carry no licence entry there (IDs 13 and 14 are empty), so the
package's `LICENSE` and `package.json` are the evidence.

| Family | Files (SHA-256), size | Version (`name` ID 5) | License | Copyright holder (`name` ID 0) | Reserved Font Name | Source |
|---|---|---|---|---|---|---|
| Inter (opsz 14–32, wght 100–900) | `inter-latin.woff2` (`bedb874fcb5b396707b953520f0fd4d99072469dd2d7344fea970bc143075ebe`), 71,128 B; `inter-latin-ext.woff2` (`4b6ae2f269f2346af7670db77ee2291aa45b19410e562a168ee39802f411132f`), 130,108 B | 4.001 | `OFL-1.1` (package `LICENSE` and `package.json`) | "Copyright 2016 The Inter Project Authors (https://github.com/rsms/inter)" | none declared (name table and licence text) | https://github.com/rsms/inter, distributed as https://www.npmjs.com/package/@fontsource-variable/inter |
| Overpass Mono (wght 300–700) | `overpass-mono-latin.woff2` (`9b51e031ff0d2b244c3378f063ec81095b7bb516a8fe2099a0bbd3b65dc0cc50`), 21,968 B; `overpass-mono-latin-ext.woff2` (`923562ac019322d7c3ffecd87f52d18bff67dad14db94cc1604f4d0275e270e2`), 32,576 B; `overpass-mono-symbols.woff2` (`cd5503dec9eb19c5e487bbc63ff847ff4c60d7193e449e2af61d8cac8026c599`), 1,780 B | 4.000 | `OFL-1.1` (ID 14: https://scripts.sil.org/OFL) | "Copyright 2021 The Overpass Project Authors (https://github.com/RedHatOfficial/Overpass)" | none declared (name table and licence text) | https://github.com/RedHatOfficial/Overpass, distributed by https://fonts.google.com/specimen/Overpass+Mono |

The `OFL-1.1` row of the allowed licenses (bundled SPA fonts) covers them; no
npm or Go dependency was added. As for the console fonts, Halvo must not
re-subset or otherwise modify these files and ship the result under the
original names. The `@font-face` rules set `ascent-override`/`descent-override`
in CSS; that changes how the browser lays the font out, not the files.

The TASK-0259 design mockups keep their embedded Archivo and Martian Mono
(with the OFL license texts) as a historical record in the maintainers'
internal notes; they are not part of the SPA or of the public repository.

## Versions pinned by TASK-0092 (SPEC-0010)

The branding upload (SPEC-0010 D17, D32) decodes WebP logos with
**`golang.org/x/image` v0.48.0** (released 2026-11-09; only the `webp`
package and its `vp8`/`vp8l`/`riff` internals are built; PNG uses the
standard library). Its go.mod raises **`golang.org/x/text`** to v0.44.0
(released 2026-11-09), whose go.mod raises the indirect
**`golang.org/x/sync`** to v0.25.0 (released 2026-10-15). All three are
outside the 14-day cooldown of ADR-0039 on 2026-11-26; the `LICENSE` file of
each was read in the Go module cache on that day (SPEC-0009 D86).

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `golang.org/x/image` | `v0.48.0` | `h1:1AvuPcuoOTJpA7s4VZ5umrb90T3So0rkB/bSGmxkxik=` (go.mod `h1:mmtg64iqJKGqEgy+r13dfybl85tmxUd2lMnmaiSdWYY=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright 2009 The Go Authors", 3-clause BSD) |
| `golang.org/x/text` | `v0.44.0` | `h1:YItdp/mQNGnsmrgpcdA5yQ3bnRxCfo/Tj/iByGW9GGo=` (go.mod `h1:S4FR1waQ9LbjQTls97SyRjDaUUVkaM+cXwwuG/G+MwY=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright 2009 The Go Authors", 3-clause BSD); indirect, raised from v0.43.0 |
| `golang.org/x/sync` | `v0.25.0` | `h1:dJnifr0nMV8/SBnBvdo4eSGGnrc3O4FFx6IqvtLcmRs=` (go.mod `h1:sUUOizhqBxiL6pEWpqNLUiaJn1ShEbZ6BBqskPbjZm0=`) | BSD-3-Clause | `LICENSE` in the module ("Copyright 2009 The Go Authors", 3-clause BSD); indirect, raised from v0.24.0 |

## Versions pinned by TASK-0134 (SPEC-0014)

The egg config editor for `toml` (SPEC-0014 D17, D46) re-parses every
edited game-server TOML file with **`github.com/pelletier/go-toml/v2`
v2.4.3** (released 2026-07-05, outside the 14-day cooldown of ADR-0039 on
2026-11-26; the newest release, v2.4.3, is also the newest one older than
the cooldown). It is a production dependency under Jonas's license
delegation (D54) and is imported only in `internal/daemon/egg/configfile`;
there is no operator TOML (SPEC-0012 D42, SPEC-0014 D52). Its go.mod has no
requirements. The `LICENSE` file was read in the Go module cache on
2026-11-26.

| Module | Version | Module hash | License | Evidence |
|---|---|---|---|---|
| `github.com/pelletier/go-toml/v2` | `v2.4.3` | `h1:GTRvJQutkOSftxIFD5xw9aepkYNuPWmVJpffdDPYVpY=` (go.mod `h1:2gIqNv+qfxSVS7cM2xJQKtLSTLUE9V8t9Stt+h56mCY=`) | MIT | `LICENSE` in the module ("The MIT License (MIT)", "Copyright (c) 2021 - 2023 Thomas Pelletier") |

## Versions pinned by TASK-0576 (SPEC-0003)

The archive formats of SPEC-0003 D59 use three production modules, approved
by Jonas on 2026-12-16 (SPEC-0003 Q12). Checked on **2026-12-27**: the
release times come from the Go module proxy's `.info`, and all three are
outside the 14-day cooldown of ADR-0039. The license files were read in the
Go module cache. Only `internal/daemon/archive` imports them.

| Module | Version | Released (UTC) | Module hash | License | Evidence | Use |
|---|---|---|---|---|---|---|
| `github.com/ulikunitz/xz` | `v0.5.18` | 2026-11-29 | `h1:N5hrSL8tezzRkkJpxFtrPuyyHI18rRDtjN/lbDhuKT0=` | `BSD-3-Clause` | `LICENSE` in the module | xz reader and writer (tar.xz, `.xz`) |
| `github.com/klauspost/compress` | `v1.20.5` | 2026-11-19 | `h1:rJj5VjH4xQxbnLphg6eqUcDxRFCw1jpMdDY9qXlrwSs=` | `BSD-3-Clause AND Apache-2.0 AND MIT` | `LICENSE` in the module (one file for all parts) | zstd reader (tar.zst, `.zst`), package `zstd`; was v1.20.3, indirect through testcontainers |
| `github.com/dsnet/compress` | `v0.0.1` | 2019-03-06 | `h1:PlZu0n3Tuv04TzpfPbrnI0HW/YwodEXDS+oPKahKF0Q=` | `BSD-3-Clause` | `LICENSE.md` in the module | bzip2 writer (creating tar.bz2), package `bzip2` |

`github.com/dsnet/compress` has been dormant since 2019. Halvo uses only its
writer, over the tenant's own file bytes; bzip2 is read with the standard
library. Its unpruned `go.mod` adds the `go.mod` hashes (no source, never
compiled) of `github.com/dsnet/golib`, `github.com/klauspost/cpuid` v1.2.0
and of old versions of the other two modules to `go.sum`.

## Versions pinned by TASK-0577 (SPEC-0003)

The decoders for 7z and rar (SPEC-0003 D60) and what they need, approved by
Jonas on 2026-12-16 (SPEC-0003 Q12). Checked on **2026-12-28**: the release
times come from the Go module proxy's `.info`, all are outside the 14-day
cooldown of ADR-0039, and the Go vulnerability database has no entry for any
of these versions. The license files were read in the Go module cache. Only
`internal/daemon/archive/decoder` imports the two decoders, and it runs only in
the sandboxed process `halvod archive-helper`.

| Module | Version | Released (UTC) | Module hash | License | Evidence | Use |
|---|---|---|---|---|---|---|
| `github.com/bodgit/sevenzip` | `v1.6.5` | 2026-07-10 | `h1:7H7BxgmeX0j6UX42lH+KXQ92WgMQJ49DoocFdfHbCng=` | `BSD-3-Clause` | `LICENSE` in the module | 7z reader; direct |
| `github.com/nwaples/rardecode/v2` | `v2.4.6` | 2026-11-04 | `h1:ddDMXtry2leooYMOXn0F8RzCvt+9tfq6SpleiRRvS1o=` | `BSD-2-Clause` | `LICENSE` in the module | rar reader (rar 1.5 to 5); direct |
| `github.com/andybalholm/brotli` | `v1.3.0` | 2026-11-09 | `h1:IdkhjSe/+34U+fP7FSR2Q6Poj1hnHUa2GoWmzXJd6qY=` | `MIT` | `LICENSE` in the module | brotli inside 7z; was v1.2.7, direct since TASK-0012 |
| `github.com/bodgit/plumbing` | `v1.3.0` | 2022-11-18 | `h1:pf9Itz1JOQgn7vEOE7v7nlEfBykYqvUYioC61TwWCFU=` | `BSD-3-Clause` | `LICENSE` in the module | readers of sevenzip |
| `github.com/bodgit/windows` | `v1.0.1` | 2022-09-14 | `h1:tF7K6KOluPYygXa3Z2594zxlkbKPAOvqr97etrGNIz4=` | `BSD-3-Clause` | `LICENSE` in the module | file times of sevenzip |
| `github.com/hashicorp/golang-lru/v2` | `v2.0.7` | 2023-09-21 | `h1:a+bsQ5rvGLjzHuww6tVxozPZFVghXaHOwFs4luLUK2k=` | `MPL-2.0` | `LICENSE` in the module, no secondary-license exclusion | reader pool of sevenzip |
| `github.com/pierrec/lz4/v4` | `v4.1.33` | 2026-10-02 | `h1:GjG1TJ1V4IzKP8L96muuuDNpTwd7D+l2ccXrjAbe014=` | `BSD-3-Clause` | `LICENSE` in the module | lz4 inside 7z |
| `github.com/spf13/afero` | `v1.15.0` | 2025-09-08 | `h1:b/YBCLWAJdFWJTN9cLhiXXcD7mzKn9Dm86dNnfyQw1I=` | `Apache-2.0` | `LICENSE.txt` in the module | file interface of sevenzip |
| `github.com/stangelandcl/ppmd` | `v0.1.1` | 2026-05-23 | `h1:c25QazhlWUn5nmR1QOzafKhQxBicAr7GGCKER2aJ8H8=` | `MIT` | `LICENSE` in the module | PPMd inside 7z |
| `go4.org` | `v0.0.0-20260112195520-a5071408f32f` | 2026-01-12 | `h1:ziUVAjmTPwQMBmYR1tbdRFJPtTcQUI12fH9QQjfb0Sw=` | `Apache-2.0` | `LICENSE` in the module | package `readerutil` of sevenzip |

`github.com/pierrec/lz4/v4` is v4.1.33 and not the approved v4.1.27:
`github.com/pressly/goose/v3` v3.29.0 already requires v4.1.33 in the module
graph, and Go takes the higher version. `golang.org/x/sync` and
`golang.org/x/text`, which sevenzip needs as well, stay as they were pinned
before. `github.com/bodgit/sevenzip` v1.6.6 and v1.6.7 (2026-12-26) are under
the cooldown until 2027-01-09 and need modules that nobody approved yet.

No free tool writes rar, so the tests read archives from the test suite of
libarchive v3.8.12 (`BSD-2-Clause`), which are part of the repository and of no
build. Their origin, checksums and license text are in the
[README of the fixtures](../internal/daemon/archive/testdata/README.md).

## Versions pinned by TASK-0113 (SPEC-0012)

Release tooling only: nothing below is linked into `halvo` or `halvod`. Checked
on **2026-11-26** (ADR-0039 cooldown: the newest release at least 14 days
old; release times from the Go module proxy's `.info`, licenses from each
module's license file in the module cache).

### `tools/release` module (SPEC-0012 D37)

`tools/release` is a separate Go module whose `go.mod`/`go.sum` is its own
lockfile (D37); it builds the `.deb` packages with **nfpm v2.49.0** (MIT;
released 2026-11-12, 14 days before the check; v2.48.0 of 2026-10-12 is the
previous release) and imports `internal/shared/release` and
`internal/shared/binaries` of this repository through a `replace` of the root
module. Its module graph is the root module's graph (already listed above,
same versions; four test-only modules resolve higher in the tool graph:
`davecgh/go-spew`, `go.yaml.in/yaml/v3`, `gopkg.in/check.v1`,
`gopkg.in/yaml.v3`, all listed below or above with allowed licenses) plus the
following modules, which appear only in `tools/release/go.sum`. Every one was
released on or before 2026-11-12.

nfpm's OpenPGP signing path (`github.com/ProtonMail/go-crypto/openpgp`, linked
because nfpm's packagers import it; `github.com/ProtonMail/gopenpgp/v2`, graph
only) is unused: no key is configured and Halvo code never imports an OpenPGP
package (D46(1); `tools/release check` enforces it).

| Module | Version | Released | License | Use |
|---|---|---|---|---|
| `github.com/AlekSi/pointer` | `v1.2.0` | 2021-10-22 | `MIT` | linked into tools/release |
| `github.com/Masterminds/goutils` | `v1.1.1` | 2021-02-04 | `Apache-2.0` | linked into tools/release |
| `github.com/Masterminds/semver/v3` | `v3.5.0` | 2026-04-30 | `MIT` | linked into tools/release |
| `github.com/Masterminds/sprig/v3` | `v3.3.0` | 2024-08-29 | `MIT` | linked into tools/release |
| `github.com/ProtonMail/go-crypto` | `v1.5.2` | 2026-09-25 | `BSD-3-Clause` | linked into tools/release |
| `github.com/ProtonMail/go-mime` | `v0.0.0-20230322103455-7d82a3887f2f` | 2023-03-22 | `MIT` | module graph only (never compiled) |
| `github.com/ProtonMail/gopenpgp/v2` | `v2.10.0` | 2026-03-18 | `MIT` | module graph only (never compiled) |
| `github.com/abemedia/go-cfb` | `v0.2.0` | 2026-05-25 | `MIT` | module graph only (never compiled) |
| `github.com/anmitsu/go-shlex` | `v0.0.0-20200514113438-38f4b401e2be` | 2020-05-14 | `MIT` | module graph only (never compiled) |
| `github.com/armon/go-socks5` | `v0.0.0-20160902184237-e75332964ef5` | 2016-09-02 | `MIT` | module graph only (never compiled) |
| `github.com/blakesmith/ar` | `v0.0.0-20190502131153-809d4375e1fb` | 2019-05-02 | `MIT` | linked into tools/release (only its writer; GO-2026-6905 affects the reader, which no code calls, govulncheck 2026-11-26: not reachable, no fix released) |
| `github.com/caarlos0/testfs` | `v0.4.4` | 2021-02-24 | `MIT` | module graph only (never compiled) |
| `github.com/cloudflare/circl` | `v1.6.4` | 2026-06-19 | `BSD-3-Clause` | linked into tools/release |
| `github.com/cyphar/filepath-securejoin` | `v0.7.0` | 2026-06-18 | `MPL-2.0 or BSD-3-Clause (dual)` | linked into tools/release |
| `github.com/davecgh/go-spew` | `v1.1.1` | 2018-02-21 | `ISC` | go.mod hash only (never downloaded) |
| `github.com/elazarl/goproxy` | `v1.7.2` | 2025-02-24 | `BSD-3-Clause` | module graph only (never compiled) |
| `github.com/emirpasic/gods` | `v1.18.1` | 2022-04-18 | `BSD-2-Clause` | linked into tools/release |
| `github.com/frankban/quicktest` | `v1.14.6` | 2023-08-01 | `MIT` | module graph only (never compiled) |
| `github.com/gliderlabs/ssh` | `v0.3.8` | 2024-12-12 | `BSD-3-Clause` | module graph only (never compiled) |
| `github.com/go-git/gcfg` | `v1.5.1-0.20230307220236-3a3c6141e376` | 2023-03-07 | `BSD-3-Clause` | linked into tools/release |
| `github.com/go-git/go-billy/v5` | `v5.9.0` | 2026-05-06 | `Apache-2.0` | linked into tools/release |
| `github.com/go-git/go-git-fixtures/v4` | `v4.3.2-0.20231010084843-55a94097c399` | 2023-10-10 | `Apache-2.0` | module graph only (never compiled) |
| `github.com/go-git/go-git/v5` | `v5.19.2` | 2026-07-29 | `Apache-2.0` | linked into tools/release |
| `github.com/gobwas/glob` | `v0.2.3` | 2018-02-08 | `MIT` | linked into tools/release |
| `github.com/golang/groupcache` | `v0.0.0-20241129210726-2c02b8208cf8` | 2024-11-29 | `Apache-2.0` | linked into tools/release |
| `github.com/gopherjs/gopherjs` | `v1.17.2` | 2022-04-19 | `BSD-2-Clause` | module graph only (never compiled) |
| `github.com/goreleaser/chglog` | `v0.7.4` | 2025-12-15 | `MIT` | linked into tools/release |
| `github.com/goreleaser/fileglob` | `v1.4.1` | 2026-09-05 | `MIT` | linked into tools/release |
| `github.com/goreleaser/nfpm/v2` | `v2.49.0` | 2026-11-12 | `MIT` | linked into tools/release |
| `github.com/huandu/xstrings` | `v1.5.0` | 2024-06-06 | `MIT` | linked into tools/release |
| `github.com/jbenet/go-context` | `v0.0.0-20150711004518-d14ea06fba99` | 2015-07-11 | `MIT` | linked into tools/release |
| `github.com/jtolds/gls` | `v4.20.0+incompatible` | 2018-11-10 | `MIT` | module graph only (never compiled) |
| `github.com/kevinburke/ssh_config` | `v1.6.0` | 2026-02-16 | `MIT` | linked into tools/release |
| `github.com/klauspost/cpuid/v2` | `v2.3.0` | 2025-07-11 | `MIT` | linked into tools/release |
| `github.com/klauspost/pgzip` | `v1.3.0` | 2026-10-14 | `MIT` | module graph only (never compiled) |
| `github.com/kr/pretty` | `v0.3.1` | 2022-08-29 | `MIT` | module graph only (never compiled) |
| `github.com/kr/pty` | `v1.1.1` | 2018-01-13 | `MIT` | go.mod hash only (never downloaded) |
| `github.com/kr/text` | `v0.2.0` | 2020-02-14 | `MIT` | module graph only (never compiled) |
| `github.com/matryer/is` | `v1.4.1` | 2022-05-16 | `MIT` | module graph only (never compiled) |
| `github.com/mitchellh/copystructure` | `v1.2.0` | 2021-05-05 | `MIT` | linked into tools/release |
| `github.com/mitchellh/reflectwalk` | `v1.0.2` | 2021-05-03 | `MIT` | linked into tools/release |
| `github.com/onsi/gomega` | `v1.34.1` | 2024-07-29 | `MIT` | module graph only (never compiled) |
| `github.com/pjbgf/sha1cd` | `v0.6.0` | 2026-04-27 | `Apache-2.0` | linked into tools/release |
| `github.com/pkg/errors` | `v0.9.1` | 2020-01-14 | `BSD-2-Clause` | module graph only (never compiled) |
| `github.com/rogpeppe/go-internal` | `v1.14.1` | 2025-02-25 | `BSD-3-Clause` | module graph only (never compiled) |
| `github.com/sergi/go-diff` | `v1.4.0` | 2025-06-05 | `MIT` | linked into tools/release |
| `github.com/shopspring/decimal` | `v1.4.0` | 2024-04-12 | `MIT` | linked into tools/release |
| `github.com/skeema/knownhosts` | `v1.3.2` | 2025-10-07 | `Apache-2.0` | linked into tools/release |
| `github.com/smarty/assertions` | `v1.15.0` | 2023-06-21 | `MIT` | module graph only (never compiled) |
| `github.com/smartystreets/goconvey` | `v1.8.1` | 2023-06-28 | `MIT` | module graph only (never compiled) |
| `github.com/spf13/cast` | `v1.10.0` | 2025-09-08 | `MIT` | linked into tools/release |
| `github.com/ulikunitz/xz` | `v0.5.18` | 2026-11-29 | `BSD-3-Clause` | linked into tools/release; since TASK-0576 also in the root module, which sets the version |
| `github.com/xanzy/ssh-agent` | `v0.3.3` | 2022-09-20 | `Apache-2.0` | linked into tools/release |
| `gitlab.com/digitalxero/go-conventional-commit` | `v1.0.7` | 2020-11-11 | `MIT` | linked into tools/release |
| `go.digitalxero.dev/go-msi` | `v0.5.5` | 2026-11-01 | `MIT` | module graph only (never compiled) |
| `go.digitalxero.dev/go-msix` | `v1.0.1` | 2026-09-06 | `MIT` | module graph only (never compiled) |
| `go.digitalxero.dev/rpm` | `v0.3.4` | 2026-10-09 | `MIT` | module graph only (never compiled) |
| `go.mozilla.org/pkcs7` | `v0.9.0` | 2024-09-04 | `MIT` | module graph only (never compiled) |
| `go.yaml.in/yaml/v3` | `v3.0.6` | 2026-10-13 | `MIT AND Apache-2.0` | linked into tools/release |
| `golang.org/x/exp` | `v0.0.0-20260410095643-746e56fc9e2f` | 2026-04-10 | `BSD-3-Clause` | module graph only (never compiled) |
| `golang.org/x/net` | `v0.60.0` | 2026-10-08 | `BSD-3-Clause` | linked into tools/release |
| `gopkg.in/check.v1` | `v1.0.0-20201130134442-10cb98267c6c` | 2020-11-30 | `BSD-2-Clause` | module graph only (never compiled) |
| `gopkg.in/warnings.v0` | `v0.1.2` | 2017-11-15 | `BSD-2-Clause` | linked into tools/release |
| `gopkg.in/yaml.v2` | `v2.4.0` | 2020-11-17 | `Apache-2.0 and MIT (libyaml parts)` | go.mod hash only (never downloaded) |
| `gopkg.in/yaml.v3` | `v3.0.1` | 2022-05-27 | `MIT AND Apache-2.0` | module graph only (never compiled) |
| `software.sslmate.com/src/go-pkcs12` | `v0.7.3` | 2026-06-24 | `BSD-3-Clause` | module graph only (never compiled) |

### Release CLIs, actions and images (D5, D36, D46(2), D46(3))

Non-shipped tooling of `release.yml`, `release:sign` and its tests. The tests
use fakes of `gh`, `cosign` and `minisign` built from the test binary, so
none of these is needed to run `task test`.

| Component | Version / pin | Released | License | Use |
|---|---|---|---|---|
| minisign CLI | Jonas's installation (not pinned by Halvo) | – | `ISC` | offline signing in `release:sign` (D6) |
| cosign CLI | `v3.1.4` | 2026-10-20 | `Apache-2.0` | keyless signing in `release.yml`, identity check in `release:sign` |
| `sigstore/cosign-installer` | `756fe2d284c7292c4e9b62c8a28f1e5629c59532` (v4.1.3) | 2026-11-04 | `Apache-2.0` | installs cosign in `release.yml` |
| `actions/attest-build-provenance` | `4d101475d8b20a2381f78447822ac1eab6504dd8` (v4.2.2) | 2026-08-06 | `MIT` | SLSA provenance of the files and the pushed image (D5) |
| `actions/download-artifact` | `9000827ccba6bdab643e8b6fd33ac0654aef8333` (v8.0.2) | 2026-10-07 | `MIT` | passes files between the release jobs, so build code never runs with a write or OIDC token (review F4) |
| `anchore/sbom-action` | `66cbf4bc1f1c0d2edc94016e65bc221b6bb0ad6c` (v0.24.3) | 2026-10-02 | `Apache-2.0` | SBOMs of the panel image and the daemon image |
| syft (through `anchore/sbom-action`) | `v1.57.0` | 2026-11-05 | `Apache-2.0` | SBOMs of the panel image and the daemon image |
| gh CLI | preinstalled on the runner; Jonas's installation | – | `MIT` | draft upload and download |
| actionlint | `v1.7.7` (`go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7`, `task lint`) | 2025-01-19 | `MIT` | lints `release.yml` (D36, D46(3)) |

The other actions in `release.yml` (`actions/checkout`, `actions/setup-go`,
`actions/setup-node`, `actions/upload-artifact`, `pnpm/action-setup`,
`go-task/setup-task`) are the pins `ci.yml` already uses.

govulncheck v1.1.4 on `tools/release` (2026-11-26): no reachable
vulnerability. Required but not called: `golang.org/x/net` v0.60.0
(GO-2026-6866, GO-2026-6860; the root module's graph, its update) and the
`golang.org/x/crypto` OpenPGP path (GO-2026-5932; nfpm's unused signing path,
D46(1)).

### Panel image (SPEC-0012 D14, D46(2))

The image (`packaging/image/Dockerfile`) is **distroless static plus
`pg_dump`/`pg_restore`**, both bases pinned by digest:

| Base | Pin | Built | Shipped content and licenses |
|---|---|---|---|
| `gcr.io/distroless/static-debian13:nonroot` | `sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329` | 2026-10-31 | distroless static as approved by D46(2): the CA bundle (`ca-certificates`, `MPL-2.0`), `tzdata`, and the data files of `base-files`, `netbase` and `media-types` (aggregated data under D46(2), no executable), each with its Debian copyright file |
| `postgres:18.6-trixie` | `sha256:e3d24f6906d0760bf4da0dae872415391ededefad23fd471c47dc53b0ddf3c42` | 2026-11-06 | `pg_dump` and `pg_restore` 18.6 and the shared libraries they load, exactly the packages below |

The `pg_dump` closure copied from the pinned PostgreSQL image (identical on
amd64 and arm64). The image build fails unless the copied packages are
exactly this list (`packaging/image/packages.txt`, shipped as
`/usr/share/doc/halvo/packages.txt`). Every file is unmodified; each
package's Debian copyright file ships in `/usr/share/doc/<package>/copyright`.

| Package | Version | Source package | License of the library |
|---|---|---|---|
| `postgresql-client-18` | `18.6-1.pgdg13+2` | `postgresql-18 18.6-1.pgdg13+2` | `PostgreSQL` |
| `libpq5` | `18.6-1.pgdg13+2` | `postgresql-18 18.6-1.pgdg13+2` | `PostgreSQL` |
| `libc6` | `2.41-12+deb13u4` | `glibc 2.41-12+deb13u4` | `LGPL-2.1-or-later` |
| `libkeyutils1` | `1.6.3-6` | `keyutils 1.6.3-6` | `LGPL-2.0-or-later` |
| `libssl3t64` | `3.5.7-1~deb13u3` | `openssl 3.5.7-1~deb13u3` | `Apache-2.0` |
| `libzstd1` | `1.5.7+dfsg-1` | `libzstd 1.5.7+dfsg-1` | `BSD-3-Clause` (dual `BSD-3-Clause` or `GPL-2.0-only`; Halvo uses it under BSD-3-Clause) |
| `liblz4-1` | `1.10.0-4` | `lz4 1.10.0-4` | `BSD-2-Clause` |
| `zlib1g` | `1:1.3.dfsg+really1.3.1-1+b1` | `zlib 1:1.3.dfsg+really1.3.1-1` | `Zlib` |
| `libxxhash0` | `0.8.3-2` | `xxhash 0.8.3-2` | `BSD-2-Clause` |
| `libgssapi-krb5-2`, `libkrb5-3`, `libk5crypto3`, `libkrb5support0` | `1.21.3-5+deb13u1` | `krb5 1.21.3-5+deb13u1` | MIT Kerberos (MIT-style) |
| `libcom-err2` | `1.47.2-3+b12` | `e2fsprogs 1.47.2-3` | MIT-style (`com_err`) |
| `libldap2` | `2.6.10+dfsg-1` | `openldap 2.6.10+dfsg-1` | `OLDAP-2.8` |
| `libsasl2-2` | `2.1.28+dfsg1-9` | `cyrus-sasl2 2.1.28+dfsg1-9` | Cyrus SASL (BSD-style with attribution) |

Every release carries the unmodified Debian source packages of the parts under
a copyleft license, as `halvo-sources_<version>.tar`
([The source packages](release.md#the-source-packages)): glibc and keyutils
(LGPL), and from the distroless base `base-files` and `netbase` (GPL) and
`ca-certificates` (MPL-2.0, its scripts GPL). The archive leaves out the other
sources, because the licenses in the table, for example those of PostgreSQL,
OpenSSL and krb5, only ask for the copyright notice, which is in the image. Of
`e2fsprogs`, `lz4` and `xxhash` the image has only the library, not the
programs under the GPL.
`packaging/image/permissive-sources.txt` names these sources, and the release
build fails for a package that is neither there nor in the archive. A test
compares that file with the table above.

At Debian the source of the LGPL libraries is (also in
`/usr/share/doc/halvo/third-party-sources.txt` in the image): glibc 2.41-12+deb13u4
<https://snapshot.debian.org/package/glibc/2.41-12%2Bdeb13u4/>, keyutils
1.6.3-6 <https://snapshot.debian.org/package/keyutils/1.6.3-6/>. Every other
source package is at `https://snapshot.debian.org/package/<source>/<version>/`.

**License decision (2026-11-26, coordinator on Jonas's behalf, TASK-0113):**
this closure is approved for the panel image only, redistributed
unmodified, with the copyright files and source pointers above; the scoped
rows in "Allowed licenses" cover it. A new PostgreSQL image digest needs the
list re-checked (the build refuses any difference).

### Daemon image (SPEC-0017 D14, TASK-0684)

Jonas approved the licenses of these packages for the daemon image on
2026-12-30. The approval covers the packages of the list below, unmodified and
only in this image.

The image (`packaging/image-halvod/Dockerfile`) is **distroless static plus the
programs that `halvod` runs**: `nft`, `nsenter`, `losetup` and restic. Both
bases are pinned by digest:

| Base | Pin | Shipped content and licenses |
|---|---|---|
| `gcr.io/distroless/static-debian13:nonroot` | `sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329` | the base of the panel image, see above |
| `debian:trixie-slim` | `sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2` | the three Debian programs and the shared libraries they load, exactly the packages below; `nftables` and its libraries come from the snapshot `20261104T212339Z` of the Debian archive |

The image build fails unless the copied packages are exactly this list
(`packaging/image-halvod/packages.txt`, shipped as
`/usr/share/doc/halvod/packages.txt`), which is identical on amd64 and arm64.
Every file is unmodified. Each package's Debian copyright file ships in
`/usr/share/doc/<package>/copyright`, the license texts it refers to in
`/usr/share/common-licenses/`. `halvod` starts the programs as separate
processes and links none of the libraries.

| Package | Version | Source package | License of the copied files |
|---|---|---|---|
| `nftables`, `libnftables1` | `1.1.3-1` | `nftables 1.1.3-1` | `GPL-2.0-only` |
| `libxtables12` | `1.8.11-2` | `iptables 1.8.11-2` | `GPL-2.0-only` |
| `libnftnl11` | `1.2.9-1` | `libnftnl 1.2.9-1` | `GPL-2.0-or-later` |
| `util-linux` (`nsenter`) | `2.41.5-0+deb13u1` | `util-linux 2.41.5-0+deb13u1` | `GPL-2.0-only` |
| `mount` (`losetup`) | `2.41.5-0+deb13u1` | `util-linux 2.41.5-0+deb13u1` | `GPL-2.0-or-later` |
| `libsmartcols1` | `2.41.5-0+deb13u1` | `util-linux 2.41.5-0+deb13u1` | `LGPL-2.1-or-later` |
| `libmnl0` | `1.0.5-3` | `libmnl 1.0.5-3` | `LGPL-2.1-or-later` |
| `libc6` | `2.41-12+deb13u4` | `glibc 2.41-12+deb13u4` | `LGPL-2.1-or-later` |
| `libgmp10` | `2:6.3.0+dfsg-3` | `gmp 2:6.3.0+dfsg-3` | `GPL-2.0-or-later` (dual `GPL-2.0-or-later` or `LGPL-3.0-or-later`; `nft` is `GPL-2.0-only`, which does not go together with LGPL-3.0) |
| `libjansson4` | `2.14-2+b3` | `jansson 2.14-2` | `MIT` |
| `libedit2` | `3.1-20250104-1` | `libedit 3.1-20250104-1` | `BSD-3-Clause` |
| `libbsd0` | `0.12.2-2` | `libbsd 0.12.2-2` | `BSD-3-Clause`, `BSD-2-Clause` and similar permissive notices |
| `libmd0` | `1.1.0-2+b1` | `libmd 1.1.0-2` | `BSD-3-Clause`, `BSD-2-Clause`, `ISC`, `Beerware`, public domain |
| `libpcre2-8-0` | `10.46-1~deb13u3` | `pcre2 10.46-1~deb13u3` | `BSD-3-Clause` with the PCRE2 exception for binaries |
| `libselinux1` | `3.8.1-1` | `libselinux 3.8.1-1` | public domain |
| `libtinfo6` | `6.5+20250216-2` | `ncurses 6.5+20250216-2` | `X11` (MIT-style) |
| `/usr/lib/halvo/restic` | `0.19.1` | not from Debian | `BSD-2-Clause`; the release binary of the `halvod` package ([Components](#components-chosen-so-far)), its license text ships as `/usr/share/doc/halvod/restic-license.txt` |

Every release carries the unmodified Debian source packages of all of them, and
of the packages in the distroless base, as `halvo-sources_<version>.tar`
([The source packages](release.md#the-source-packages)); the build fails if one
is missing or has another version. `/usr/share/doc/halvod/third-party-sources.txt`
in the image names that archive and the source package of every GPL and LGPL
part at <https://snapshot.debian.org/>. Whoever passes the image on without the
release has to pass on the archive, too.

## Non-shipped release-gate tooling (TASK-0165)

| Tool | Version | License | Evidence | Scope |
|---|---|---|---|---|
| `govulncheck` | v1.10.0 | `BSD-3-Clause` | golang.org/x/vuln module at v1.10.0 | release gates and CI only; never shipped |
| Syft | 1.57.1 | `Apache-2.0` | official release checksum manifest, SHA-256 `92466b2b1a4695ee908f8a1567f4ff074e0fbb4f34da28463927a2630901fe2c` | SBOM generation in the release gates only; never shipped |

## Codegen security update (TASK-0195)

Checked on **2026-11-27** against the exact module LICENSE files, Go proxy
version metadata and upstream tags. These updates affect only the isolated
`tools/gen/toolchain.mod` graph; no module is added to the production graph.
The hashes below are the Go checksum database's module-content hashes, also
pinned in `tools/gen/toolchain.sum`.

| Module | Version / released | License | Module hash (`h1`) | Upstream commit |
|---|---|---|---|---|
| `github.com/getkin/kin-openapi` | `v0.153.0` / 2026-11-07 | `MIT` | `Qo4qWW+Pj8o90LUTE6MDyG5TJAtWnfvrcWOBcWg7eBw=` | `671bc8b8c2f862600bc5f5fa73a00a9a3c125dc5` |
| `github.com/santhosh-tekuri/jsonschema/v6` | `v6.0.3` / 2026-06-28 | `Apache-2.0` | `1EYB5IzjZawrrnELUi78f9fPu57HuXjmddZPjrls/28=` | `b0fc661f4939578bc429f408c18202573dbafcc4` |

kin-openapi v0.153.0 is the newest release at least 14 days old (20 days),
past GO-2026-6785 (fixed in v0.149.0), GO-2026-6789 (v0.145.0) and
GO-2026-6795 (v0.148.0). Its jsonschema minimum requires v6.0.3.
oapi-codegen remains v2.8.2 (`Apache-2.0`, released 2026-10-31): v2.9.0
(2026-11-21) still fails the ADR-0039 cooldown. Sources:
[kin-openapi release](https://github.com/getkin/kin-openapi/releases/tag/v0.153.0),
[kin-openapi LICENSE](https://github.com/getkin/kin-openapi/blob/v0.153.0/LICENSE),
[jsonschema LICENSE](https://github.com/santhosh-tekuri/jsonschema/blob/v6.0.3/LICENSE),
[oapi-codegen releases](https://github.com/oapi-codegen/oapi-codegen/releases).
`task vuln` also scans every tool directive using this exact alternate
modfile in govulncheck v1.10.0 symbol/callgraph mode.

## Exceptions (exact versions, non-shipped tooling only)

No SPDX ID is inferred for an ambiguous declaration. These exceptions approve only the named package/version in the named scope; they do not add “BSD” to the allowed-license list.

| Package/version | Declared license and evidence | Sources | Scope | Approval |
|---|---|---|---|---|
| `github.com/xi2/xz@v0.0.0-20171230120015-48954b6210f8` | public-domain dedication in its LICENSE (no SPDX ID inferred) | module LICENSE file at that version | Go tool/generator module graph only; never compiled into, linked into or shipped with Halvo binaries | 2026-11-27 by the coordinator on Jonas's behalf (TASK-0165) |
| `github.com/chzyer/logex@v1.1.10` | no license grant found (no LICENSE in the module or at the tag; pkg.go.dev: none detected) | module files at v1.1.10 | module graph reference only: never compiled, linked, copied or shipped (`go mod why` empty for every shipped build); the TASK-0165 gate fails if it becomes reachable | 2026-11-27 by the coordinator on Jonas's behalf (TASK-0165) |
| `vec3@0.1.10` | “BSD” (package.json only; no license text in tarball or upstream repo) | [Registry](https://registry.npmjs.org/vec3/0.1.10), gitHead `0e571deb0d892d0ddc9f4612ec937ae113c343be`, [upstream](https://github.com/PrismarineJS/node-vec3) | `test/perf/bots` only, never shipped | 2026-11-23 by the coordinator on Jonas’s behalf (TASK-0030, D81) |
| `vec3@0.2.0` | “BSD” (package.json only; no license text in tarball or upstream repo) | [Registry](https://registry.npmjs.org/vec3/0.2.0), gitHead `3d6b2dc99b78b7c6280ff13f8067bb2ccda7c4e2`, [upstream](https://github.com/PrismarineJS/node-vec3) | `test/perf/bots` only, never shipped | 2026-11-23 by the coordinator on Jonas’s behalf (TASK-0030, D81) |
| `shellcheck` 0.11.0 | `GPL-3.0` ([LICENSE](https://github.com/koalaman/shellcheck/blob/v0.11.0/LICENSE)) | [Release v0.11.0](https://github.com/koalaman/shellcheck/releases/tag/v0.11.0) | CI lint of `deploy/install/*.sh` and `deploy/compose/*.sh` only (`shellcheck --version` must report 0.11.0); never shipped, linked or bundled | SPEC-0012 D37 (same rule as SPEC-0007 D57), recorded by TASK-0117 |
| `qemu-system-x86` `1:8.2.2+ds-0ubuntu1.20` (Ubuntu 24.04) | `GPL-2.0-only` (Debian copyright file of the package) | [Launchpad](https://launchpad.net/ubuntu/+source/qemu/1:8.2.2+ds-0ubuntu1.20) | the fresh-VM acceptance run `test/install/fresh-vm.sh` (SPEC-0012 D25, D38(14), D47(4)) only, on the test host; never shipped | SPEC-0012 D46(7), first recorded by TASK-0117 on TASK-0119's behalf, pin updated by TASK-0496 |
| `cloud-image-utils` `0.33-1` (Ubuntu 24.04) | `GPL-3.0` (Debian copyright file of the package) | [Launchpad](https://launchpad.net/ubuntu/+source/cloud-utils/0.33-1) | `cloud-localds` for the seed image of the same fresh-VM run only; never shipped | SPEC-0012 D46(7), recorded by TASK-0117 on TASK-0119's behalf |
| Ubuntu 24.04 cloud image `ubuntu-24.04-server-cloudimg-amd64.img`, release `20261017` | mixed distribution licenses (Ubuntu archive packages, each under its own license) | [cloud-images.ubuntu.com](https://cloud-images.ubuntu.com/releases/noble/release-20261017/), SHA-256 `04e8f2461a16a44e78a370284471f29616cdd9baf1893df25807b71f985b6c94` | the guest of the same fresh-VM run only, downloaded at test time and checked against the SHA-256; never shipped or redistributed | SPEC-0012 D46(7), recorded by TASK-0117 on TASK-0119's behalf |

The fresh-VM CI job installs both package pins from the signed Ubuntu archive
snapshot `20261208T000000Z` ([`noble-updates` release metadata](https://snapshot.ubuntu.com/ubuntu/20261208T000000Z/dists/noble-updates/InRelease)).

### Database host fixtures (TASK-0098 / SPEC-0007 D57)

These exact images are scoped to non-shipped test use only: the `halvo_dbhost`
suites (`task test:dbhost`, CI job `dbhost`) and, for `mariadb:10.11.19-ubi9`
alone, the SPEC-0007 AC-17 end-to-end flow (`task e2e:sched-db`,
`test/e2e/specs/db-flow.spec.ts`, CI job `e2e-sched-db`), where the same digest
runs as the database host on the test node and as the `mariadb` client inside
the run. They are pulled at test time, never shipped, vendored, linked or
redistributed. This is the
coordinator's delegated Q2 exception, not a GPL allowlisting. All fixtures use
`linux/amd64` (including ARM development machines) to match the inventories;
MySQL 8.0.15 has no ARM image. Digests and package metadata checked 2026-11-24.

| Image | Exact server version | Manifest digest | Server license | Base/image package license inventory |
|---|---|---|---|---|
| `mysql:8.0.46` (Oracle Linux 9) | `8.0.46` | `sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b` | GPL-2.0 | [117 RPM packages, versions and verbatim declared licenses](../internal/panel/databases/testdata/mysql-8.0.46-licenses.txt) |
| `mysql:8.0.15` (Debian stretch) | `8.0.15` | `sha256:a7cf659a764732a27963429a87eccc8457e6d4af0ee9d5140a3b56e74986eed7` | GPL-2.0 | [dpkg package/source versions and copyright license declarations](../internal/panel/databases/testdata/mysql-8.0.15-licenses.txt) |
| `mariadb:10.11.19-ubi9` (UBI 9) | `10.11.19` | `sha256:172acae684beb30ef49e1f3e3cad6dfe989718791f3f0d8e67acdef1a0635cd1` | GPL-2.0 | [230 RPM packages, versions and verbatim declared licenses](../internal/panel/databases/testdata/mariadb-10.11.19-licenses.txt) |

The RPM inventories come from `rpm -qa --qf
'%{NAME}|%{VERSION}-%{RELEASE}|%{LICENSE}\n'`, sorted. Debian's inventory records
`dpkg-query -W` binary/source versions followed by every
`/usr/share/doc/*/copyright` declaration in full (identical texts deduplicated
by SHA-256, with every original path recorded; text quoted with `|` and trailing
whitespace trimmed, hashes refer to the original files). Raw
declarations such as “BSD”, “Public Domain” and RPM's compound expressions are
preserved, with no inferred SPDX identifier. The fixture exception covers
these declared base-package licenses only in this non-distributed scope.

Unpackaged image files are covered by the same test-only exception:
`/usr/local/bin/docker-entrypoint.sh` in both image families and MariaDB's
`healthcheck.sh` are GPL-2.0 ([MySQL source license](https://github.com/docker-library/mysql/blob/master/LICENSE),
[MariaDB source license](https://github.com/MariaDB/mariadb-docker/blob/master/LICENSE)).
`gosu` is Apache-2.0 ([upstream license](https://github.com/tianon/gosu/blob/master/LICENSE)):
MySQL 8.0.15 carries gosu 1.7 built with Go 1.5.1 (BSD-3-Clause) and
`opencontainers/runc` v0.0.4 user/system helpers (Apache-2.0); the other two images carry gosu 1.19 built
with Go 1.24.6 (BSD-3-Clause), `github.com/moby/sys/user` v0.1.0 (Apache-2.0)
and `golang.org/x/sys` v0.1.0 (BSD-3-Clause). Versions were checked in the image
binaries (`gosu --version` and `go version -m`) and the old
[gosu 1.7 build recipe](https://github.com/tianon/gosu/blob/1.7/Dockerfile).

The MariaDB digest was rebuilt **2026-11-23T22:08:30Z**. Its server and backup
packages are 10.11.19 while client/common/shared packages are 10.11.20, as the
RPM inventory records. This is an explicit, non-shipped fixture pin under D57;
it is not a claim that the image rebuild is 14 days old. The production Go
dependency cooldown is documented in its own section above.

### Second transfer node (TASK-0110 / SPEC-0011 D43)

`task e2e:transfers` (CI job `e2e-transfers`) runs the second node of the
transfer suite in a privileged container of `docker:29.10.0-dind`, pinned by
its multi-arch index digest
`sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c`
(`test/e2e/harness/node.ts` `DIND_IMAGE`, `test/e2e/node/dind.Dockerfile`).
Docker Engine and its CLI in the image are `Apache-2.0`
([moby LICENSE](https://github.com/moby/moby/blob/master/LICENSE),
[docker-library image source](https://github.com/docker-library/docker/blob/master/LICENSE));
the Alpine 3.24 base and the packages the Dockerfile adds for halvod
(`nftables`, `e2fsprogs`, `xfsprogs`, `util-linux`, `coreutils`, `findutils`)
keep their own declared licenses, several of them GPL-2.0 (BusyBox, iptables,
nftables, e2fsprogs, util-linux). The image is pulled and built at test time
on the test host only; it is never shipped, vendored, linked or redistributed,
and no Halvo code is built into it (the harness mounts the freshly built
binaries read-only). Approved as a test-only fixture through the task's
`new_dependencies` entry (SPEC-0011 D43), the same non-distributed scope as
the database host fixtures above; it is not an addition to the shipped-code
allowlist.

## Community eggs of the importer corpus: TASK-0017, TASK-0567

The compatibility corpus in `internal/panel/eggs/importer/testdata/corpus` holds unmodified community eggs as test data. They are in the source repository, but in no binary, image or egg catalog. [SOURCES.md](../internal/panel/eggs/importer/testdata/corpus/SOURCES.md) there names the repository, commit, path, license and copyright of every file, and `LICENSES/` holds the license texts; `TestCorpusLicenses` checks both and accepts only `MIT`, `BSD-2-Clause`, `BSD-3-Clause`, `Apache-2.0`, `ISC` and `MPL-2.0`.

| Collection | Commit | License |
|---|---|---|
| `pelican-eggs/games-steamcmd` (TASK-0567: every JSON egg, 238 files) | `3cb272c0037b1f8b0ac38998998719a155e500fa` | `MIT`, Copyright (c) 2024 Michael Parker and Contributors |
| `pelican-eggs/games-standalone` | `b3441be995893469d7f2baba4292cdb7e67b413e` | `MIT`, Copyright (c) 2024 Michael Parker and Contributors |
| `pelican-eggs/minecraft` | `c6f2262eb351054d1be44d3f6a3a605ae163d682` | `MIT`, Copyright (c) 2018 Michael Parker and Contributors |
| `pelican-eggs/generic` | `eec3d4b153ccb8b901905b486f29d4d199154f5b` | `MIT`, Copyright (c) 2018 Michael Parker and Contributors |
| `pelican-eggs/voice` | `b25c93abbacbfc8162a4035d2944995d47288444` | `MIT`, Copyright (c) 2018 Michael Parker and Contributors |
| `pterodactyl/panel` (`database/seeds/eggs` only) | `faf31120647f4082b615995ea919989e25ef8701` | `MIT`, Copyright (c) 2015 - 2020 Dane Everitt |

The games these eggs install have their own licenses. Halvo ships none of them; the nightly SteamCMD job downloads Necesse and, for the bundled eggs, Rust and a Forge server anonymously to a disposable runner.

## Test-only fixtures (not distributed): TASK-0035 / SPEC-0004 D52

Pelican Panel (AGPL-3.0, third-party authors) and Pelican Wings (MIT) are black-box test-only fixtures, downloaded and executed only on the benchmark host. No code is copied, adapted, vendored, linked or shipped with Halvo (ADR-0015, ADR-0040.9). These fixture licenses are scoped exceptions, not additions to the general shipped-code allowlist. The probe is original Halvo code; Paper/spark and their compile APIs are not bundled in its jar.

The following pins match [artifacts.lock](../test/perf/artifacts.lock); URLs and license notes are also in the [harness README](../test/perf/README.md). PostgreSQL reuses the existing dev/E2E fixture; the three MIT jars are the necessary compile-time closure of the pinned Paper API. Mineflayer 4.39.0 and its 91-package closure remain pinned and audited by TASK-0030 in the standalone bot lockfile and the table above. Every run embeds those exact bot manifests and their lock hash.


| Artifact | Version | SHA-256 / image digest | License |
|---|---|---|---|
| postgres | `18.7 (existing Halvo dev fixture)` | `eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a` | `PostgreSQL` |
| adventure-api | `4.24.0 (paper-api compile closure)` | `d8c1d66db0fbaf084e8179b3f2541d9ff64402a7881070a71e8b3c26c26d384e` | `MIT` |
| adventure-key | `4.24.0 (paper-api compile closure)` | `d4f21f4281e89dab345a9004567668794819f9cc483eaff8bfd64c57494a9150` | `MIT` |
| examination-api | `1.3.0 (paper-api compile closure)` | `c9237ffecb05428f6eff86216246ac70ce0b47b04c08ea7ca35020fde57f8492` | `MIT` |
| wings | `1.0.0-rc.1-linux-amd64` | `19dda386e02041da1f1fbcc73f34e4bb01c1fbc2d499aac79a6be3a51ba7f0e8` | `MIT` |
| panel | `1.0.0-rc.2` | `d87f24c19b2511dd4a686cee0a9ad8e99e227792101f651ec7a8102d8a20ae0e` | `AGPL-3.0-only` |
| php | `pelican-panel-1.0.0-rc.2-bundled-php` | `cb717c15da9bcdc93f22a22a02d5460a1ce51fd03f2975b4ce53d745f4cc9ac8` | `PHP-3.01 AND AGPL-3.0-only` |
| mariadb | `11.8.3` | `ae6119716edac6998ae85508431b3d2e666530ddf4e94c61a10710caec9b0f71` | `GPL-2.0-only` |
| jdk | `21.0.8+9-jdk` | `7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511` | `GPL-2.0-only WITH Classpath-exception-2.0` |
| yolks | `java-21-index-2026-11-23` | `b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038` | `MIT AND GPL-2.0-only WITH Classpath-exception-2.0` |
| paper | `1.21.8-60` | `8de7c52c3b02403503d16fac58003f1efef7dd7a0256786843927fa92ee57f1e` | `GPL-3.0-only` |
| velocity | `3.4.0-SNAPSHOT-563` | `fe53021f3168322cb6cb68f78699866fd098df3c306e4359847a10b0d02689ef` | `GPL-3.0-only` |
| chunky | `1.4.40-bukkit` | `2a5477fc80f71012e15ade1ce34dbeb836e17623b28db112492c0f1443c09721` | `GPL-3.0-only` |
| spark | `1.10.196-bukkit` | `30354aecb7bce5d3d59f7b7ae67cbfb52b3a3371622f8330a1b34f1fa472d6ae` | `GPL-3.0-only` |
| paper-api | `1.21.8-R0.1-20250906.215025-55` | `aab18363ca5a1aaadd4e2716ee0de50bc26f352901af962177d86484baff7478` | `GPL-3.0-only` |
| spark-api | `0.1-20240720.200737-2` | `f99a3ba0cd3df1aee7b8f285fe7967a28d9c0cea37fa6621b643da919dcfb819` | `MIT` |
| paper-egg | `fcfd5a3549769ade15127a7577d6d3c397e83b05` | `e3402a31a059e86d6d30ffe4007c94cdbb009117cbb207fa682e04d6e6defa3c` | `MIT` |
| velocity-egg | `fcfd5a3549769ade15127a7577d6d3c397e83b05` | `9bcfe7b61b5a5497d6718b7de5f4612bdd17229bb00f73f14deb71137c875d98` | `MIT` |

The Temurin image package inventory is generated from its package database and copyright metadata by the driver: `test/perf/downloads/jdk-packages.tsv` (ignored runtime data), embedded verbatim in each run manifest as `jdk_os_package_inventory`. It records each OS package name, version and license metadata; it is part of the run evidence and must accompany exported reports. VM preparation on 2026-11-23 recorded 145 installed packages for the pinned image; the complete validation report is gated on TASK-0032/0033 and an isolated host. Nothing in the downloads, world directories or images is committed or distributed.
