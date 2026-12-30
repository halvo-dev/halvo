# Halvo v1 – Consolidated parity list (panel + daemon)

As of 2026-12-29 · Source: the four code analyses of the reference projects (maintainer notes)

**Baseline:** every feature of Pelican 1.0 and Pterodactyl 1.x that a user or an admin can see, panel and daemon ([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md)). It replaces the earlier baseline, Pelican 1.0 only ([ADR-0005](../decisions/0005-parity-baseline-pelican-1-0.md)). Two things are left out on purpose: the plugin system and transfers over shared storage. Moving an existing installation to Halvo comes after v1. Section C has the full list.

This is a list of requirements. An entry says what v1 has to do. Each one was checked against the code: a ticked box means that everything in the entry is built and names the tasks that built it. An entry that is only partly built stays open and says what is missing. [Still being built](#still-being-built) sums up the open entries.

## Ground rules for this list

1. **Parity means equivalent function for the user, not the same contract.** Halvo is not Wings-compatible ([ADR-0007](../decisions/0007-own-daemon-not-wings-compatible.md)). Recommendations in the Wings analyses to adopt routes, JSON fields, error texts, websocket event names, config paths (`/var/lib/pelican/...`, `/etc/pelican/...`) or ignore file names (`.pelicanignore`, `.pteroignore`) "1:1 for panel compatibility" **do not apply**. What is adopted is behavior, limits and security logic. [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) makes two exceptions: a compatible client and application API next to Halvo's own (section A8), and `.pteroignore` as a fallback for the ignore file of a backup.
2. Where a Halvo decision changes the reference project, this is noted as **Halvo:** on the entry.
3. Numbers (limits, timeouts) come from the reference project. They are starting values for the spec, not a must.
4. IDs (`P-…` panel, `D-…` daemon) are meant for specs and task files and should remain stable.
5. The sections "Do not adopt" and "Known bugs" are just as binding as the feature list: specs must show that Halvo does not make these mistakes.

## Still being built

As of 2026-12-29. These parts belong to v1 and are not finished, so do not rely on them. A released version can lack more than this: its [release notes](../release/notes/) list the gaps of that version.

| Area | Not finished yet | Entries |
|---|---|---|
| Compatible API | The client and application API that existing Pterodactyl and Pelican clients can use | P-API-01, P-API-02 |
| Protocol version 1.13 | The code is there, but panel and nodes do not agree on this version yet, so the panel refuses these features or shows no values: egg shell mode and package-installing installers, the Hytale sign-in, `regex:` conditions and array edits in config files, stopping a server with the image's own signal, SIGABRT or SIGKILL, the upload and SFTP limits of a node and its key-only login, daemon settings from the panel, load, swap, disks and interface addresses of a node, Docker disk usage, image prune and the diagnostics report from the panel, the schedule task that deletes files, resumable backup downloads, the time zone, crash lock window, log excerpt and a switched-off autostart per server, mount targets outside `/mnt`, the list of skipped mounts, and the display of a start that waits on the node | P-INFRA-01, P-INFRA-07, P-EGG-02, P-SRV-01, P-SRV-05, P-UI-04, P-UI-07, P-UI-08, D-SYS-02, D-SYS-04, D-SYS-06, D-SYS-09, D-SYS-11, D-LIFE-09, D-LIFE-12, D-DOCK-08, D-FS-05, D-PARS-02, D-SFTP-02, D-BACKUP-05 |
| Networks | Host and custom Docker networks on the node, and choosing another subnet when the one of Halvo is taken | P-SRV-01, D-DOCK-05, D-DOCK-06 |
| Eggs | A default egg source that can be reached, and the Pterodactyl default eggs | P-EGG-06 |
| Files | Extracting 7z and rar | P-UI-05, D-FS-09 |
| Nodes | Rootless Docker, and a published container image of the daemon | D-SYS-13 |
| Statistics | RAM of a server without the page cache | D-CONS-06 |
| Settings | The timeouts to the daemon have no effect | P-BASE-04 |
| Opt-in uploads | Upload of panel logs and diagnostics, and telemetry, each with a preview and to an address the operator sets | P-BASE-06, D-SYS-09 |
| Languages | The translations beyond English and German. The panel offers a language once its translation exists. | P-BASE-12 |

D-TRANS-03 stays open on purpose: it is not planned for v1.

## Reference abbreviations

| Abbreviation | File |
|---|---|
| `PO` | `analyses/pelican/00-overview.md` |
| `PI T1`–`T4` | `analyses/pelican/PELICAN_FEATURE_INVENTORY.md`, Part 1–4 (e.g. `PI T2 §1.2`) |
| `TO` | `analyses/pterodactyl/00-overview.md` |
| `T01`–`T04` | `analyses/pterodactyl/01-domain-backend.md` … `04-frontend.md` |
| `PW w1`–`w4` | `analyses/pelican-wings/w1-server.md` … `w4-system.md`, often with feature ID (e.g. `F-FS-12`) |
| `TW 01`–`04` | `analyses/pterodactyl-wings/01-…` … `04-…` |

---

# A. Panel

## A1 Foundation, installation, operations

- [x] **P-BASE-01 Domain model:** user, node, allocation, egg + variables, server + variables, subuser, database, database host, backup, backup target, schedule + task, mount, API key, SSH key, activity log, webhook, role. **Halvo:** one public ID form (prefixed UUIDv7, generated in Go, architecture 01 §3), unique constraints, no dead tables. — `PO §0.2 Phase 1`, `PI T1 §1`, `TO §5 step 1`, `T01 §1` · **Done:** TASK-0008, TASK-0012, TASK-0017
- [x] **P-BASE-02 Validation in the domain layer**, so that UI, API, CLI and services use the same rules. — `PO §0.3 No. 5`, `PI T1 §1.1` · **Done:** TASK-0127, TASK-0135, TASK-0138
- [x] **P-BASE-03 Installer wizard** (requirements, environment, DB, eggs, queue/scheduler) plus CLI variant. **Halvo:** PostgreSQL only ([ADR-0010](../decisions/0010-panel-database-postgresql-only.md)); setup of the restic recovery key ([ADR-0014](../decisions/0014-restic-key-management.md)); fetch eggs from an index, none preinstalled; one-command install followed by a setup wizard in the browser, without preinstalled packages or edited files ([ADR-0021](../decisions/0021-one-command-install-panel-native.md), architecture 09). — `PO §0.2 Phase 1`, `PI T4 §4.2`, `T01 §5` · **Done:** TASK-0111, TASK-0116, TASK-0117, TASK-0118, TASK-0119
- [ ] **P-BASE-04 Settings in the admin area** (name, logo, favicon, debug, avatar source, binary/decimal prefix, navigation layout, 2FA enforcement, trusted proxies incl. "set Cloudflare", captcha, mail incl. test mail, backup throttle, OAuth providers, auto-allocation range, mail notifications individually switchable, timeouts to the daemon, activity retention, rate limits, editable server description, console font, webhook retention). Values from the process environment lock the field. Saving is logged as `audit`. **Halvo:** storage location is free (Pelican writes `.env`). — `PI T1 §4.3`, `T03 §2` · **Open:** the two timeouts to the daemon are stored but nothing reads them, because the daemon opens the connection; it is still to be decided whether they are removed. Everything else in this entry is built.
- [x] **P-BASE-05 Health page** with checks for DB, cache, queue, scheduler heartbeat, disk space, panel version, daemon versions of the nodes, debug mode; badge with the number of failed checks; endpoint `GET /health` with secret (503 on error or stale results) and liveness route. — `PI T1 §4.1`, `PI T4 §3.6` · **Done:** TASK-0090, TASK-0093, TASK-0095, TASK-0096
- [ ] **P-BASE-06 Panel logs:** list by date and level, view, download, delete. Pelican uploads to `logs.pelican.dev` on click. **Halvo:** upload only to an address the operator sets, off by default, with a preview ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)). — `PI T1 §4.1` · **Open:** the opt-in upload (TASK-0543). List, view, download and delete are built.
- [x] **P-BASE-07 Self-update of the panel:** update notice with changelog, preflight (platform, version, permissions, disk space, tools), maintenance mode with bypass for the admin, DB backup, swap, migration, **rollback on error**, status display, can be disabled via environment. **Halvo:** verify releases as **signed** (Pelican only checks a checksum from the same source); signature with an own Ed25519 release key plus Sigstore ([ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md)); plugin compatibility check is dropped ([ADR-0006](../decisions/0006-no-plugin-api-in-v1.md)); Docker deployments update via image. — `PI T1 §4.2`, `PI T4 §4.3`, `PO §0.2 Phase 4` · **Done:** TASK-0112, TASK-0113, TASK-0114, TASK-0118, TASK-0119, TASK-0162
- [x] **P-BASE-08 Dashboard widgets:** version/update, "no nodes yet" onboarding, help links. — `PI T1 §4.2` · **Done:** TASK-0093, TASK-0095
- [x] **P-BASE-09 Scheduler and background jobs:** run schedules, prune activity/webhooks, mark stuck backups as failed (Pelican: 360 min), health checks, transfer batches. — `PO §0.2 Phase 8`, `PI T3 §8–9`, `T01 §5` · **Done:** TASK-0057, TASK-0062, TASK-0068, TASK-0071, TASK-0105
- [x] **P-BASE-10 CLI commands:** create/delete user, disable a user's 2FA, create/configure/list node, bulk power for servers, info, maintenance (image prune, cleanup). — `PI T3 §9.2`, `T01 §5.4` · **Done:** TASK-0008, TASK-0042, TASK-0048, TASK-0092, TASK-0135, TASK-0155, TASK-0181
- [x] **P-BASE-11 Docker Compose deployment** for the panel (with PostgreSQL). **Halvo:** second, documented path; the default is a native `.deb` with PostgreSQL from PGDG ([ADR-0021](../decisions/0021-one-command-install-panel-native.md)). — `PI T4 §4.3` · **Done:** TASK-0114
- [ ] **P-BASE-12 i18n** (the languages Pelican ships, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md); German and English are reviewed, others can start as machine translations and are marked as such) and consistent binary/decimal prefixes (MiB/MB) everywhere. — `PO §0.2 Phase 8`, `PI T4 §4.4`, `TO §5 step 7` · **Open:** only English and German have translations (TASK-0603 to TASK-0608). The units and the language choice are built.

