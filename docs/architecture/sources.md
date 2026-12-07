# Sources

All sources retrieved on **2026-11-22** unless an entry says otherwise. Each entry states what it supports in the draft.

## Go
- Go 1.25 Release Notes – `os.Root` extensions, `http.CrossOriginProtection`, `testing/synctest`, `GOMAXPROCS` – https://go.dev/doc/go1.25
- Go 1.26 Release Notes – Green Tea GC, PQ TLS, `crypto/hpke`, `slog.NewMultiHandler` – https://go.dev/doc/go1.26
- Go 1.27 Release Notes – generic methods, `encoding/json/v2`, `crypto/mldsa`, synctest – https://go.dev/doc/go1.27

## Panel backend
- Huma v2 (code-first OpenAPI 3.1) – https://huma.rocks/
- oapi-codegen and OpenAPI 3.1 (limitation, 05/2025) – https://www.jvt.me/posts/2025/05/04/oapi-codegen-trick-openapi-3-1/
- Comparison of OpenAPI TS generators – https://dev.to/nyaomaru/which-openapi-codegen-should-you-choose-openapi-typescript-vs-hey-api-vs-orval-vs-kubb-100p
- Go ORM comparison (sqlc, GORM, ent, Bun) – https://www.glukhov.org/post/2025/09/comparing-go-orms-gorm-ent-bun-sqlc/ ; https://encore.dev/articles/gorm-vs-sqlc
- River – https://github.com/riverqueue/river ; https://brandur.org/river
- go-webauthn – https://pkg.go.dev/github.com/go-webauthn/webauthn
- NIST SP 800-63B-4 – https://pages.nist.gov/800-63-4/sp800-63b.html
- PostgreSQL 18 – https://www.postgresql.org/about/news/postgresql-18-released-3142/
- PostgreSQL 19 – https://www.postgresql.org/about/news/postgresql-19-released-3449/

## Panel ↔ daemon
- ConnectRPC streaming – https://connectrpc.com/docs/go/streaming/
- ConnectRPC gRPC compatibility – https://connectrpc.com/docs/go/grpc-compatibility/

## Daemon
- Docker Engine 29 Release Notes – https://docs.docker.com/engine/release-notes/29/
- Docker userns-remap – https://docs.docker.com/engine/security/userns-remap/
- Docker on CVE-2026-31431 ("Copy Fail", AF_ALG) – https://www.docker.com/blog/tag/af_alg/
- Ubuntu 26.04 LTS Release Notes – https://documentation.ubuntu.com/release-notes/26.04/summary-for-lts-users/
- Ubuntu 26.04 blocks cgroup v1 upgrades – https://news.lavx.hu/article/ubuntu-26-04-to-block-upgrades-for-systems-still-using-cgroup-v1-containers

## Backups
- restic 0.19.0 – https://restic.net/blog/2026-06-09/restic-0.19.0-released/
- restic rest-server (`--append-only`, `--private-repos`, `--max-size`) – https://raw.githubusercontent.com/restic/rest-server/master/README.md
- rclone serve restic (`--append-only` in front of arbitrary backends) – https://rclone.org/commands/rclone_serve_restic/
- Security limits of append-only (backdating) – https://rustic.cli.rs/docs/commands/forget/security_considerations_append_only.html
- restic forum: proposal `--max-backdate` (06/2025) – https://forum.restic.net/t/security-suggestion-for-append-only-servers/9785
- restic forum: S3 Object Lock / keys without delete permission – https://forum.restic.net/t/any-way-to-get-restic-to-work-with-s3-object-locking-or-a-read-only-key/6858

## Frontend
- React blog (19.3, Compiler 1.0, React Foundation, RSC vulnerabilities) – https://react.dev/blog
- React 19.2 – https://react.dev/blog/2025/10/01/react-19-2
- TypeScript 7.0 – https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/
- Vite 8 – https://vite.dev/blog/announcing-vite8
- TanStack Router comparison – https://tanstack.com/router/latest/docs/framework/react/comparison
- shadcn/ui Base UI as default (07/2026) – https://ui.shadcn.com/docs/changelog/2026-07-base-ui-default
- xterm.js 6.0 – https://newreleases.io/project/npm/@xterm/xterm/release/6.0.0
- Monaco → CodeMirror (Sourcegraph, Replit) – https://sourcegraph.com/blog/migrating-monaco-codemirror ; https://replit.com/blog/codemirror
- Lingui vs. i18next – https://lingui.js.org/misc/i18next

## Cross-cutting concerns
- GoReleaser signing – https://goreleaser.com/customization/sign/ ; https://github.com/goreleaser/example-secure
- SLSA 3 with GitHub Actions and Sigstore – https://github.blog/security/supply-chain-security/slsa-3-compliance-with-github-actions
- OpenTelemetry Go Logs RC (2026) – https://opentelemetry.io/blog/2026/go-logs-api-sdk-rc/
- testcontainers-go Postgres – https://golang.testcontainers.org/modules/postgres
- AGENTS.md / Agentic AI Foundation – https://openai.com/index/agentic-ai-foundation/