## A2 Authentication and account

- [x] **P-AUTH-01 Login** with username or email (lowercased), lockout after failed attempts, session with remember me, session invalidated after password change. No self-signup. Password login optionally disableable (OAuth/passkey only). — `PI T2 §2.2`, `TO §2.1`, `T02 §7.1–7.4` · **Done:** TASK-0008, TASK-0010, TASK-0011, TASK-0024, TASK-0081
- [x] **P-AUTH-02 Forgot/reset password** and account setup via mail link when the admin does not set a password. **Halvo:** rate limit on password reset (missing in Pterodactyl). — `TO §2.1`, `T02 §7.3` · **Done:** TASK-0067, TASK-0069, TASK-0074, TASK-0075, TASK-0095, TASK-0100, TASK-0127
- [x] **P-AUTH-03 2FA via TOTP** with QR setup, 10 single-use recovery codes, replay protection; password is checked before the 2FA step. — `TO §2.1`, `T02 §7.1–7.2`, `PI T2 §2.5` · **Done:** TASK-0080, TASK-0088, TASK-0089, TASK-0150
- [x] **P-AUTH-04 Email MFA** as a second MFA method. — `PO §0.2 Phase 2`, `PI T2 §2.5` · **Done:** TASK-0088, TASK-0150
- [x] **P-AUTH-05 2FA enforcement:** none / admins only / all; users without MFA are redirected to 2FA setup, the API returns an error. — `PI T2 §2.5`, `PI T1 §4.3` · **Done:** TASK-0081
- [x] **P-AUTH-06 Passkeys** (HTTPS only): register, list, delete, log in with them. — `PI T2 §2.2, §2.5` · **Done:** TASK-0080, TASK-0082, TASK-0088, TASK-0089
- [x] **P-AUTH-07 OAuth login** with link/unlink in the profile, optionally create missing users or link by email (verified email only), CSRF nonce with 5-minute window. Pelican providers: Facebook, X, LinkedIn, Google, GitHub, GitLab, Bitbucket, Slack, Authentik, Discord, Steam. **Halvo:** providers built in, no plugin registry ([ADR-0006](../decisions/0006-no-plugin-api-in-v1.md)); the providers are generic OIDC, Discord, GitHub, Steam, Facebook, X and Bitbucket ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)); the others sign in through OIDC where they support it. — `PI T2 §2.3`, `PI T4 §1.3` · **Done:** TASK-0547, TASK-0708
- [x] **P-AUTH-08 Captcha** on login (Pelican: Cloudflare Turnstile only, with hostname check). **Halvo:** built in; also on password reset; reCAPTCHA as a further provider for Pterodactyl parity, off by default ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)). — `PI T2 §2.4`, `TO §2.1` · **Done:** TASK-0088, TASK-0152, TASK-0154, TASK-0548, TASK-0601
- [x] **P-AUTH-09 Profile:** username, email (changes limited, Pterodactyl 3/24 h), password, timezone, language, avatar (upload optional), navigation layout, console font/size/lines, graph period, delete account (not with own servers, not the last root admin). — `PI T2 §2.5`, `T02 §2.1` · **Done:** TASK-0085, TASK-0088, TASK-0127, TASK-0137, TASK-0176, TASK-0177, TASK-0180, TASK-0546, TASK-0548, TASK-0599, TASK-0639
- [x] **P-AUTH-10 Account API keys:** description, IP/CIDR allowlist, one-time display, last used, maximum count (Pterodactyl 25). **Halvo:** store secrets hashed (see section D). — `PI T2 §2.5`, `PI T3 §1.1`, `T02 §7.5` · **Done:** TASK-0084, TASK-0088
- [x] **P-AUTH-11 SSH keys for SFTP** (RSA, Ed25519, ECDSA, SK keys; SHA-256 fingerprint). — `PI T2 §2.5`, `TO §2.1`, `T01 §1.18` · **Done:** TASK-0087, TASK-0088, TASK-0151, TASK-0153
- [x] **P-AUTH-12 Account activity** (the user's recent events). — `PI T2 §2.5`, `TO §2.1` · **Done:** TASK-0068, TASK-0074, TASK-0100

## A3 Permissions

- [x] **P-PERM-01 Root admin** short-circuits all permissions; the last root admin is protected. — `PO §0.2 Phase 3`, `PI T1 §3` · **Done:** TASK-0008, TASK-0091, TASK-0092, TASK-0155
- [x] **P-PERM-02 Admin roles:** permissions per resource (Pelican: 12 models × 5 actions) plus special permissions (settings, health, see activity IPs, panel logs); roles optionally **restricted to nodes**. **Halvo:** special permission "plugin" is dropped. — `PI T1 §3.2–3.3`, `PO §0.2 Phase 3` · **Done:** TASK-0091, TASK-0095, TASK-0096, TASK-0179, TASK-0181
- [x] **P-PERM-03 Subuser permissions** as strings `group.action` (Pterodactyl: 40 keys in 11 groups); owner has everything; you can only grant permissions you have yourself; the websocket connection is always included. **Halvo:** one permission catalog from a single source for backend and frontend. — `PI T1 §3.4`, `PI T2 §0.3`, `T01 §3`, `TO §5 step 1` · **Done:** TASK-0007, TASK-0008, TASK-0021, TASK-0024, TASK-0041, TASK-0042, TASK-0047
- [x] **P-PERM-04 Other users' resources return 404 instead of 403;** every resource in the route must belong to the server. — `TO §3 No. 2`, `PI T2 §0.2` · **Done:** TASK-0008, TASK-0024, TASK-0042, TASK-0047, TASK-0136, TASK-0184
- [x] **P-PERM-05 Immediate revocation:** on permission change, removal of a subuser, owner change, password change and user deletion, websocket and SFTP sessions on the daemon are terminated immediately. — `TO §2.8, §3 No. 9`, `PW w3 F-API-23` · **Done:** TASK-0024, TASK-0026, TASK-0042, TASK-0046, TASK-0047, TASK-0048
- [x] **P-PERM-06 Permission check memoized per request.** — `PO §0.2 Phase 3` · **Done:** TASK-0042, TASK-0047

## A4 Admin: infrastructure

- [ ] **P-INFRA-01 Nodes:** FQDN, TLS, behind proxy, daemon ports, maintenance mode, RAM/disk with overallocation in %, upload limit, tags, live charts CPU/RAM/disk, system info (daemon version, OS, CPU). **Halvo:** node secrets never in the HTML; overallocation without the special-value trap. — `PI T1 §4.4`, `TO §2.10`, `T03 §1.6` · **Open:** the upload limit of a node cannot be changed until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [x] **P-INFRA-02 Node enrollment:** generate configuration for the daemon, setup command. **Halvo:** short-lived one-time token instead of a permanent auto-deploy key; node auth separate from token signing ([ADR-0011](../decisions/0011-trust-model-ed25519.md)). — `TO §2.10`, `T01 §4.13`, `PW w4 F-SYS-13` · **Done:** TASK-0008, TASK-0010, TASK-0011
- [x] **P-INFRA-03 Locations or tags** for grouping nodes and for auto-deployment. (Pelican uses tags, Pterodactyl locations.) — `TO §2.10`, `PI T1 §4.4` · **Done:** TASK-0128, TASK-0136, TASK-0137
- [x] **P-INFRA-04 Allocations:** IP, hostname or CIDR (/25–/32), ports individually or as a range (max. 1000, 1024–65535), alias; delete individually, several, or per IP. **Halvo:** IPv6 from the start (missing in Pterodactyl). — `PI T1 §4.4`, `TO §2.10`, `TO §4` · **Done:** TASK-0043, TASK-0045, TASK-0046
- [x] **P-INFRA-05 Database hosts** for game server databases: connection test on save, optionally bound to nodes, maximum number of databases. Pelican supports only MySQL/MariaDB. — `PI T4 §3.4`, `T03 §1.4` · **Done:** TASK-0063, TASK-0064, TASK-0065, TASK-0098, TASK-0099
- [x] **P-INFRA-06 Backup targets** (Pelican: backup hosts "local on the node" or S3, bound to nodes or global). **Halvo:** restic repositories local or S3-compatible ([ADR-0013](../decisions/0013-backups-with-restic.md)); nodes write only through the append-only gateway ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)). The target "local on the node" stays for parity and is labeled "no protection if the node is compromised". — `PI T4 §3.3`, `PI T1 §4.4` · **Done:** TASK-0053, TASK-0056, TASK-0058, TASK-0076
- [ ] **P-INFRA-07 Mounts:** host → container path, read-only, restrictable to eggs and nodes, can be enabled by users themselves (`user_mountable`), forbidden sources/targets. — `PI T4 §3.5`, `T03 §1.9` · **Open:** targets outside `/mnt` are left out by every node until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built, also in the web app (TASK-0535, TASK-0558, TASK-0708).
- [x] **P-INFRA-08 Global backup list** in the admin area. — `PI T1 §4.4` · **Done:** TASK-0056, TASK-0058

## A5 Eggs

- [x] **P-EGG-01 Egg management:** Docker images (display name → image), startup command(s), stop command/signal, "started" detection, config file parser, install script (container, entrypoint), egg features, variables with rules, visible/editable per variable, file denylist, tags/groups. **Halvo:** own structured format, rules e.g. as JSON Schema ([ADR-0012](../decisions/0012-own-egg-format-with-import.md)). — `PI T4 §2.1, §2.5`, `T03 §1.10, §3` · **Done:** TASK-0016, TASK-0017, TASK-0019, TASK-0020, TASK-0030, TASK-0033
- [ ] **P-EGG-02 Egg import** from `PTDL_v1/v2` (JSON) and `PLCN_v3` (JSON/YAML), upsert by stable ID, update via URL. **Halvo:** translation into the Halvo format with full validation and a report on rules that cannot be translated; SSRF protection when loading via URL. Eggs that need a shell run in a sandboxed shell mode inside the same container isolation ([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md)). — `PI T4 §2.2–2.3`, `T03 §3`, `T01 §4.12` · **Open:** eggs that need a shell or an installer that installs packages do not run until panel and nodes agree on protocol version 1.13 (TASK-0674). The import itself is built (TASK-0017, TASK-0565, TASK-0566).
- [x] **P-EGG-03 Egg export.** **Halvo:** as `halvo.egg/v1`, `PTDL_v2` or `PLCN_v3`, with a report on what the chosen format cannot carry ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)). — `PI T4 §2.2` · **Done:** TASK-0127, TASK-0569
- [x] **P-EGG-04 Inheritance** `config_from` / `copy_script_from` (Pterodactyl: only within one group, no chains) – map it during import. — `TO §2.12` · **Done:** TASK-0017, TASK-0414, TASK-0566, TASK-0673
- [x] **P-EGG-05 Config placeholders** `{{server.build.*}}`, `{{env.X}}` (replaced by the panel) and daemon placeholders. — `TO §3 No. 5`, `PI T4 §2.4` · **Done:** TASK-0016, TASK-0017, TASK-0018
- [ ] **P-EGG-06 Egg index** in the installer and in the admin area, from which eggs are fetched. — `PO §0.3 No. 9`, `PI T4 §2.6` · **Open:** the default source cannot be reached (TASK-0568), and the Pterodactyl default eggs are not included (TASK-0573). Other sources work.

## A6 Admin: server management

- [ ] **P-SRV-01 Create server (wizard):** owner, node, allocation(s), egg and variables, limits (CPU %, thread pinning, RAM, swap, disk, IO, OOM), feature limits (databases, allocations, backups), image, Docker labels, mounts, skip install, start after install. — `PI T1 §4.4`, `TO §2.11`, `T03 §1.7` · **Open:** a time zone, a server that stays off after a restart of the node, the crash lock window, the console lines after a crash and a free startup command, which needs an egg in shell mode, are refused until panel and nodes agree on protocol version 1.13 (TASK-0674); host and custom networks are missing in the daemon (TASK-0559). The form has all of them (TASK-0708).
- [x] **P-SRV-02 Auto-deployment:** choose node via tags/location and free capacity, assign a free allocation (optionally dedicated IP, port range), also via API. **Halvo:** tags with AND semantics (see bugs). — `PI T3 §7.1, §7.5`, `TO §3 No. 3` · **Done:** TASK-0043, TASK-0128, TASK-0136, TASK-0137, TASK-0138
- [x] **P-SRV-03 Compensation instead of distributed transaction:** if the daemon fails during creation, the server is removed again. **Halvo:** daemon calls via outbox/jobs, idempotent, not inside DB transactions. — `PO §0.2 Phase 5`, `TO §4` · **Done:** TASK-0008
- [x] **P-SRV-04 Server state:** installing, install_failed, reinstall_failed, suspended, restoring_backup, transferring, node maintenance. **Halvo:** real state machine or separate fields instead of a catch-all column. — `PI T1 §2`, `TO §3 No. 1` · **Done:** TASK-0008, TASK-0017, TASK-0048, TASK-0057, TASK-0078, TASK-0105, TASK-0109
- [ ] **P-SRV-05 Change build** (resources, add/remove allocations, switch primary), **change details** (name, owner, external ID, description; revoke the old owner's access), **startup as admin** (change egg, all variables, custom image). Sync to the daemon only for daemon-relevant fields. — `PI T3 §7.3`, `TO §2.11` · **Open:** the same settings as in P-SRV-01 are refused until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built, also skipping the install script on an existing server and the crash policy (TASK-0535, TASK-0708).
- [x] **P-SRV-06 Suspend/unsuspend, reinstall, toggle install status, delete** (normal / forced, keep backups). — `PI T3 §7.2, §7.4`, `TO §2.11` · **Done:** TASK-0017, TASK-0045, TASK-0046, TASK-0048, TASK-0049, TASK-0057, TASK-0058
- [x] **P-SRV-07 Transfer between nodes** with target allocations, resource check, selection of the backups to take along, batches. **Halvo:** backups via restic instead of file copy (see D-BACKUP); cancelling does not mark as successful (see bugs). — `PI T3 §7.6`, `TO §2.11`, `T01 §4.5` · **Done:** TASK-0105, TASK-0109, TASK-0110, TASK-0552
- [x] **P-SRV-08 Create server from backup** (from backup, S3 key or public URL; reads the server description from the backup, matches allocations). **Halvo:** server description as metadata on the restic snapshot instead of as a prelude in the tar.gz. — `PI T1 §4.4`, `PI T4 §3.3`, `PW w1 F-SRV-41` · **Done:** TASK-0057, TASK-0058, TASK-0059. From backups that Halvo made; a foreign archive belongs to the import module (section C).
- [x] **P-SRV-09 Manage server databases as admin.** — `TO §2.11` · **Done:** TASK-0063, TASK-0065, TASK-0098, TASK-0099
- [x] **P-SRV-10 Global search** (name, UUID, IP:port, external ID). — `TO §2.2`, `T02 §1.5` · **Done:** TASK-0045, TASK-0048

## A7 Server panel (end user)

- [x] **P-UI-01 Server list:** own servers and subuser access, admin toggle "show all", live status and resources per row, grid/table. — `PI T2 §2.1`, `TO §2.2` · **Done:** TASK-0010, TASK-0011, TASK-0045, TASK-0047, TASK-0587
- [x] **P-UI-02 Console:** xterm terminal, log backlog, send commands with history, power actions with permission check per action (kill uses the stop permission), live charts CPU/RAM/network/disk, uptime; token refresh and reconnect. — `PI T2 §1.1`, `TO §2.3`, `T04 §3` · **Done:** TASK-0010, TASK-0011, TASK-0034, TASK-0045, TASK-0132, TASK-0137, TASK-0138, TASK-0586
- [x] **P-UI-03 Conflict states lock most pages**, console and activity remain reachable; install output live (admin). — `PI T2 §6` (rebuild checklist), `TO §2.3` · **Done:** TASK-0019, TASK-0045, TASK-0048, TASK-0133, TASK-0137
- [ ] **P-UI-04 Egg features:** patterns in the console output open a dialog: EULA (writes `eula.txt`, restart), Java version (switch image), GSL token, PID limit, Steam disk space. **Halvo:** built in, not as a plugin registry; which features are in v1 is open for the spec (EULA and Java version are mandatory for Minecraft). — `PI T4 §1.3`, `TO §2.3`, `T04 §4` · **Open:** the Hytale sign-in does not work until panel and nodes agree on protocol version 1.13 (TASK-0674). The other dialogs are built.
- [ ] **P-UI-05 File manager:** browse with breadcrumbs, editor with syntax modes (Pterodactyl max. 4 MiB editable), create, rename/move, copy, delete, multi-select, upload via signed URL directly to the daemon with drag & drop, download via signed URL, compress/extract, chmod, pull from URL, search. — `PI T2 §1.2`, `TO §2.4`, `T04 §2.5` · **Open:** extracting 7z and rar (TASK-0577). The rest is built.
- [x] **P-UI-06 Databases:** create (host selection, naming scheme `s{id}_…`), show password (own permission) and rotate, delete, limit per server. — `PI T2 §1.3`, `PI T4 §3.4`, `TO §2.6` · **Done:** TASK-0063, TASK-0065, TASK-0066, TASK-0098, TASK-0099
- [ ] **P-UI-07 Backups:** create (name, ignore list, optionally locked), limit and throttle (2 per 10 min), lock/unlock, download, restore optionally with emptying first, delete (not locked ones), mail when a backup finishes. **Halvo:** restic; download via an export step ([ADR-0013](../decisions/0013-backups-with-restic.md)). — `PI T2 §1.4`, `PI T4 §3.3`, `TO §2.5` · **Open:** a download cannot be resumed until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [ ] **P-UI-08 Schedules:** cron (5 fields), timezone, active/inactive, "only when online", next run, run manually, lock during execution; tasks power/command/backup with order, offset 0–900 s, continue-on-failure, max. 10 tasks; tasks additionally require the permission of the action. — `PI T2 §1.5`, `TO §2.7`, `T01 §4.9` · **Open:** the task that deletes files does not run until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [x] **P-UI-09 Network:** allocations, set primary, notes, remove; users optionally add allocations themselves from the auto port range (limit per server). — `PI T2 §1.6`, `TO §2.9` · **Done:** TASK-0043, TASK-0045, TASK-0046
- [x] **P-UI-10 Subusers:** invite by email (unknown email → account + setup mail), permission matrix, mail on add/remove. — `PI T2 §1.7`, `TO §2.8` · **Done:** TASK-0042, TASK-0045, TASK-0046, TASK-0047, TASK-0069, TASK-0070
- [x] **P-UI-11 Startup:** view/change variables according to egg rules (booleans as `1`/`0`), Docker image from the egg list, startup command with `[hidden]` values. — `PI T2 §1.8`, `TO §2.9` · **Done:** TASK-0045, TASK-0048
- [x] **P-UI-12 Mounts** (mounts users can enable themselves). — `PI T2 §1.9` · **Done:** TASK-0106, TASK-0109
- [x] **P-UI-13 Settings:** SFTP connection details, name and description, reinstall. — `PI T2 §1.10`, `TO §2.9` · **Done:** TASK-0024, TASK-0025, TASK-0026, TASK-0045, TASK-0048
- [x] **P-UI-14 Server activity** with filter by event, admin activity optionally hidden. — `PI T2 §1.11`, `TO §2.9` · **Done:** TASK-0068, TASK-0072, TASK-0074, TASK-0100
- [x] **P-UI-15 Server webhooks** (webhooks per server for `server:*` events). — `PI T2 §1.12`, `PI T4 §3.1` · **Done:** TASK-0071, TASK-0074
- [x] **P-UI-16 Alert banners and in-app notifications.** — `PI T2 §0.6`, `PO §0.2 Phase 8` · **Done:** TASK-0118, TASK-0120, TASK-0123, TASK-0125, TASK-0126

## A8 APIs

**Halvo:** v1 has two APIs. The native one follows Halvo's own OpenAPI contract. Next to it, a compatible client and application API takes the paths, IDs and JSON shapes of Pterodactyl and Pelican, so that existing billing modules, bots and scripts keep working ([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md)). The compatible API is [still being built](#still-being-built).

- [ ] **P-API-01 Client API** (end users): account, API/SSH keys, server list, all server actions incl. websocket token, files, backups, schedules, subusers, databases, allocations. — `PI T3 §4`, `T02 §2` · **Open:** TASK-0527 and TASK-0530 to TASK-0532. Halvo's own client API is built.
- [ ] **P-API-02 Application API** (admin/automation): users, nodes (+ allocations, configuration), servers (+ build, startup, details, suspend, reinstall, transfer, databases), eggs, DB hosts, mounts, roles, webhooks. Keys with permissions per resource. **Halvo:** plugin endpoints are dropped; write includes read; an admin's account key has no automatic full access. — `PI T3 §3`, `T02 §3`, `T02 §9` · **Open:** TASK-0527 to TASK-0529 and TASK-0532. Halvo's own application API is built.
- [x] **P-API-03 Panel ↔ daemon contract:** fetch server configuration (pull, panel is the source of truth), install status, backup/restore/transfer callbacks, SFTP auth, activity ingest, state reset on daemon start. **Halvo:** own contract ([ADR-0007](../decisions/0007-own-daemon-not-wings-compatible.md)); the daemon opens the control channel outbound ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)). The panel sends commands (with command ID) over this daemon-initiated channel instead of calling an HTTP API on the daemon; results arrive as acknowledgements and operation reports instead of callbacks, and after every reconnect `Hello` reports running and finished operations (02 §2, §5). — `PI T3 §5–6`, `T02 §4–5`, `PO §0.3 No. 3` · **Done:** TASK-0007, TASK-0008, TASK-0017, TASK-0024, TASK-0068, TASK-0073
- [x] **P-API-04 Rate limits** per API and per server resource (backup, DB, pull, subuser, websocket, allocation, schedule), configurable. — `PI T3 §1.7`, `T02 §1.8` · **Done:** TASK-0042, TASK-0043, TASK-0047, TASK-0048, TASK-0057, TASK-0062, TASK-0063, TASK-0084, TASK-0098, TASK-0099. The limits per server resource are fixed on purpose, as in the reference projects; the limits of the APIs and of backups are settings.
- [x] **P-API-05 Filters/includes/sorting** and **OpenAPI docs**. **Halvo:** one uniform response shape, correct status codes (409/422/429 instead of 400), updates via PATCH/PUT. — `PI T3 §2`, `TO §4` · **Done:** TASK-0007, TASK-0008, TASK-0591. Halvo's own lists have filters. Sorting and includes are part of the compatible API (P-API-01, P-API-02), which is there for existing tools.
- [x] **P-API-06 Scoped websocket/file tokens** (websocket, file-upload, file-download, backup-download, transfer) with short lifetime (10–15 min). **Halvo:** Ed25519-signed, `aud` = node ([ADR-0011](../decisions/0011-trust-model-ed25519.md)). — `TO §3 No. 6`, `PI T3 §6.3` · **Done:** TASK-0007, TASK-0008, TASK-0010, TASK-0012, TASK-0024, TASK-0057