## Repository rules
- eesel: Claude Code reads `AGENTS.md` since version 2.1.277 (article dated 2026-09-22; retrieval date not recorded) – https://www.eesel.ai/blog/claude-code-agents-md

## Threat model
Copied from the source list of [threat-model.md](threat-model.md); the entries there stay the reference for each finding.

**Methods**
- Threat Modeling Manifesto – https://threatmodelingmanifesto.org/
- OWASP Threat Modeling Cheat Sheet – https://cheatsheetseries.owasp.org/cheatsheets/Threat_Modeling_Cheat_Sheet.html
- OWASP Threat Modeling Project – https://owasp.org/www-project-threat-modeling/
- MDN: Threat modeling frameworks and tools – https://developer.mozilla.org/en-US/docs/Web/Security/Threat_modeling/Frameworks

**Container hosting**
- OWASP Docker Security Cheat Sheet – https://cheatsheetseries.owasp.org/cheatsheets/Docker_Security_Cheat_Sheet.html
- CNCF, runc container breakout vulnerabilities: a technical overview (2025-11-28) – https://www.cncf.io/blog/2025/11/28/runc-container-breakout-vulnerabilities-a-technical-overview/
- NVD CVE-2025-31133 – https://nvd.nist.gov/vuln/detail/CVE-2025-31133
- GitLab Advisory CVE-2025-52565 (runc) – https://advisories.gitlab.com/golang/github.com/opencontainers/runc/CVE-2025-52565/
- oss-security, runc announcement (2025-11-05) – https://openwall.com/lists/oss-security/2025/11/05/3
- Docker Blog, Mitigating CVE-2026-31431 ("Copy Fail") in Docker Engine (updated 2026-06-02) – https://www.docker.com/blog/mitigating-cve-2026-31431-copy-fail-in-docker-engine/
- CERT-EU Security Advisory 2026-005 – https://cert.europa.eu/publications/security-advisories/2026-005/
- Docker Docs: Isolate containers with a user namespace – https://docs.docker.com/engine/security/userns-remap/

**Wings (Pterodactyl)**
- CVE-2026-52855, config secrets via egg templating (fixed in 1.12.3) – https://advisories.gitlab.com/golang/github.com/pterodactyl/wings/CVE-2026-52855/
- CVE-2026-52856, DoS in the SFTP handshake – https://advisories.gitlab.com/golang/github.com/pterodactyl/wings/CVE-2026-52856/
- CVE-2026-52857, OOM from large config files – https://advisories.gitlab.com/golang/github.com/pterodactyl/wings/CVE-2026-52857/
- CVE-2026-54593, JWT scope on upload – https://advisories.gitlab.com/golang/github.com/pterodactyl/wings/CVE-2026-54593/
- CVE-2026-61617, node disk can be filled via SFTP (CVSS 7.7, fixed in 1.13.3, published 2026-08-26) – https://www.strix.ai/cve/CVE-2026-61617
- GHSA-hr7j-63v7-vj7g, SFTP sessions remain active after account/password change – https://advisories.gitlab.com/golang/github.com/pterodactyl/wings/GHSA-hr7j-63v7-vj7g/

**Pterodactyl Panel**
- Packagist, 19 advisories for `pterodactyl/panel` (incl. CVE-2026-61609, CVE-2026-26016, CVE-2026-35202, CVE-2025-69197, CVE-2025-69198, CVE-2025-68954, CVE-2025-49132, CVE-2024-49762, CVE-2024-34067, CVE-2021-41273, CVE-2021-41176, GHSA-j7f5-gfqm-pcx3) – https://packagist.org/packages/pterodactyl/panel/advisories

**Pelican Panel**
- CVE-2026-92762, authorization for the startup command only in the frontend (CVSS 8.7, fixed in 1.0.0-beta35) – https://www.vulncheck.com/advisories/pelican-panel-before-1.0.0-beta35-authorization-bypass-via-startup
- GHSA-v97c-v3vw-p5ff, node token allows access to servers of other nodes (fixed in 1.0.0-beta24) – https://github.com/pelican/panel/security/advisories/GHSA-v97c-v3vw-p5ff
- Distinction: advisories for `pelicanplatform/pelican` (different project) – https://advisories.gitlab.com/pkg/golang/github.com/pelicanplatform/pelican/

## Licenses
The license sources of third-party components are listed with their check date in [docs/licenses.md](../licenses.md).

## Note on quality
Primary sources (release notes, official docs) are preferred. Comparison articles (dev.to, blogs) only support assessments, not facts. Before every spec, re-check the versions mentioned; they change quickly.