## A9 Cross-cutting concerns

- [x] **P-CROSS-01 Activity log:** actor, multiple subjects, batch ID, IP (visible only with permission), append-only, pruning (90 days). — `PI T4 §3.2`, `T01 §6` · **Done:** TASK-0068, TASK-0069, TASK-0072
- [x] **P-CROSS-02 Audit log for admin actions** (`audit:*`) with redaction of passwords, secrets, tokens and config JSON; invisible to server owners. — `PI T4 §3.2`, `PO §0.3 No. 6` · **Done:** TASK-0068, TASK-0074
- [x] **P-CROSS-03 Webhooks** global and per server: event selection from a catalog, templates with `{{path}}` placeholders, custom headers (HMAC possible), test send, delivery log with pruning, type detection (e.g. Discord), retry only on rate limit. **Halvo:** webhook types built in (at least "regular" and Discord, [ADR-0006](../decisions/0006-no-plugin-api-in-v1.md)); SSRF protection for target URLs. — `PI T4 §3.1` · **Done:** TASK-0071, TASK-0074, TASK-0075, TASK-0097
- [x] **P-CROSS-04 Mail notifications:** account created, added to/removed from server, install/reinstall finished, backup finished, password reset, test mail; each can be turned off. — `PI T3 §8.3`, `T03 §5` · **Done:** TASK-0070, TASK-0072, TASK-0075, TASK-0097, TASK-0101
- [x] **P-CROSS-05 Security headers.** **Halvo:** incl. CSP and HSTS (missing in both reference projects). — `PO §0.3 Bugs`, `TO §4` · **Done:** TASK-0008

---

# B. Daemon (Halvo Daemon)

## B1 Boot, configuration, operations

- [x] **D-SYS-01 Configuration file** with defaults; secrets via file or env indirection (systemd credentials). **Halvo:** the operator file is never overwritten; runtime values kept separately (e.g. own state file). — `PW w4 F-SYS-16, F-SYS-19`, `PW w4 §7` · **Done:** TASK-0009, TASK-0127, TASK-0131, TASK-0135
- [ ] **D-SYS-02 Config updates from the panel** only for a whitelist of validated keys, body limit, can be disabled. — `PW w4 F-SYS-21, §7`, `PW w3 §6 No. 8` · **Open:** the values from the panel are not sent until panel and nodes agree on protocol version 1.13 (TASK-0674). Panel and daemon sides are built (TASK-0539, TASK-0582).
- [x] **D-SYS-03 Enrollment command** ("configure"): fetches the node configuration from the panel. **Halvo:** one path parameter, create the directory, normalize the URL (bugs in Wings, see below). — `PW w4 F-SYS-13, §6 No. 3` · **Done:** TASK-0009
- [ ] **D-SYS-04 State persistence:** save server states regularly and on shutdown; on boot re-attach running containers, never stop them; start previously running servers; in parallel with a timeout per server. **Halvo:** write atomically, also store `lastCrash`; start the HTTP API early and report "booting". — `PW w1 F-SRV-04/05`, `PW w4 F-SYS-09, §7`, `TW 01 gotcha 23` · **Open:** the panel does not show that a server waits for its start after a restart of the node until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [x] **D-SYS-05 Directory setup, system user, passwd/group and machine-id mounts** for containers. — `PW w4 F-SYS-22/23/25`, `PW w1 F-SRV-15, F-SRV-67` · **Done:** TASK-0127, TASK-0163
- [ ] **D-SYS-06 Timezone:** determine it and pass it to containers. **Halvo:** validate directly with `time.LoadLocation`, do not "sanitize" (bug). — `PW w4 F-SYS-27, §6 No. 6` · **Open:** a time zone per server is refused until panel and nodes agree on protocol version 1.13 (TASK-0674). The time zone of the node is passed on.
- [x] **D-SYS-07 Logging** with rotation. — `PW w4 F-SYS-05, F-SYS-26` · **Done:** TASK-0127, TASK-0135, TASK-0163
- [x] **D-SYS-08 TLS:** file or auto-TLS (ACME). — `PW w3 F-API-03`, `PW w4 F-SYS-10/11` · **Done:** TASK-0116, TASK-0583
- [ ] **D-SYS-09 Diagnostics report** (CLI and API) with redaction of tokens/JWTs. — `PW w4 F-SYS-14`, `PW w3 F-API-18` · **Open:** the report from the panel does not work until panel and nodes agree on protocol version 1.13 (TASK-0674), and the upload is missing (TASK-0543). `halvod doctor` prints the checks on the node.
- [x] **D-SYS-10 Self-update of the daemon.** **Halvo:** signed releases ([ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md)), timeouts, matching platform matrix (Wings: only a checksum from the same source). — `PW w4 F-SYS-15, §6 No. 9, §7` · **Done:** TASK-0112, TASK-0113, TASK-0115, TASK-0118, TASK-0119, TASK-0162
- [ ] **D-SYS-11 System endpoints:** system info (version, Docker, kernel, CPU, RAM, OS), host IPs, usage per mount point, Docker disk usage, image prune. — `PW w3 F-API-17–21`, `PW w4 F-SYS-36–39` · **Open:** load, swap, disks, interface addresses, Docker disk usage and image prune do not work from the panel until panel and nodes agree on protocol version 1.13 (TASK-0674). Version, Docker, kernel, CPU, RAM and OS are shown.
- [x] **D-SYS-12 Connection limits** from `RLIMIT_NOFILE` for HTTP and SFTP. — `PW w4 F-SYS-44b` · **Done:** TASK-0127, TASK-0135, TASK-0163
- [ ] **D-SYS-13 Runtime interface** for container runtime, installer and scheduler; in v1 Docker only ([ADR-0008](../decisions/0008-daemon-root-with-hardened-docker.md)). Docker may run rootless, and the daemon may run from a container image; both are opt-in ([ADR-0047](../decisions/0047-runtime-parity-narrowings.md)). — `PW w1 F-SRV-06`, `PW w4 F-SYS-45, §7` · **Open:** rootless Docker (TASK-0585) and a published image of the daemon (TASK-0684).
- [x] **D-SYS-14 Reject Docker snap**, report cleanly when Docker is not reachable. — `PW w4 F-SYS-07` · **Done:** TASK-0117
- [x] **D-SYS-15 cgroup v2 only:** the install script and the daemon check for cgroup v2 at startup and abort on v1 hosts with a clear message and a fix ([ADR-0025](../decisions/0025-cgroup-v2-only.md)). — new, no reference project · **Done:** TASK-0116, TASK-0117
- [x] **D-SYS-16 User namespaces (userns-remap) by default** on nodes that Halvo installs fresh, can be disabled; on existing Docker installations only a recommendation in `halvo doctor` ([ADR-0028](../decisions/0028-user-namespaces-default-on-new-nodes.md)). — new, no reference project · **Done:** TASK-0018, TASK-0020
- [x] **D-SYS-17 Container runtime vulnerability warning:** check the Docker, runc and kernel versions at startup and periodically against a signed, shipped vulnerability list; only warn, in the panel and in `halvo doctor` ([ADR-0030](../decisions/0030-outdated-container-runtime-warn-only.md), S-14). — new, no reference project · **Done:** TASK-0116, TASK-0144

## B2 Server lifecycle and state machine

- [x] **D-LIFE-01 Server registry** in memory, loaded from the panel with pagination at boot (**Halvo:** with a concurrency limit). — `PW w1 F-SRV-01/02`, `PW w3 §7` · **Done:** TASK-0009
- [x] **D-LIFE-02 Create server** (validated ID, configuration from the panel, install in the background, optional autostart) and **delete** in a fixed order (disconnect sessions, send events, cancel downloads, optionally delete backups, remove container and files). **Halvo:** on error, do not leave it half-deleted. — `PW w1 F-SRV-07/08`, `PW w3 §3.14, §6 No. 26` · **Done:** TASK-0009, TASK-0018, TASK-0048, TASK-0049, TASK-0050
- [x] **D-LIFE-03 Sync with the panel** before every start, before install, on request and after boot; on suspension disconnect websockets and SFTP. The server ID must never change. — `PW w1 F-SRV-09/10`, `TW 01 Security` · **Done:** TASK-0009, TASK-0018, TASK-0049
- [x] **D-LIFE-04 Live adjustment of limits** without restart; the container is recreated on every start. — `PW w1 F-SRV-11, F-SRV-57` · **Done:** TASK-0127, TASK-0132
- [x] **D-LIFE-05 States** offline, starting, running, stopping as an **explicit state machine** with allowed transitions and one ordered event loop per server; every intentional stop goes through `stopping`. — `PW w1 F-SRV-16/17, §7`, `TW 01 gotcha 1` · **Done:** TASK-0009
- [x] **D-LIFE-06 Lifecycle exclusivity:** install, restore and transfer are mutually exclusive (one enum instead of three bools). — `PW w1 §3.2, §6 No. 6, §7` · **Done:** TASK-0018, TASK-0055, TASK-0077, TASK-0078
- [x] **D-LIFE-07 Power actions** start/stop/restart/kill, serialized via a power lock with a wait time; kill bypasses the lock. — `PW w1 F-SRV-18, §7`, `TW 01 gotcha 16` · **Done:** TASK-0009, TASK-0048, TASK-0049
- [x] **D-LIFE-08 Pre-boot checks:** sync, suspension, space, patch config files, optionally check permissions, machine-id. — `PW w1 F-SRV-19` · **Done:** TASK-0018
- [ ] **D-LIFE-09 Crash detection and auto-restart** with crash-loop lock (60 s), clean exit optionally treated as a crash, activity `server:crashed` with the last log lines. **Halvo:** persist the lock across restarts. — `PW w1 F-SRV-20, §6 No. 35, §7` · **Open:** a lock window and a log excerpt other than the default are refused until panel and nodes agree on protocol version 1.13 (TASK-0674). Detection, restart, the persisted lock and the rest of the policy per server are built.
- [x] **D-LIFE-10 Disk limit at runtime:** when exceeded, notice, stop with a grace period, then kill; start blocked. — `PW w1 F-SRV-21`, `TW 01 Security` · **Done:** TASK-0127, TASK-0132
- [x] **D-LIFE-11 Suspension** prevents start, disconnects sessions, stops running servers. — `PW w1 F-SRV-22` · **Done:** TASK-0048, TASK-0049
- [ ] **D-LIFE-12 Stop strategies** from the egg: signal, command via stdin, otherwise Docker stop. — `PW w1 F-SRV-64` · **Open:** the signal of the image, SIGABRT and SIGKILL are not sent until panel and nodes agree on protocol version 1.13 (TASK-0674). The other signals and the command are built.

## B3 Console and resources

- [x] **D-CONS-01 Output pipeline** container → line scanner (64 KiB per line) → startup/feature detection → throttle → ring buffer sinks; slow clients do not block the container. — `PW w1 F-SRV-23, F-SRV-69`, `PW w4 F-SYS-41` · **Done:** TASK-0009
- [x] **D-CONS-02 Console throttle** (Wings: 2000 lines / 100 ms). **Halvo:** token bucket instead of fixed window. — `PW w1 F-SRV-24, §7` · **Done:** TASK-0009, TASK-0560
- [x] **D-CONS-03 "Started" detection** (substring or regex, optionally without ANSI) and **egg feature detection** (deterministic with multiple matches). — `PW w1 F-SRV-25/26, §6 No. 38` · **Done:** TASK-0009, TASK-0018
- [x] **D-CONS-04 Send commands** (HTTP and websocket): control characters forbidden, write timeout, stop command detection per line. — `PW w1 F-SRV-28`, `TW 01 Security` · **Done:** TASK-0009, TASK-0064
- [x] **D-CONS-05 Read console log** (last N lines) and **daemon messages** in the console. — `PW w1 F-SRV-27/29` · **Done:** TASK-0009
- [x] **D-CONS-06 Resource statistics:** RAM (`memory.current` without `inactive_file` of `memory.stat`), limit, CPU, network rx/tx, disk IO, uptime, disk usage. — `PW w1 F-SRV-30` · **Done:** TASK-0709

## B4 Installation

- [x] **D-INST-01 Install/reinstall** in a dedicated installer container with the script from the panel, report back to the panel, reinstall stops first; optionally without egg script. **Halvo:** check the exit code (Pterodactyl Wings does not); the panel always gets a final result. — `PW w1 F-SRV-34/35/37`, `TW 01 gotcha 14` · **Done:** TASK-0018, TASK-0020
- [x] **D-INST-02 Installer resources** = maximum of server and installer limits, own PID limit, tmpfs. — `PW w1 F-SRV-35` · **Done:** TASK-0018
- [x] **D-INST-03 Install log** as a file (0600) with header and live stream into the console; retrievable. **Halvo:** redact env values in the log (Wings writes them in plain text). — `PW w1 F-SRV-36`, `TW 01 Security` · **Done:** TASK-0018, TASK-0128, TASK-0129, TASK-0133, TASK-0136
- [x] **D-INST-04 Image pull** with registry credentials (longest match), progress, fallback to local image, local-only prefix. — `PW w1 F-SRV-58`, `PW w4 F-SYS-29` · **Done:** TASK-0018, TASK-0127, TASK-0131, TASK-0560

## B5 Docker environment and hardening

- [x] **D-DOCK-01 Container specification:** name = server ID, TTY + stdin, env (protected base variables cannot be overridden), labels, non-root user, TCP+UDP ports, bind mounts, tmpfs `/tmp`, DNS, log driver. — `PW w1 F-SRV-56, F-SRV-12`, `TW 01 Security` · **Done:** TASK-0009, TASK-0018, TASK-0044
- [x] **D-DOCK-02 Hardening:** read-only rootfs, `no-new-privileges`, CapDrop, PID limit; installer somewhat less strict, but also `no-new-privileges`. — `PW w1 §6 No. 2`, `TW 01 Security`, [ADR-0008](../decisions/0008-daemon-root-with-hardened-docker.md) · **Done:** TASK-0009, TASK-0018
- [x] **D-DOCK-03 Resource limits:** memory with overhead multiplier (JVM), reservation, swap, PIDs, IO weight only if supported, CPU quota/shares/cpuset; omit CPU fields when unlimited (Java detection). — `PW w1 F-SRV-59, §6 No. 11–14`, `TW 01 gotcha 27/28` · **Done:** TASK-0009, TASK-0031, TASK-0032, TASK-0036, TASK-0132, TASK-0136
- [x] **D-DOCK-04 CPU burst** optionally via feature flag. — `PW w1 F-SRV-60, §7` · **Done:** TASK-0032
- [x] **D-DOCK-05 Docker network:** check/create (IPv4 + IPv6), automatically on subnet conflict. **Halvo:** a new node takes a free range of a fixed list when the default is in use and keeps it (TASK-0710); an existing network and a subnet of the operator are never changed; detect and report deviations instead of silently accepting them; own network/bridge name. — `PW w1 F-SRV-55`, `PW w4 F-SYS-42, §6 No. 5, §7` · **Done:** TASK-0710
- [x] **D-DOCK-06 Network modes:** default, force outgoing IP, macvlan, host and custom networks (the last two only where the operator allows them on the node, [ADR-0047](../decisions/0047-runtime-parity-narrowings.md)); redirect loopback allocations to the Docker interface IP. — `PW w1 F-SRV-61/62`, `PW w4 F-SYS-43` · **Done:** TASK-0559
- [x] **D-DOCK-07 Attach before start, reattach on stream loss** (3 per 5 min), never mark unmanaged containers as offline. — `PW w1 F-SRV-63, §6 No. 10` · **Done:** TASK-0127, TASK-0132
- [x] **D-DOCK-08 Custom mounts** only under allowed paths after symlink resolution, parent directories not writable by the container user, report skipped mounts. — `PW w1 F-SRV-66`, `TW 01 Security` · **Done:** TASK-0558, TASK-0674

## B6 File system sandbox and file operations

- [x] **D-FS-01 FD-based sandbox** (`openat2` with `RESOLVE_BENEATH|RESOLVE_NO_MAGICLINKS` or `os.Root`) incl. detection of replaced server folders. No pure path string checks. — `PW w2 F-FS-01/03, §6 No. 1, §7`, `TW 02 §1` · **Done:** TASK-0005, TASK-0022, TASK-0050
- [x] **D-FS-02 Open regular files only** (`O_NONBLOCK`, type check on the handle; no FIFOs, sockets, devices), stat from the opened handle (TOCTOU). — `PW w2 F-FS-04/06`, `TW 02 Security 4` · **Done:** TASK-0005, TASK-0022
- [x] **D-FS-03 Read, list (folders first), stat with MIME type, search** (≥ 3 characters, glob/substring, depth limit, skip list). **Halvo:** search with result and time limit, configurable skip list. — `PW w2 F-FS-06–10, §7` · **Done:** TASK-0023, TASK-0128, TASK-0130, TASK-0133. The API returns the kind and the name of an entry and no MIME type; the compatible API derives one.
- [x] **D-FS-04 Write:** **Halvo:** a single, **atomic** write path (temp + rename) for all operations, with space reservation. — `PW w2 F-FS-11/12, §6 No. 10, §7` · **Done:** TASK-0005, TASK-0018, TASK-0022
- [ ] **D-FS-05 Upload** (multipart, streaming, size limit, one-time token), **download** via token with Range/HEAD, reusable. — `PW w2 F-FS-14, F-FS-64`, `PW w3 F-API-48–50` · **Open:** the size limit of the node is not sent until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [x] **D-FS-06 Create folder, copy (naming scheme "copy"), rename/move (never overwrites), delete** (never the root), empty the root for restore. — `PW w2 F-FS-15–22` · **Done:** TASK-0005, TASK-0023, TASK-0054, TASK-0130, TASK-0133, TASK-0173, TASK-0578
- [x] **D-FS-07 Symlinks:** create (SFTP only) and restore during restore. **Halvo:** the target must be inside the server root. — `PW w2 F-FS-18/19`, `TW 02 Security 3` · **Done:** TASK-0005, TASK-0022, TASK-0054, TASK-0173, TASK-0575
- [x] **D-FS-08 chmod/chown:** chown to the server user, recursive without following symlinks. **Halvo:** no setuid/setgid/sticky via chmod. — `PW w2 F-FS-23/24`, `TW 02 Security 15` · **Done:** TASK-0005, TASK-0022, TASK-0054, TASK-0173
- [ ] **D-FS-09 Compress** (zip, tar.gz, tar.bz2, tar.xz) and **extract** (all common formats, single-file decompression) with space pre-check, name length ≤ 4096, do not extract an archive over itself, cancellable. — `PW w2 F-FS-26–28`, `TW 02 Security 8` · **Open:** extracting 7z and rar (TASK-0577). The rest is built.
- [x] **D-FS-10 Disk accounting** with reservations, hardlink rules, "an error never lowers usage". **Halvo:** optionally count blocks, hardlink dedupe via map. — `PW w2 §3.3, §7`, `TW 02 §2` · **Done:** TASK-0005, TASK-0018, TASK-0022, TASK-0023
- [x] **D-FS-11 Kernel project quotas** (ext4/XFS) optional. **Halvo:** robust project ID management, start check correct with unlimited disk. — `PW w2 F-FS-30/31, §6 No. 11–13, §7` · **Done:** TASK-0031, TASK-0032, TASK-0036
- [x] **D-FS-12 File denylist from the egg** (gitignore syntax). **Halvo:** centrally in one operations layer, every operation declares follow/no-follow; live-updatable on sync; no bypass via symlinks, rename, rmdir, chmod or archive source. — `PW w2 F-FS-62, §6 No. 3, §7`, `TW 02 Security 6` · **Done:** TASK-0128, TASK-0130, TASK-0138, TASK-0694
- [x] **D-FS-13 Typed error codes** with HTTP mapping (404 escape/not found, 403 denylist, 400 otherwise). **Halvo:** own catalog, not Wings' texts. — `PW w2 F-FS-63`, `PW w3 §7` · **Done:** TASK-0005, TASK-0021, TASK-0023, TASK-0130

## B7 Config parser (egg config files)

- [x] **D-PARS-01 Patch config files before every start,** in parallel, with panic recovery per file; file name with variables; `create_file`. — `PW w2 F-FS-45–47`, `PW w1 F-SRV-14` · **Done:** TASK-0018
- [ ] **D-PARS-02 Formats** properties, yaml, json, ini, xml, toml, file, with `if_value` and `regex:`. **Halvo:** uniform semantics of `if_value` and placeholders across all formats; TOML and YAML comment-preserving; integers without `.000000`. — `PW w2 F-FS-48–54, §6 No. 20–25, §7`, `TW 01 gotcha 9, 19–22` · **Open:** conditions with `regex:` and edits of array elements are not sent until panel and nodes agree on protocol version 1.13 (TASK-0674). The formats are built.
- [x] **D-PARS-03 DoS limits:** 64 MiB input/output, XML depth, YAML alias budget; leave the file unchanged if nothing changes. — `PW w2 §6 No. 6, §7`, `TW 01 Security` · **Done:** TASK-0018, TASK-0134
- [x] **D-PARS-04 Daemon placeholders** only for non-critical values (Wings: only the Docker interface IP). — `PW w2 F-FS-55`, `TW 01 Security` · **Done:** TASK-0018

## B8 SFTP

- [x] **D-SFTP-01 SSH server with SFTP subsystem only** (port 2022), Ed25519 host key generated automatically (0600), modern algorithm list. — `PW w2 F-FS-33/34`, `TW 02 Security 12/13` · **Done:** TASK-0022, TASK-0023, TASK-0026
- [ ] **D-SFTP-02 Auth against the panel** with password or SSH key; username scheme `user.servershortid` with regex pre-filter; key-only and read-only mode. — `PW w2 F-FS-35–37`, `T02 §7.8` · **Open:** the key-only mode of a node cannot be turned on until panel and nodes agree on protocol version 1.13 (TASK-0674). The rest is built.
- [x] **D-SFTP-03 Permissions per operation** (`file.read`, `file.read-content`, `file.create`, `file.update`, `file.delete`), locked during suspension and protected states; sessions are terminated on status change. — `PW w2 F-FS-38/42` · **Done:** TASK-0022
- [x] **D-SFTP-04 Operations** Read, Write, Setstat (mode), Rename, Rmdir, Mkdir, Symlink, Remove, List, Stat; quota errors as `SSH_FX_QUOTA_EXCEEDED`. **Halvo:** Write respects flags (append/offset), Remove on folders not recursive, support Setstat truncate or reject it instead of silently returning OK. — `PW w2 F-FS-39/40, §7`, `TW 02 gotchas 10–13` · **Done:** TASK-0022, TASK-0574, TASK-0575, TASK-0683
- [x] **D-SFTP-05 DoS hardening:** handshake timeout, limits for unauthenticated connections in total and per IP or /64, per user+server, channels and open files per session, reject extended setstat. — `PW w2 F-FS-41, §6 No. 5` · **Done:** TASK-0022, TASK-0574
- [x] **D-SFTP-06 Activity** for SFTP write access, aggregated per minute and sent to the panel. — `PW w2 F-FS-43`, `PW w4 F-SYS-35` · **Done:** TASK-0073, TASK-0075

## B9 Remote downloader and SSRF

- [x] **D-NET-01 Pull from URL:** background or foreground, max. 3 in parallel per server (**Halvo:** checked atomically), progress (**Halvo:** via websocket event), cancel without partial files, can be disabled. — `PW w2 F-FS-56/60/61, §7`, `PW w3 F-API-47` · **Done:** TASK-0128, TASK-0133, TASK-0138, TASK-0579
- [x] **D-NET-02 SSRF protection:** check all IPs before connecting and check the actually connected address again in the dialer; block everything except globally routable unicast (incl. NAT64, CGNAT, `0.0.0.0/8`); allowlist; no proxy; redirects handled manually with re-check (max. 10). **Halvo:** one shared "safe HTTP client" for pull, restore downloads, egg update and webhooks. — `PW w2 F-FS-57/58, §6 No. 4`, `PW w3 §7`, `PW w4 F-SYS-44` · **Done:** TASK-0012, TASK-0017, TASK-0076, TASK-0097, TASK-0175, TASK-0579
- [x] **D-NET-03 File name** from Content-Disposition (optional), parameter or URL, always reduced to the basename. — `PW w2 F-FS-59` · **Done:** TASK-0127, TASK-0133

## B10 Backups and restore (restic)

- [x] **D-BACKUP-01 Create backup** with ignore list (gitignore syntax, request or file in the server folder), write limit, report back to the panel (size, ID). **Halvo:** restic snapshot in a local or S3 repository ([ADR-0013](../decisions/0013-backups-with-restic.md)), written through the append-only gateway ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)); a node-local target is labeled "no protection if the node is compromised"; Halvo's own ignore file name. — `PW w1 F-SRV-38–40, F-SRV-47`, `TW 04 §1` · **Done:** TASK-0055, TASK-0059, TASK-0076, TASK-0077
- [x] **D-BACKUP-02 Server description in the backup**, so that a new server can be created from it (Pelican `.pelicanconfig`). **Halvo:** as snapshot metadata. — `PW w1 F-SRV-41`, `PI T4 §3.3` · **Done:** TASK-0055, TASK-0077
- [x] **D-BACKUP-03 Restore** from the own or another (also deleted) server on the same node; optionally empty the directory **only after full verification**; server locked meanwhile; notify the panel only after unlocking; progress instead of one event per file. — `PW w1 F-SRV-42/43, §7`, `PW w3 §3.21` · **Done:** TASK-0054, TASK-0055, TASK-0057, TASK-0059, TASK-0078, TASK-0173
- [x] **D-BACKUP-04 Delete** single backups, all backups, and "kept" backups of deleted servers. **Halvo:** ~~control `forget`/`prune` so that a compromised node cannot delete everything (open, ADR-0013)~~ **Superseded ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)):** only the panel runs `forget`/`prune`, explicitly by known snapshot ID; nodes cannot delete through the gateway. — `PW w1 F-SRV-45`, `PW w3 F-API-53–55` · **Done:** TASK-0055, TASK-0056, TASK-0059, TASK-0077
- [ ] **D-BACKUP-05 Download** of a backup as a file. **Halvo:** export step snapshot → archive. — `PW w3 F-API-49`, [ADR-0013](../decisions/0013-backups-with-restic.md) · **Open:** a download cannot be resumed until panel and nodes agree on protocol version 1.13 (TASK-0674). The export and the download are built.
- [x] **D-BACKUP-06 Locking, limit, rotation** (delete the oldest unlocked successful backup for schedule backups) – logic in the panel, execution in the daemon. **Halvo:** the daemon only creates and restores backups; rotation is selected **and deleted** by the panel (or its worker), explicitly by snapshot IDs known to the panel ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md), architecture 04 §2). — `TO §3 No. 8`, `PI T4 §3.3` · **Done:** TASK-0056, TASK-0057, TASK-0062
- [x] **D-BACKUP-07 Key** comes per server from the panel, recovery key as a second repo key ([ADR-0014](../decisions/0014-restic-key-management.md)); one recovery secret per instance, own recovery key per repository ([ADR-0023](../decisions/0023-recovery-key-one-secret-per-repo.md)). — new, no reference project · **Done:** TASK-0053, TASK-0056, TASK-0059, TASK-0077

## B11 Transfers

- [x] **D-TRANS-01 Outgoing (source node):** stop the server, stream data and selected backups to the target node, progress, cancel. — `PW w1 F-SRV-48/50`, `PW w3 F-API-56/57` · **Done:** TASK-0104, TASK-0107, TASK-0110, TASK-0161
- [x] **D-TRANS-02 Incoming (target node):** claim per server, never touch existing servers/data (replay protection), checksum (SHA-256), backups staged and taken over atomically, only the target reports success, full cleanup on error, cancel. **Halvo:** cancelling works (bug in Wings), panel notification with retry. — `PW w1 F-SRV-49/52, §6 No. 7`, `PW w3 F-API-58/59, §6 No. 15/27, §7` · **Done:** TASK-0104, TASK-0105, TASK-0107, TASK-0110
- [ ] **D-TRANS-03 Optional:** shared storage mode (no data copy). Not in v1, transfers always stream the files ([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md), amendment 2026-12-27). — `PW w1 F-SRV-51` · **Open:** not planned for v1, see the entry.
- [x] **D-TRANS-04 Backups during transfer:** **Halvo:** with restic, access of the target node to the same repository is enough instead of a copy, if the backup target is not node-local. — new · **Done:** TASK-0105, TASK-0107, TASK-0110

## B12 HTTP API, websocket, tokens

- [x] **D-API-01 HTTP server with Slowloris protection:** deadlines until authentication, header timeout, connection limit; request ID; uniform error format; panic recovery; token masking in logs; trusted proxies; CORS. **Halvo:** middleware per group (real 404), config changes live or with a "restart required" notice. — `PW w3 F-API-01–09, §6 No. 9/19/20, §7` · **Done:** TASK-0009, TASK-0022, TASK-0023, TASK-0583
- [x] **D-API-02 Node auth** constant-time, rotatable without restart, optional panel IP allowlist. **Halvo:** separate from token signing ([ADR-0011](../decisions/0011-trust-model-ed25519.md)); the node authenticates with its node key when it opens the outbound control channel ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md), 02 §3); the daemon has no inbound control API, so the panel IP allowlist has no control path to protect. — `PW w3 F-API-10/11` · **Done:** TASK-0009
- [x] **D-API-03 Token verification** with scopes (websocket, file-upload, file-download, backup-download, transfer), fail-closed. **Halvo:** Ed25519, check `aud`/`iss`/`nbf`/`exp`; one-time upload tokens correct (check scope before consumption). — `PW w3 F-API-12–16, §6 No. 4/5/11` · **Done:** TASK-0009, TASK-0012, TASK-0022, TASK-0023, TASK-0055
- [x] **D-API-04 Token revocation:** per user×server with timestamp, tokens issued before the daemon boot time invalid (as long as the revocation list is not persistent). — `PW w3 F-API-14, §6 No. 3` · **Done:** TASK-0023, TASK-0024
- [x] **D-API-05 Server endpoints** for lifecycle, power, commands, logs, install logs, sync, files, backups, transfers (own contract). **Halvo:** lifecycle, power, commands, sync, install, backups and transfers are panel→daemon commands over the daemon-initiated control channel ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md), 02 §2), not HTTP endpoints on the daemon. Only the data path (console and logs via WebSocket, file upload/download, backup download, the node-to-node transfer stream) stays on the daemon's HTTPS/WebSocket API. — `PW w3 F-API-24–59` · **Done:** TASK-0009, TASK-0023, TASK-0055
- [x] **D-API-06 Websocket:** origin check, read limit, max. connections per server, auth timeout, token refresh, permission-based filtering, commands (set state, send command, send logs, send stats), event streaming (console, status, stats, install, backup, transfer, daemon message, feature match, deleted), rate limits per event, forced disconnect (suspension, deletion, deauthorization). **Halvo:** messages per connection processed sequentially; on an expired token report once and pause instead of event spam; event names free. — `PW w3 F-API-60–65, §6 No. 10/22/23, §7`, `T04 §3` · **Done:** TASK-0009, TASK-0023, TASK-0049
- [x] **D-API-07 Panel client:** retry with backoff only on 5xx, not on 4xx; credentials rotatable; no redirect traps. **Halvo:** this is the client side of the outbound control channel ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)): reconnect with backoff, retry only transient errors, never rejections; node key rotatable (02 §4). — `PW w3 F-API-66–71, §6 No. 35` · **Done:** TASK-0009

## B13 Activity buffer

- [x] **D-ACT-01 Local activity buffer** with delivery to the panel, cursor, split on 4xx, upper bound with pruning; SFTP events aggregated per minute. — `PW w4 F-SYS-33–35, §6 No. 13/14, §7`, `TW 04 §9` · **Done:** TASK-0068, TASK-0073

---

# C. Deliberately not in v1

| Function | Reason | Source |
|---|---|---|
| **Import module:** moving the data of a Pterodactyl or Pelican panel to Halvo (users, nodes, servers, schedules and the rest) | after v1, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) | – |
| **Import module:** taking over an existing Wings node with its server files | after v1, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) | – |
| **Import module:** importing backups that Pterodactyl or Pelican made | after v1, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) | – |
| **Import module:** creating a server from a foreign archive, by S3 key or public URL | after v1, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md); from a Halvo backup it is part of v1 (P-SRV-08) | `PI T4 §3.3` |
| Plugin system (manifest, hub, load order, safe mode, Composer packages) and UI hooks | after v1, [ADR-0006](../decisions/0006-no-plugin-api-in-v1.md) and [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) | `PO §0.2 Phase 9`, `PI T4 §1` |
| Themes and language packs as plugins (theme selection, forced theme) | follows from ADR-0006; i18n itself is v1 | `PI T2 §2.6`, `PI T1 §4.3` |
| Application API endpoints for plugins | follows from ADR-0006 | `PI T3 §3.8` |
| Plugin compatibility check during self-update | follows from ADR-0006 | `PI T1 §4.2` |
| Panel on SQLite, MySQL, MariaDB | [ADR-0010](../decisions/0010-panel-database-postgresql-only.md) | `PO §0.1 Stack` |
| Wings compatibility (running nodes with the original Wings, mixed operation during transfers) | not planned, [ADR-0007](../decisions/0007-own-daemon-not-wings-compatible.md) | `TO §1`, `PW w1 §7` |
| Transfers over shared storage without copying the files | can follow in v1.x, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md), amendment 2026-12-27 | `PW w1 F-SRV-51` |
| Features that Pterodactyl 2.0 or later upstream releases introduced | v1.x scope, [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md) | – |
| Daemon on macOS | Linux only (01) | `PW w4 F-SYS-52, §6 No. 10` |
| Rootless operation of the daemon itself | [ADR-0008](../decisions/0008-daemon-root-with-hardened-docker.md); only Docker may run rootless ([ADR-0047](../decisions/0047-runtime-parity-narrowings.md)) | `PW w4 F-SYS-24` |
| Profile export/import, Halvo account | [ADR-0002](../decisions/0002-v1-fully-local.md), [ADR-0003](../decisions/0003-no-profile-export-in-v1.md) | – |
| MC live values, two-stage reboot, Pro features | [ADR-0004](../decisions/0004-v1-pure-parity.md) (v2) | – |

The [roadmap after v1](../roadmap-after-v1.md) says what follows. Earlier versions of this table also had egg export, the Hytale sign-in, opt-in telemetry and a container image of the daemon. [ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md), [ADR-0047](../decisions/0047-runtime-parity-narrowings.md) and [ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md) made them part of v1.

---

# D. Do not adopt (pitfalls of the reference projects)

## D1 Security

- **API tokens reversibly encrypted** instead of hashed, comparison not constant-time. → SHA-256 + constant-time comparison. — `TO §4`, `T02 §9.1`, `PO §0.3 No. 2`
- **Admin account key with full access to the Application API**; r/w bitmask where write does not include read. — `TO §4`, `T02 §9.2–3`
- **Node secrets in the admin HTML** and in plain text in the config view; **one secret for API auth and JWT signing**. → [ADR-0011](../decisions/0011-trust-model-ed25519.md). — `TO §4`, `T03 §9.2`, `T02 §9.5`, `PW w3 §6 No. 1`
- **TLS verification to the daemon only in production**, no CSP/HSTS, captcha by default with public keys, password reset without rate limit. — `TO §4`, `PO §0.3 Bugs`
- **Permanent auto-deploy key** with full node write permission. — `TO §4`
- **Updates without signature** (`p:upgrade` with no verification at all; Pelican and Wings only a checksum from the same source; Wings update without timeout). — `TO §4`, `T03 §9 No. 5`, `PW w4 §6 No. 9`
- **Addon hooks** that run arbitrary executables with root privileges during upgrade. — `T03 §9 No. 7`
- **Egg import bypasses validation.** — `TO §4`
- **Only one admin level, no audit log** (Pterodactyl). → Admin roles + audit. — `TO §4`
- **Symlinks to arbitrary targets** and **denylist bypass** via symlinks, rename, rmdir, chmod, archive source. — `TW 02 Security 3/6`, `PW w2 §6 No. 3`
- **setuid bit settable via chmod** (raw mode passed to the syscall). — `TW 02 Security 15`
- **Process-wide TLS disabling** (`--ignore-certificate-errors` changes the default transport). — `PW w4 §6 No. 8`
- **Custom header protection case-sensitive** in the panel client (auth header can be overridden). — `PW w3 §6 No. 13`
- **CORS `*` with credentials.** — `PW w3 §6 No. 14`
- **Two separate SSRF implementations** with different rules; restore download without overall timeout. — `PW w3 §6 No. 6`
- **Install log with all env variables in plain text.** — `TW 01 Security`

## D2 Data model and logic

- **Catch-all status column** with multiple meanings (unsuspend loses `install_failed`, daemon restart marks aborted installs as installed). — `TO §3 No. 1, §4`
- **Primary allocation modeled twice**, missing unique constraints, dead tables. — `TO §4`
- **Overallocation `-1`** = "unlimited" according to the UI, but calculates with 99 %; **port 1024** cannot be assigned; **no IPv6**; **OOM checkbox inverted**. — `TO §4`
- **Laravel rule strings and JSON-in-JSON** in the egg format. → [ADR-0012](../decisions/0012-own-egg-format-with-import.md). — `TO §4`
- **Four ID schemes.** → one public ID. — `TO §4`
- **Daemon calls inside DB transactions.** → Outbox/jobs, idempotent. — `TO §4`
- **Inconsistent API shapes**, updates via POST, errors as 400 instead of 409/422/429. — `TO §4`
- **Settings in `.env`** with a queue restart after every save (Pelican) – choose the storage location freely for Halvo. — `PO §0.3 No. 7`
- **Seeder overwrites local changes to bundled eggs on every upgrade.** — `T03 §9 No. 20`
- **Daemon rewrites the operator config on every boot** (comments lost). — `PW w4 §6 No. 1`
- **Event processing in a separate goroutine each** (order not guaranteed) for server events and websocket messages. — `PW w1 §6 No. 26`, `PW w3 §6 No. 23`, `TW 01 gotcha 5`
- **State push to the panel on every call**, even without a change and without a timeout. — `PW w1 §6 No. 27`
- **Non-atomic writing** of files and `states.json`. — `PW w2 §6 No. 10`, `TW 01 gotcha 23`
- **Backup checksum SHA-1** for backups, SHA-256 for transfers. — `PW w1 §6 No. 24, §7`

## D3 Frontend

- **Outdated stack** and four parallel state/fetch patterns. — `TO §4`
- **Downloads and bulk actions not tied to permissions**, no redirect on 401. — `TO §4`
- **No i18n, weak accessibility** (focus outline removed, clickable divs, modals without focus trap). — `TO §4`, `T04 §8`

---

# E. Known bugs in the original (build correctly in Halvo)

The Pelican Panel bugs are marked as *unverified* in the analysis. According to the analysis, the Wings bugs are verified in the code unless noted otherwise.

## E1 Pelican Panel — `PO §0.3 "Known bugs/pitfalls"`

- Cache key of the file search is not scoped to the server.
- Creating a subuser is not written to the activity log.
- Comparisons with null limits in the UI (null vs. 0 = unlimited).
- `cancelTransfer` marks the transfer as successful.
- Tag-based deployment matches **any** tag instead of all.
- TLS verification to the daemon disabled outside of production.
- Security headers without CSP.

## E2 Pterodactyl Panel — `TO §4`, `T03 §9`

- Backup success in the frontend always `true`; labels in the network chart swapped.
- Pull-from-URL exists in the backend, not implemented in the frontend (`TO §2.4`).
- `p:upgrade`: PHP version check does not abort when PHP is too old (missing `return`) (`T03 §9 No. 5`).
- `continue-on-failure` for tasks only applies to connection errors to the daemon (`TO §3 No. 7`).

## E3 Wings (Pelican Wings, partly also Pterodactyl Wings)

- Integer variables are formatted as `25565.000000`. — `PW w1 §6 No. 21`, `TW 01 gotcha 9`
- Backup: an error when reporting success to the panel is lost, the archive is deleted anyway. — `PW w1 §6 No. 22`, `TW 01 gotcha 12`
- Empty stop type ends up as SIGKILL; the "no stop configuration" branch is dead. — `PW w1 §6 No. 25`
- Transfer source: possible goroutine leak on non-200 from the target (not verified). — `PW w1 §6 No. 28`
- Transfer status without transition check, `cancelling` gets overwritten. — `PW w1 §6 No. 29`
- Restore reports "Completed" even on errors; one event per file. — `PW w1 §6 No. 34`, `PW w3 §6 No. 25`
- Crash-loop lock only in RAM. — `PW w1 §6 No. 35`
- `SERVER_IP` is replaced in the shared slice (side effect). — `PW w1 §6 No. 32`, `TW 01 gotcha 11`
- Install exit code is not checked (Pterodactyl Wings only; Pelican Wings checks). — `TW 01 gotcha 14`, `PW w1 F-SRV-37`
- `throttles.enabled` is never evaluated. — `TW 01 gotcha 8`
- SFTP write always truncates (no resume/append), SFTP remove/rmdir recursive, setstat truncate does nothing and reports OK. — `PW w2 §6 No. 9`, `TW 02 gotchas 10–13`
- Quotas: start check always fails with unlimited disk (not verified); `/etc/projid` is overwritten completely; limit change has no effect in quota mode. — `PW w2 §6 No. 11–13`
- File search writes multiple JSON responses; config skip list is ignored. — `PW w2 §6 No. 19`, `PW w3 §6 No. 17/18`
- Download limit 3 not atomic; cancelled downloads leave partial files; progress not via websocket. — `PW w2 §6 No. 28/29`, `PW w3 §6 No. 29`
- `DELETE /api/transfers/:server` always panics, incoming transfers cannot be cancelled. — `PW w3 §6 No. 15`
- 504/400 for timeout/cancel is never sent (always 500). — `PW w3 §6 No. 16`
- Expired websocket token: `token expired` never arrives, instead `jwt error` for every event. — `PW w3 §6 No. 22`
- Server deletion stays half-deleted on error. — `PW w3 §6 No. 26`
- Transfer successful, panel notification failed → server stays `transferring` permanently. — `PW w3 §6 No. 27`
- Invalid backup ID in the download token → 500 instead of 404; missing install logs → 500 instead of 404. — `PW w3 §6 No. 31/33`
- One-time upload token is consumed before the scope check; empty `unique_id` shares a slot. — `PW w3 §6 No. 11`
- Token env override: token reset in the panel leads to 500, panel and daemon drift apart. — `PW w4 §6 No. 2`
- `configure -c <path>` does not write to `<path>`, does not create the directory, rejects a panel URL with `/`. — `PW w4 §6 No. 3`
- Timezone sanitizing turns `Etc/GMT+5` into `Etc/GMT` and makes `America/Port-au-Prince` invalid. — `PW w4 §6 No. 6`
- ISPN setting does not survive a restart; an existing Docker network is never adjusted. — `PW w4 §6 No. 4/5`
- Copy naming scheme broken after 50 copies. — `PW w2 §6 No. 18`, `TW 02 gotcha 5`
- `ReadDir` reads info via an already closed dir FD (Pterodactyl Wings `ufs` only). — `TW 02 gotcha 2`

---

# F. Open questions for the specs

1. ~~**Approval of this list** by Jonas (tracked in 04 as "free scope v1").~~ **Superseded ([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md)):** the scope of v1 is decided there.
2. Which ~~OAuth providers, captcha providers,~~ webhook types and egg features are built in (P-AUTH-07, P-AUTH-08, P-CROSS-03, P-UI-04). **Superseded for the providers ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)).**
3. restic: ~~deletion protection against compromised nodes~~, export for download, ~~transfer of backups~~ (ADR-0013, D-BACKUP-04/05, D-TRANS-04). **Superseded ([ADR-0022](../decisions/0022-backup-deletion-protection-append-only-gateway.md)):** deletion protection via the append-only gateway; on a transfer the target node gets gateway access to the repository. Still open: the export step for the download (proposal: `restic dump`, architecture 04 §1).
4. Engines for game server database hosts (ADR-0010, P-INFRA-05).
5. ~~Upload target for panel logs and diagnostics reports, or drop it (P-BASE-06, D-SYS-09).~~ **Superseded ([ADR-0048](../decisions/0048-egg-export-and-opt-in-integrations.md)):** an address the operator sets.
6. Acceptance criteria per area; starting point: test list in `T03 §7`.
7. Build order. Proposal from `TO §5`: foundation → infrastructure/daemon contract → eggs → server lifecycle → real-time (console, files, SFTP) → core product (subusers, backups, DBs, schedules, activity, mails) → expansion (transfers, mounts, egg features, admin roles, i18n). Because of ADR-0018, it is advisable to build the file sandbox (D-FS) and egg import (P-EGG-02) early.
