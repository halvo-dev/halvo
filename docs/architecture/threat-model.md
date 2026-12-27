# Threat model Halvo v1

- **As of:** 2026-11-22 · **Status:** Draft for review by Jonas
- **Applies to:** Halvo Panel, Halvo Daemon, installation, releases (v1)
- **Basis:** Architecture draft ([README.md](README.md), 01–09) and ADR-0001 to ADR-0030. In case of conflict, the ADR applies.
- **How to read:** as in the architecture draft. **Recommendation** counts as a working assumption, **To decide (Jonas)** has an ID `T-Ex` and is presented as a card; all four T-E points are decided (§7). All sources retrieved on 2026-11-22 (list at the end).

## 0. Summary

- **The main attacker is our own customer:** A server owner or subuser can run arbitrary code in their own container (plugins, mods, startup command). Almost all severe vulnerabilities of the reference projects in 2025/2026 start from exactly this attacker and lead, via confusion of permissions, tokens or nodes, to the entire node.
- **The three most dangerous chains** for Halvo: (1) tenant → container escape → root on the node; (2) tenant → read a secret of the node or panel → forge all servers; (3) attacker → panel admin → all nodes. Against each there are at least two independent layers of protection (table §5).
- **From 26 evaluated advisories** of the reference projects come 16 binding security rules `S-01` to `S-16` (§6). They belong in `AGENTS.md` and in every spec.
- **Jonas decided four points on 2026-11-22** (§7, ADR-0027 to ADR-0030): for whom the isolation must hold, whether user namespaces become the default, whether admins need two-factor, and how strictly the daemon reacts to outdated Docker/runc.

## 1. Method

**Recommendation.** Lightweight, document-based process instead of a tool:

- **Four questions** following the Threat Modeling Manifesto and the OWASP Threat Modeling Cheat Sheet: What are we working on? What can go wrong? What are we going to do about it? Did we do a good enough job? ([Threat Modeling Manifesto](https://threatmodelingmanifesto.org/), [OWASP Threat Modeling Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Threat_Modeling_Cheat_Sheet.html)).
- **STRIDE per trust boundary** (Spoofing, Tampering, Repudiation, Information Disclosure, Denial of Service, Elevation of Privilege). STRIDE is the most widely used categorization and fits boundaries between components well ([OWASP Threat Modeling Project](https://owasp.org/www-project-threat-modeling/), [MDN: Threat modeling frameworks](https://developer.mozilla.org/en-US/docs/Web/Security/Threat_modeling/Frameworks)).
- **LINDDUN** (privacy) only as a checklist for the little personal data there is (§4.8). A full privacy model is not worth it for v1, because Halvo runs locally and sends no data to Halvo itself (ADR-0002).
- **Rating** roughly as **high / medium / low** from impact × likelihood. No CVSS: too precise for a draft without code.
- **Living document:** Every spec names the threat IDs (`T-…`) it touches and the rules (`S-…`) it implements. New features with a new boundary (e.g. Pro module, cloud sync in v2) are added here first.

Why not PASTA, attack trees or Threat Dragon: too much process for a one-person project with agents. Attack trees are only sketched for the three chains in §5.

## 2. What are we working on? (System view with trust boundaries)

```
  Internet
  ─────────────────────────────────────────────────────────────── G1
   Browser (Admin, Owner, Subuser)        Players (game ports)
      │ HTTPS/Cookie         │ WSS/HTTPS + Ed25519-Token       │
      ▼                      ▼                                  ▼
 ┌──────────────┐  G2  ┌─────────────────────────────┐  G3  ┌───────────────┐
 │ Halvo Panel   │◄─────┤ Halvo Daemon (root)          │─────►│ Container     │
 │ + PostgreSQL │ TLS +│  ─ fs sandbox, SFTP :2022   │Docker│ (tenant,      │
 │ + master key │ node │  ─ Docker control           │ API  │  foreign code)│
 └──────┬───────┘ key  └────────┬────────────────────┘      └───────────────┘
        │ G5                     │ G4                         Server files
        ▼                        ▼                            (bind mount, G3)
  Append-only gateway ◄──────── restic
        │
        ▼
  Backup target (local/S3)

  G6: Supply chain  Source code, dependencies, CI, release signing, APT repo
  G7: Installation  curl | bash, setup wizard, node enrollment
```

| Boundary | Between | Who is on the untrusted side? |
|---|---|---|
| **G1** | Internet ↔ panel/daemon endpoints | anyone; logged-in users with very different permissions |
| **G2** | Panel ↔ daemon (control channel, ADR-0019) | the respective other side, if compromised |
| **G3** | Daemon/host ↔ container and server files | tenant with code execution in the container |
| **G4** | Node ↔ backup gateway/target | compromised node |
| **G5** | Panel ↔ backup gateway (deletion, recovery) | compromised panel |
| **G6** | Supply chain ↔ installed systems | dependencies, CI, agent code, release channel |
| **G7** | Installer/setup ↔ fresh host | network, whoever reaches the setup page first |

## 3. What do we protect, and from whom?

### 3.1 Assets

| ID | Asset | Why valuable |
|---|---|---|
| A1 | **Panel signing key** (Ed25519, ADR-0011) | Whoever has it can forge data path tokens for all servers on all nodes |
| A2 | **Master key + database** of the panel | decrypts restic passwords, OAuth, SMTP, webhook secrets, TOTP seeds (06 §2) |
| A3 | Node identity key | Impersonating a node, reporting false states |
| A4 | **Server files** of customers (worlds, configs, plugin data) | Core business of operators |
| A5 | Backups, restic passwords, recovery key (ADR-0022/0023) | last resort after an attack or error |
| A6 | Admin accounts, sessions, API keys | Admin = all nodes, arbitrary images and mounts |
| A7 | **root on the node hosts** | Daemon and Docker run as root (ADR-0008) |
| A8 | Release signing key (held by Jonas, never in CI, ADR-0024) | malicious update to all installations |
| A9 | Availability (servers run, node disk not full) | one tenant must not be able to take down all others |
| A10 | Personal data (email, IP addresses in the activity log) | GDPR obligations of operators |

### 3.2 Attackers

| ID | Attacker | Capabilities | In the model? |
|---|---|---|---|
| K1 | Anonymous attacker on the internet | reaches panel login, daemon HTTPS, SFTP port | yes |
| K2 | **Malicious tenant** (server owner or subuser) | valid account with limited permissions, **arbitrary code in their own container**, their own files incl. symlinks, egg variables | **yes, main attacker** (ADR-0027) |
| K3 | Malicious content | compromised plugin/mod, community egg, crafted image | yes |
| K4 | Compromised node | root on a node host | yes (damage limitation) |
| K5 | Compromised panel | root or DB access on the panel host | yes (damage limitation) |
| K6 | Supply chain | compromised dependency, CI workflow, faulty agent code | yes |
| K7 | Former user | revoked account or permission, sessions still open | yes |
| K8 | Players / botnets on game ports | volumetric DDoS, exploits in the game software | **no** (network/hoster concern, game software is not Halvo's code) |

**Out of scope:** physical access, kernel 0-days (defense in depth only), security of Paper/Velocity themselves, volumetric DDoS, attacks on the admin's computer.

## 4. What can go wrong? (STRIDE per boundary)

Columns: **ID** · **Threat** · **Evidence** (reference project CVE or technique) · **Countermeasure** (reference) · **Residual** (residual risk) · **P** (priority h/m/l).

### 4.1 G1 – Browser/internet ↔ panel

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-B01 | S | Account takeover through password guessing, credential stuffing | general | Argon2id, rate limit per account **and** IP, passkeys, TOTP (01) | Phishing without passkey | h |
| T-B02 | D | Rate limit with a global key locks everyone out | Pterodactyl CVE-2026-61609 | **S-09**: limit key never global; lockouts time-limited | – | m |
| T-B03 | S | TOTP code reused within its validity window | Pterodactyl CVE-2025-69197 | **S-10**: store the last consumed time step per user | – | m |
| T-B04 | E | Permission check only in the frontend, API allows more | Pelican CVE-2026-92762 (startup command changeable, CVSS 8.7) | **S-01**: every field change checked server-side via `authz.Check`; contract tests per permission (01) | – | **h** |
| T-B05 | E | Race during creation bypasses quotas (databases, backups, allocations) | Pterodactyl CVE-2025-69198, CVE-2026-35202 | **S-11**: check limits in the same transaction with a lock or DB constraint | – | m |
| T-B06 | I | Account enumeration via email change, login, password reset | Pterodactyl GHSA-j7f5-gfqm-pcx3 | same response and timing for known/unknown | – | l |
| T-B07 | T/E | XSS in the admin area, CSRF on actions | Pterodactyl CVE-2024-34067, CVE-2021-41273, CVE-2021-41176 | React escapes by default, no `dangerouslySetInnerHTML` without a sanitizer, strict CSP, `http.CrossOriginProtection`, `__Host-` cookies (01, 05) | Bugs in Markdown/egg descriptions | m |
| T-B08 | E | Unauthenticated code execution through a user-controlled path in loading logic | Pterodactyl CVE-2025-49132 (critical) | Go binary without dynamic loading; **S-12**: user values never as path, template or module name | – | m |
| T-B09 | I | Passwords or tokens in the log | Pterodactyl CVE-2024-49762 | **S-13**: slog with redaction types for secrets, do not log request bodies | – | m |
| T-B10 | S | Stolen API key works indefinitely | general | Keys hashed, with scope, expiry and last use visible (01) | – | m |
| T-B11 | R | Admin or tenant denies an action | general | Activity log with actor, IP, API key ID; append-only; admin actions without delete permission (01) | Panel root can tamper | l |
| T-B12 | E | SSRF via webhooks, egg import URL, OAuth discovery, backup S3 endpoint | general, D1 parity list | **one** HTTP client with SSRF protection at the socket level (architecture guiding principle 4) | internal services without auth in the panel network | m |
| T-B13 | D | Large uploads, Slowloris, expensive queries against the panel | general | Body, header, time limits; pagination with an upper bound | – | l |
| T-B14 | E | A subuser grants permissions it does not hold, strips permissions it never had, or edits itself | Pterodactyl filters unknown keys and checks only the final set (`SubuserRequest`) | **S-01**: the actor must hold every added and removed key, unknown keys rejected, no self-edit, one grant model in `authz` (SPEC-0005 D15, D16); matrix and granting tests | – | m |
| T-B15 | I | A server owner probes which emails have accounts through subuser additions | parity P-UI-10 creates accounts for unknown emails | mitigated: opaque membership IDs, identical status, body and 300 ms response floor for existing and created accounts, budgets charged per attempt, passwordless accounts cannot log in (SPEC-0005 D17, D52) | timing leaks above the floor under load; the email's owner may tell; spam accounts up to the budget | l |
| T-S01 | E | A schedule keeps executing actions with the permissions of a user who lost them (removed subuser, reduced rights) | Pelican runs tasks as the system | the authority's permission is re-checked at every step; loss pauses the schedule (SPEC-0007 D9) | actions between the permission change and the next step | m |
| T-S02 | E | SQL injection or privilege escalation on a database host through database names, remote patterns or passwords | general | strict identifier grammar, generated passwords, parameters, grants only on the server's own schema (SPEC-0007 D16, D17) | a compromised DB host admin account | m |
| T-M01 | S | Account takeover through password-reset or setup tokens (guessing, reuse, leaks in logs) | Pterodactyl reset without rate limit | 256-bit tokens, SHA-256 stored, single use, 60 min / 7 days, rate limits per email and IP, constant-time compare (SPEC-0008 D15, D16) | a mailbox compromise | m |
| T-M02 | T | The panel is abused as a spam or phishing relay through notification mails | general | fixed templates, no user value as template, per-recipient and per-actor rate bounds (SPEC-0008 D13, D41) | names chosen by users appear in mails | l |
| T-W01 | I/E | Webhooks reach internal services or leak data to third parties | SSRF class (T-B12) | safehttp, no redirects, server webhooks never private, events limited to what the owner may see, catalog-only payloads, HMAC signature (SPEC-0008 D21–D25) | an admin-configured private endpoint | m |
| T-A01 | S/E | Login CSRF or account takeover through an external identity provider (state reuse, unverified email linking) | OAuth best practice (RFC 9700) | PKCE, state, nonce, 5-min single-use state, issuer+subject binding, per-adapter checks, auto-link only to locally verified, non-privileged accounts, linking in sudo mode (SPEC-0009 D13, D14, D43, D44) | a compromised IdP account of a linked user | m |
| T-A02 | E | A stolen session adds persistent access (API key, SSH key, second factor, identity) | general | sudo mode for every persistence-adding operation (SPEC-0009 D9) | 15-min sudo window after a real re-authentication; Discord, GitHub and Steam cannot force a re-login, so their IdP re-authentication for sudo accepts a fresh callback for the linked subject (SPEC-0009 D64) | m |
| T-A04 | E | An admin with a limited role escalates through the role editor, user editing, an API key or a node-independent resource | Pterodactyl had one admin level | grant rule on roles and assignments, dominance over the target's full grants, root changes only by a human root in sudo, no self-assignment, per-permission node scopes enforced in SQL, node-independent resources only for unrestricted roles, one root guard (SPEC-0010 D4, D5, D8, D25–D27) | a root admin's mistakes | m |
| T-A05 | I | The health endpoint leaks internals or acts as an oracle | general | secret token, 404 without it, only check IDs (SPEC-0010 D11) | token leak exposes only check IDs | l |

**T-B11 and the activity log (SPEC-0008 D8, D46 (1), D55, D62).** "Append-only" means at least 30 days of history: events and their subjects are written in the change's transaction, `UPDATE`, `DELETE` and `TRUNCATE` are refused by triggers, and data leaves only by dropping whole monthly partitions through `activity.drop_partitions_before`, which refuses a cutoff later than now − max(30, `activity.retention_days`) days (the setting itself cannot go below 30). The guarantee holds in the two-login mode of D62: with the owner connection (`database.owner_url` / `HALVO_DATABASE_OWNER_URL`) migrations and role setup run as a separate login, and the runtime login keeps only `INSERT, SELECT` on the activity tables and `SET` on `halvo_maintenance`. A single-login install (no owner connection) still runs, but its runtime login keeps the ADMIN option on `halvo_activity_owner` (CREATEROLE, PostgreSQL 16+), so a compromised panel could rewrite history; the panel logs this residual as a warning at startup and after `halvo migrate` (the `halvo doctor` check of D62 takes it over once that command exists), and the installer (SPEC-0012) creates two logins by default.

**T-A01 and T-A02 evidence (SPEC-0009 AC-16, TASK-0089).** `task e2e:auth` (CI job `e2e-auth`) checks both on the shipped panel. T-A01: an OIDC login against the run's fake provider (TLS from a per-run CA reached only through `allow_private_network` and `ca_pem`, D78; PKCE S256, state and nonce checked by the provider), the identity linked in sudo mode without replacing the session (D63), and a replayed callback that carries its binding cookie, creates no session and never reaches the token endpoint (`test/e2e/specs/auth-oidc.spec.ts`); the per-adapter checks of Discord, GitHub and Steam and the issuer binding are TASK-0083's integration tests. T-A02: every persistence-adding operation the flows use answers `sudo_required` without a fresh sudo ticket — TOTP enrollment, passkey registration, account and application API keys, SSH keys, the email change and the account deletion (`auth-factors`, `auth-account`, `auth-sftp-keys`, `auth-revocation` specs); an account key never reaches account, human-auth or application routes (`api_key_not_allowed`), revoking a session's other sessions or deleting an API key ends the console socket, file download and backup download issued under them within 5 s (D41), and an email change is confirmed only through the link sent to the new address, ends every session and is single use (D46).

**T-A04 and T-A05 evidence (SPEC-0010 AC-07, TASK-0096).** `task e2e:admin` (CI job `e2e-admin`) checks both on the shipped panel. T-A04: the run's root admin creates two node-restricted roles (server keys on the enrolled node A, `admin.nodes.manage` on a second node B); a node-independent key with a node list is refused, and a user without a role key neither reads nor creates roles (D4, D5). With both roles the delegated admin lists exactly node A's servers, changes a node-A server's details and suspension, reads node B but not node A (per-permission node scopes, D27) and reaches no user, role, egg, setting or backup-target route; the SPA shows only the sections those grants allow (D53). Moving the role to node B and removing the roles each end the delegate's session at once (D6, S-03), after which node A's server is 404 like a missing one (D4); revoking a second root admin's flag needs the human root in sudo and ends that session (D25) (`test/e2e/specs/admin-roles.spec.ts`). The grant and dominance matrices, the root guard races and application-key demotion are TASK-0091's, TASK-0155's and TASK-0092's integration tests. T-A05: while no token exists `/health` is 404 for everyone; with the token from `halvo health token rotate` the probe answers exactly the stored report's status and failed check IDs and nothing else, a missing, wrong or one-character-off token is 404 whatever the session, a repeated header 422, and an API rotation (human root in sudo) ends the old token at once; the health tokens and a secret setting value never appear in the panel log files of `HALVO_LOG_DIR`, their download or any artifact (`test/e2e/specs/admin-health-logs.spec.ts`).

### 4.2 G1 – Browser/internet ↔ daemon (data path, SFTP)

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-D01 | E | Token for purpose X (console, download) is used for purpose Y (upload) | Wings CVE-2026-54593 (subuser uploads without `file.create`) | **S-02**: mandatory field `scope` checked per endpoint, one token type per purpose, verification centralized in one package (02 §4); negative tests per endpoint | – | **h** |
| T-D02 | E | Revoked user keeps an open SFTP/WebSocket session | Wings/Panel GHSA-hr7j-63v7-vj7g, CVE-2025-68954 | **S-03**: persistent revocation events terminate running sessions immediately (02 §4) | Seconds until delivery | **h** |
| T-D03 | D | Crafted packet in the SSH handshake takes down SFTP | Wings CVE-2026-52856 | keep `x/crypto/ssh` up to date, handshake timeout, connection limits per IP, fuzzing (03 §5); a panic in Halvo's connection, session, request-server or handler code is recovered and ends only that request (SSH_FX_FAILURE) or that session, logged with a frame-only stack (TASK-0336) | 0-days in x/crypto. A panic on x/crypto's own goroutines (key exchange, transport read loop) or in pkg/sftp's own code on its request workers between Halvo's calls cannot be recovered by Halvo (library limitation) and still ends halvod. Also not wrapped in Halvo (TASK-0336 review): the session timer callbacks (lifetime, idle, lease expiry), the framer's output-stall and packet-timeout timers, the write stream's reorder-window timer, the handshake deadline, and the session's keepalive, authz-lease and connection-wait goroutines; each one only closes a session or a connection. A panic between the non-deferred lock and unlock pairs of `internal/daemon/fs/accounting.go` (`attach`, `detach`, `refresh`, `invalidate`) is recovered but leaves the server's accounting lock held, so later writes to that server deadlock until halvod restarts | m |
| T-D04 | D | Tenant fills the **entire node disk** via SFTP **or from inside the container** (plugin writes directly to the bind mount, bypassing the fs layer) | Wings CVE-2026-61617 (CVSS 7.7, all servers of the node down) | **Kernel project quota** per server directory ([ADR-0034](../decisions/0034-disk-limits-bind-mount-with-project-quotas.md)); **S-06**: quota is also enforced at write time in the fs layer for all daemon paths; reserve for the daemon (03 §4) | Nodes without project quota support (fallback: fs layer plus periodic measurement); races between parallel writers, see S-06 | **h** |
| T-D05 | I/E | Path or symlink escape from the server directory | Wings CVE-2024-27102 (docs/04) | `os.Root` + `openat2`, one operations layer, attack corpus + fuzzing (03 §4) | Kernel bugs | **h** |
| T-D06 | S | Forged token due to weak verification (`alg: none`, wrong `kid`, `aud` of another node) | general JWT bug class | only `EdDSA`, known `kid`, `aud` = own node ID, `exp` ≤ 15 min (02 §4) | – | h |
| T-D07 | D | Too many WebSocket messages or connections | Wings CVE-2025-69199 (docs/04) | Rate limits per token and IP, bounded buffers (03 §6) | – | m |
| T-D08 | D | Without user namespaces a tenant process changes the project ID of files it owns and so moves them out of its kernel quota | kernel rule: project-ID changes are refused only outside the initial user namespace (`fileattr_set_prepare`) | userns-remap on fresh nodes (ADR-0028) makes the change fail; otherwise the node runs in mode `project_quota_without_userns` with periodic measurement and stop (SPEC-0004 D3, D5); the panel shows the mode | until the next measurement or start on nodes without userns-remap; the moved files can fill the whole data filesystem in that window (D77) | m |
| T-D09 | D | On a node in `measured` mode (no kernel project quota) a tenant process writes directly into its data directory until the whole data filesystem is full, before the next measurement stops it | ADR-0034 fallback | periodic measurement with stop (SPEC-0004 D5), daemon writes keep the host reserve (D64), `halvod doctor` shows the mode with the fix (a project-quota data volume), and the panel warns on the node page and the node's card (TASK-0330) | full filesystem exhaustion by direct container writes within one measurement interval (≤ 60 s + scan + stop timeout); accepted for fallback nodes. A node with project quotas also lands here when a probe write exceeds its 30 s bound on a slow or busy disk at start (TASK-0330, S-16 6.15: the bound was 2 min in TASK-0274); the daemon logs the cause once, the panel shows the soft mode, and a restart on an idle disk restores enforcement. The bound kills the writer with SIGKILL, so a writer stuck in uninterruptible I/O (D state, e.g. a hung data device) is not bounded: the start then waits until that I/O returns | m |
| T-E01 | T/E | Console output crafted by a tenant or a mod triggers an action for a user with more rights (e.g. an admin viewing the console accepts a dialog) | Pelican console features | event only; every action is an ordinary API call with the viewer's permissions and an explicit click (SPEC-0013 D11, D12) | a user who accepts a dialog they did not read | l |
| T-R02 | I/T | A subuser reads or changes a denied file through a path the denylist does not see (symlink, rename, archive, SFTP) | Wings denylist bypasses | single enforcement in `fs` on the no-follow path for every operation, bypass only by the signed `dlb` claim (SPEC-0014 D15, D36, D45) | admins' File API bypass | m |
| T-R03 | S/I | A download token from browser history or a log is replayed, or a Range request reaches another file | SPEC-0003 D49 | single-use tokens, download sessions bound to user, server, path, file identity and `jti`, ≤ 10 min, revocable (SPEC-0014 D34) | a session cookie stolen within its 10 min | m |
| T-D10 | I/S | Panel and node share a host name (default single-server install `node.sh --local`, every IP-only install, NAT that forwards one address's ports to different machines): browsers scope cookies by host, not port, so the console WebSocket upgrade, the download form POST and the trust probe to `https://<host>:8443` carry every panel cookie, `__Host-halvo_session` included; a node on that host can also set (toss) a `__Host-` cookie for the panel | TASK-0255 observation; RFC 6265 §8.5 (cookies do not provide isolation by port) | halvod drops every cookie except its own `__Secure-halvo_dl` at the HTTP edge, before any route or middleware, and never logs request headers (TASK-0258, `StripForeignCookies`); the SPA's node fetches use `credentials: "omit"`/`withCredentials = false`; panel cookies are `__Host-` (host-only, no sibling-subdomain node can read or set them), `HttpOnly`, `Secure`; writes need `http.CrossOriginProtection` (a node origin is cross-origin); sudo mode for persistence (T-A02); operator guide: give panel and nodes different host names ([TLS and domains](../operator/tls-and-domains.md#panel-and-nodes-on-different-host-names)); the node page, the add-node dialog and the setup wizard's node step show a non-blocking warning when a node URL's host equals the panel host, ports ignored (TASK-0328, `web/app/src/lib/same-host.ts`; follow-up done) | a malicious or compromised halvod on the panel's host name still receives the cookies and can replay a session from a non-browser client (reads and writes until idle expiry or logout; sudo-gated operations excepted) or toss a session cookie (login CSRF); with `--local` the node shares the panel host and operator, so K4 there already equals K5. Accepted for v1 by ADR-0045 (no browser mechanism isolates cookies by port, RFC 6265bis §8.5). | m |

**T-E01 evidence (SPEC-0013 AC-03, AC-06, AC-07, TASK-0122, TASK-0125, TASK-0126).** Console → browser: the daemon matches only the fixed patterns of `contracts/egg/features.yaml` for the ids the egg enables and sends `feature_detected {feature}`, never the line (TASK-0122's tests); the SPA shows a notice whose dialog acts only on an explicit click, through the File and startup APIs with the viewer's own permissions (TASK-0125's tests). `task e2e` runs both flows on the shipped panel and daemon with `halvo/test-server:m1` printing the pattern lines: the EULA notice appears, nothing changes until the owner accepts, then `eula.txt` holds `eula=true` and the server runs again without the notice; the Java-version notice switches the image label through `PATCH …/startup` and restarts (`test/e2e/specs/features-flow.spec.ts`). `task e2e:eggs` runs the same flows on the community Paper egg (`test/e2e/specs/features-online.spec.ts`).

**T-D10 analysis (TASK-0258).** Panel cookies, all `Secure`, `HttpOnly`, `Path=/`, no `Domain`, `__Host-` prefix: `__Host-halvo_session` (`SameSite=Lax`; browser-session cookie, or `Max-Age` = the remaining server lifetime for remember-me), `__Host-halvo_setup` (`Strict`, expires with the 2-h setup session), `__Host-halvo_wa` (`Strict`, session cookie, passkey ceremonies), `__Host-halvo_oauth` (`Lax`, session cookie, OAuth flows), `__Host-halvo_captcha` (`Strict`, `Max-Age` 24 h). The SPA sets no cookie in script. A node URL on another host name receives none of them. On the same host name, `SameSite` does not help (panel and node are same-site; for an IP the site is the IP): the console and install-stream WebSocket upgrades, the File API download form POST and its 303 follow-up GET, and the one-time trust tab carry all of them; the SPA's node fetches (`credentials: "omit"`) and the File API XHR uploads (`withCredentials = false`) carry none. halvod authenticates the browser only by the data-path token and `__Secure-halvo_dl`, so it never needs a panel cookie. Before TASK-0258 it neither logged nor stored nor forwarded request headers: `net/http`'s error log prints the peer address and the panic value with a stack, the TLS handshake log the peer and the error, the WebSocket library logs nothing, activity events carry the client IP, and outbound calls (panel link, safehttp, transfers) never copy browser headers. TASK-0258 adds the edge filter so that stays true for future code: `TestStripForeignCookies`, `TestHandlerStripsPanelCookies` and `TestDownloadSessionWithPanelCookiesOnSameHost` in `internal/daemon/api`. Binding the panel session further (option b) was reviewed and not adopted: mutations already need `http.CrossOriginProtection`, which a non-browser replay with a stolen cookie passes anyway, so a header requirement adds nothing; the panel has no WebSocket of its own; binding to the client IP breaks mobile and dual-stack users and would change SPEC-0009's session model. The remaining exposure is the malicious halvod on the panel's host name, so the operator guide recommends separate host names and a node-page warning is a follow-up.

**T-R02 and T-R03 evidence (SPEC-0014 AC-11, TASK-0138).** `task e2e:parity` (CI job `e2e-parity`) checks both on the shipped panel and daemon (`test/e2e/specs/parity-flow.spec.ts`). T-R02: an egg with a `file_denylist` (a file pattern, an anchored directory pattern, a glob and a negation) is imported; for its owner every denied path is refused with `file_denied` through the File API (read, replace, create, the download-session exchange, rename onto or from a denied name, copy, delete and a denied search root), search results leave denied paths out, and an allowed sibling and the negated path stay readable; over SFTP the owner can neither read, write nor rename denied paths; the root admin's File API token with the `dlb` claim reads a denied file while SFTP stays refused for the same admin (D15, D36, D45). T-R03: with the panel on `localhost` and the node's data path on `127.0.0.1` (two sites, D61), the file manager's top-level form POST (`Origin: null` under the panel's `Referrer-Policy: same-origin`) carries a fresh `files.read` token in its body and the 303 sets the host-only `__Secure-halvo_dl` cookie (Secure, HttpOnly, `SameSite=Lax`, `Path` = the session); through the same browser context's cookie jar the download resumes with a `bytes=` range, `HEAD` and `If-Range` (several ranges answer the full body, and the cookie stays off another session URL); replaying the form from history is 401 `token_invalid`, and the session URL without its cookie, with another user's cookie, another session ID or after the file changed answers the same 404 `download_session_invalid` (D34, D61). The matcher vectors, every `fs` operation, the archive and extract members, live swap and the SFTP refusals are TASK-0130's root tests (`TestAttackDenylist*` in `internal/daemon/fs`, `FuzzDenylist`); the token claim is TASK-0129's (`FuzzVerifyDataPathBypass`); the session bindings, expiry, revocation and bounds are TASK-0133's tests (`files_spec0014_test.go`, `files_sessions_bounds_test.go`).

### 4.3 G2 – Panel ↔ daemon

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-P01 | I/E | Node A queries data about servers on node B | Pterodactyl CVE-2026-26016 (critical), Pelican GHSA-v97c-v3vw-p5ff | **S-04**: Every daemon RPC in the panel is bound to the node identity; the panel only returns servers whose `node_id` matches; negative test per RPC | – | **h** |
| T-P02 | I | Node secret is also the signing key; leak = all tokens forgeable | Wings: node token is API bearer **and** HMAC key (CVE-2026-52855) | fixed: panel signs, daemon only verifies (ADR-0011); node has no signing key for browser tokens | – | h |
| T-P03 | S | Stranger enrolls as a node | general, auto-deploy key in Pterodactyl (CVE-2021-41273) | One-time token 1 h, hashed, single-use; no permanent deploy key (02 §3) | Token in shell history until used | m |
| T-P04 | T/E | **Compromised panel** makes nodes mount arbitrary host paths or start `--privileged` | Architecture assumption K5 | Daemon checks mounts, images, capabilities against a **local** policy in `/etc/halvo/daemon.toml` (02 §6); `privileged` does not exist in the contract at all | Panel can read/delete server files of all nodes (intended: panel is the source of truth) | m |
| T-P05 | T | Compromised node reports false states or activity of other servers | K4 | Panel accepts reports only for servers of this node (S-04); the node's activity is marked as "reported by node" | Lies about its own servers | l |
| T-P06 | D | A node floods the panel with events | general | Sequence numbers, rate limit per node, batched pushes (02 §5) | – | l |
| T-P07 | R | Unclear which command triggered what | general | Command IDs link panel activity (with actor) to the daemon log (`command_id`, action, server); the actor is resolved through the panel activity log. Narrowed by ADR-0045: nodes are less trusted than the panel (K4) and receive no user identities; this supersedes "command IDs with actor on both sides" (02 §5, SPEC-0001 G2 row) | – | l |
| T-A03 | S | SFTP login with a key the user does not own or for a server of another node | Wings auth via panel | daemon verifies the signature before asking the panel, panel matches the fingerprint in the user's keys, node binding, shared lockout, key removal revokes live sessions (SPEC-0009 D22, D42) | a stolen private key | m |
| T-X01 | T/E | A compromised source node sends a crafted transfer stream to overwrite data or servers on the target | Wings incoming transfers | claim per transfer ID, existing servers never touched, extraction only into a staging tree through the restore-staging API, size bound and SHA-256 trailer, only the target reports success (SPEC-0011 D3–D6) | the transferred server's own data can be manipulated by its source | m |

**T-A03 evidence (SPEC-0009 AC-16, TASK-0089).** `task e2e:auth` (CI job `e2e-auth`) checks it on the shipped panel and daemon (`test/e2e/specs/auth-sftp-keys.spec.ts`): SSH keys are added only in sudo mode, a fingerprint once per account, a malformed key is refused; an Ed25519 key logs in to SFTP (TASK-0086 `AuthenticateSftpKey`, TASK-0087 public-key authentication in the daemon), a key registered to another account fails on this account's server like a wrong password, key-only mode refuses the password and keeps the key working, and removing the key ends a held key session within 5 s through RevokeUser and refuses the next login (D22, D23, D42). The node binding (S-04) and the lockout shared by key and password failures (S-09) are TASK-0086's tests (`TestAuthenticateSftpKey`, `TestAuthenticateSftpKeySharedLockout`); the signature check before any panel call is TASK-0087's (`TestVerifiedKeyChecksSignatureAlgorithm`, D67).

**T-X01 evidence (SPEC-0011 AC-08, TASK-0110).** Node ↔ node: the transfer data path runs from the source daemon to the target daemon, orchestrated over G2, so the row sits with the panel ↔ daemon threats. `task e2e:transfers` (CI job `e2e-transfers`, a second node in a privileged `docker:dind` container with its own dockerd, `inet halvo` table and `halvo` network) checks it on the shipped daemons (`test/e2e/specs/transfers-flow.spec.ts`): a malicious source (`test/e2e/tools/transferprobe`, holding the attempt's real `transfer` token) sends one crafted stream per attempt — an entry escaping one level (`../`), absolutely (`/tmp/…`), through `a/../../` and eight levels up (above the node's root), a hard link to `/etc/passwd`, more bytes than its section declares, a wrong trailer and a stream cut before its trailer — and replays an older attempt's token (401 `token_invalid`, the claim survives); each attempt is refused with its exact code, no escaped name exists anywhere on the target right after each answer, the claimed data directory stays empty, and nothing outside the claimed staging trees changes; a target serving another certificate gets no request (D28); a running server with files and a node-local backup moves with equal data, moved allocations and restorable gateway backups, only after the target reported `verified` and committed (D3–D6). The claim refusals, the restore-staging API and the per-section bounds are TASK-0107's tests (`TestTransferClaimRefusals`, `TestStreamTransferBinding`, `TestS02NegativeTableStreamTransfer`, `TestParseSection`). Residual beyond the row (TASK-0107 review N5): the source streams whatever node-local repository the panel names, because the daemon keeps no repository-to-server binding (SPEC-0006 trust model); a compromised panel can therefore move another server's repository of the same source node, which is within T-P04's accepted panel trust.

### 4.4 G3 – Daemon/host ↔ container (tenant isolation)

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-C01 | E | **Container escape via runc** | runc CVE-2025-31133, CVE-2025-52565, CVE-2025-52881 (Nov. 2025, full escape; CNCF recommends user namespaces and non-root users) | Warning for Docker/runc with a known vulnerability (**S-14**, ADR-0030); servers run as a non-root UID; tenant chooses images only from the egg list, mounts never free (03 §3); user namespaces default on new nodes (ADR-0028) | new runc vulnerabilities | **h** |
| T-C02 | E | **Kernel vulnerability from the container** | CVE-2026-31431 "Copy Fail" (AF_ALG, privilege escalation and effect on other containers); Docker ≥ 29.4.3 blocks via seccomp/AppArmor/SELinux | Never disable default seccomp, AppArmor `docker-default`, cap-drop ALL, no-new-privileges (03 §3); `halvo doctor` reports kernel/Docker notices | uncovered syscalls | **h** |
| T-C03 | I/E | Placeholders in egg variables read daemon configuration (tokens, registry passwords) out into server files; in egg shell mode, the image's shell could evaluate a variable value again | Wings CVE-2026-52855 (from subuser to takeover of the entire node) | **S-05**: template context contains only approved server values, never daemon config; placeholders **once**, not recursive; user values are not evaluated again. **S-12**: the daemon runs no shell. Shell mode (opt-in per egg by an admin, SPEC-0002 D63–D66, ADR-0046): the daemon renders the startup line without any variable value, so values reach the container only as environment variables, which the image's shell expands without parsing them again; shell-sensitive variable names are refused; the container hardening is unchanged. Tests: SPEC-0002 AC-22, AC-55, AC-57, AC-58 | Shell mode only: an egg line or image entrypoint that evaluates a value itself (`eval`, `sh -c "$X"`, word splitting into options) lets a user who may edit that variable run code in their own server container, bounded by the container hardening; hidden values that an image entrypoint prints reach the console (accepted residual, Jonas 2026-12-16, SPEC-0002 Q13) | **h** |
| T-C04 | D | Huge or nested config file of the server drives the daemon to OOM | Wings CVE-2026-52857 | **S-07**: hard size and depth limits for all parsers (JSON, YAML, XML, INI, properties) | – | m |
| T-C05 | D | Tenant consumes CPU, RAM, PIDs, IO, network of others | general, OWASP Docker Rule #7 | Limits per container (03 §3), cgroup v2 (ADR-0025); the cgroup of a container belongs to root and is read-only in the container, and `halvod doctor` checks the running ones | shared network bandwidth; writable mounts are outside the server's disk quota, the node page only warns when a writable mount root is on the filesystem of `--servers-dir` (S-06 residual, SPEC-0011 D18) | m |
| T-C06 | E/D | Installer container with root privileges and writable rootfs is abused; in package mode its writable layer outlives the install or fills Docker's data-root | Egg install scripts are foreign code (K3) | Installer: short-lived, only required capabilities, same seccomp rules, no network access to panel/daemon ports, own limits (03 §3). Read-only rootfs by default; package mode (opt-in per egg, SPEC-0002 D68–D70) adds only a writable container layer and `SETUID`/`SETGID`, bounded by a scratch budget reserved at admission (D69); the layer is removed and never committed, the runtime starts from its own image, the fixup clears set-ID bits and the volume stays `nosuid,nodev`. Tests: SPEC-0002 AC-28, AC-60, AC-61 | Code in the install script itself; with user-writable variables (SPEC-0005 D27) a tenant can influence the script's environment and run it again by reinstalling; bounded by the installer hardening and userns-remap (ADR-0028). Package mode: an installer can take all free space of Docker's storage at once. The disk then stays full until halvod notices it (free space and inodes every 250 ms, what the installer wrote every 5 s) and Docker has removed the installer; the host reserve does not absorb this. Nobody watches an installer while halvod is stopped. Without a kernel quota and userns-remap, an installer can also exceed its budget by one interval's writes. Without a kernel quota, what an installer writes to a deleted file that it keeps open is not measured; only the reserve of free space ends that, and it stops every package-mode installer of the node (SPEC-0002 D69, Q12) | m |
| T-C07 | I | Container reaches daemon API, Docker socket, panel DB or provider services (cloud metadata, Azure WireServer or node-local resolvers) | OWASP Docker Rule #2, #6 | no Docker socket in the container; bridge forward and macvlan parent/netns filters consume the immutable `internal/shared/servicedestinations` catalogue shared with safehttp (SPEC-0002 D60, TASK-0190), blocking tenant traffic to listed services except D61’s exact resolver addresses on TCP/UDP port 53; other link-local and host-port drops remain (**S-15**). macvlan is IPv4-only: the parent filters catalogue IPv4 addresses and the netns guard drops all IPv6 (SPEC-0013 D32(2)) | Services of other tenants on the same node (intended for Velocity networks) | m |
| T-C08 | E | setuid bit or device file in server files leads to privileges on the host | Parity list D1 (Wings allows setuid via chmod) | chmod filters setuid/setgid/sticky; only open regular files; bind mount with `nosuid,nodev` (03 §4) | – | m |
| T-C09 | T | Tenant manipulates their own files so that backup/restore or archiving touches other paths | Zip slip, symlink races | Archive input and output only via the fs layer, limits against zip bombs (03 §4) | – | h |
| T-C10 | E/I | A published allocation exposes a host service (daemon API, SFTP) or an IPv6 loopback service, or collides with another server's ports | general; Wings host-network loopback redirect | allocations never on the daemon's ports, `::1` refused, wildcard exclusivity, the daemon re-validates bindings and publishes only through Docker (SPEC-0005 D2–D4, D12) | host services on other ports are the operator's firewall concern | m |
| T-C11 | I | A tenant swaps a directory inside its data directory for a symlink while restic reads it, so host files end up in its backup | symlink-race class (T-C09) | restic runs in a private mount namespace on a private tmpfs root: the data directory is a read-only, `nosuid,nodev,noexec` bind mount of the pinned descriptor (SPEC-0006 D20); besides it the root holds only what the operation needs, such as the metadata directory, the `node_local` repository directory, the verified restic binary (read-only), `etc/resolv.conf` and a private read-only procfs (`subset=pid`, `hidepid` where supported). The child runs as the server's host-mapped container UID/GID (never 0) with supplementary groups and every capability dropped, `no_new_privs`, and a seccomp filter denying `open_by_handle_at`, `name_to_handle_at`, mount-family, namespace-entry, ptrace/process-memory, BPF and keyring syscalls; files that identity cannot read stay unreadable (`unreadable_files`, SPEC-0006 D109) | – | h |
| T-X02 | E | A mount exposes host files or a writable path the container can use to escape | Wings custom mounts | daemon-side mount roots, no symlinks, non-writable parents, target rules, `nosuid,nodev` (SPEC-0011 D16–D18) | content the operator puts under a mount root | m |
| T-N01 | E/I | A macvlan container reaches the daemon or panel ports or metadata through the LAN gateway, outside the `inet halvo` table | Wings macvlan mode | parent-device egress filter plus per-server guard table in a sandbox netns, inode-checked start order, verified every 10 s, quarantine (SPEC-0013 D4–D8, D22–D24) | a kernel netfilter bug | m |
| T-N02 | S/T | A macvlan container spoofs addresses or attacks other LAN hosts or servers at L2 | general | `macvlan_mode=private`, parent filter and guard drop pool-to-pool destinations, no `NET_ADMIN`/`NET_RAW`, operator opt-in (SPEC-0013 D1, D2, D6, D29) | ordinary traffic to other LAN hosts the operator exposes | m |
| T-R01 | I/D | Pull from URL used for SSRF into the node's network or metadata service, or to fill the disk | Wings remote downloads | safehttp dial policy, redirects re-checked, disk reservation, 3 per server, can be disabled (SPEC-0014 D13) | public hosts the operator does not want reached | m |

**T-X02 evidence (SPEC-0011 AC-08, TASK-0110).** `task e2e:transfers` enables a read-only admin mount below the second node's `--mount-root` on a server and checks from the node, through the container process's `/proc/<pid>/root` and `/proc/<pid>/mountinfo`, that the file is visible below `/mnt/`, mounted `ro,nosuid,nodev`, and that a write fails with `EROFS` (D31, D32). The root, symlink, parent-permission, ACL, shared-filesystem and target rules are TASK-0108's root tests (SPEC-0011 AC-06).

**T-N01 and T-N02 evidence (SPEC-0013 AC-02, AC-07, TASK-0121, TASK-0126).** The layer-by-layer proof is TASK-0121's root suite (`TestRootMacvlanGuard`, `TestRootMacvlanActor` in `task test:daemon-root`): each layer alone blocks the host, panel, link-local and metadata targets and the routed pool-to-pool path, the start order, tampering, sandbox loss, host address changes and daemon restarts quarantine, and `nft flush`, `ip addr add` and a raw socket fail with EPERM in the server. `task e2e:network` (CI job `e2e-network`, sudo node mode; on the maintainers' Linux test VM under its lock) checks the shipped panel and daemon end to end on the D29 topology (a veth pair, `halvo-mvp0` as `--macvlan-parent`, its peer in netns `halvo-lan` with the routing gateway, an internet-like and the metadata address): the admin sets the node's pool and switches two servers to macvlan, each gets one pool address and no published port; from server A the daemon, SFTP and panel ports on every host address through the gateway, the metadata address, server B directly at L2 and server B routed through the gateway (both servers route each other through it) are unreachable, while an internet-like address behind the gateway answers server A; a counter table in the gateway netns shows that none of A's frames towards the host, the metadata address or B reached the LAN, the host targets answer a pool-range source of the gateway netns and B answers the gateway, and a manual negative control without the parent filter and the guards makes the same counters count and quarantines both servers (`test/e2e/specs/network-macvlan.spec.ts`).

**T-R01 evidence (SPEC-0014 AC-11, TASK-0138).** The pull runs from the daemon to a host the user names, so the row sits with the node's own boundary (§ Trust boundaries of SPEC-0014: G3, daemon → internet). `task e2e:parity` runs a `halvo_e2e` build of `halvod` whose pulls reach only the run's test origin (`HALVO_PULL_TEST_ORIGINS`, `safehttp.NewTestOriginClient`, D39, D76) and checks (`test/e2e/specs/parity-flow.spec.ts`): a pull from the test origin lands as one complete file, named by the URL path or by `Content-Disposition` reduced to its base name (`../../escape/…` creates no directory); a plain-http redirect is refused even within the origin (redirects stay https-only), and so are redirects to `https://10.255.255.1` and to the metadata address `https://169.254.169.254` (`pull_target_forbidden`; in the `halvo_e2e` build these two are refused by the test client's origin allowlist, before any dial); the daemon's own port (an unlisted origin) is `pull_target_forbidden`, an `ftp:` URL `validation_failed`, a denied directory or name `file_denied`; no refused pull leaves a file; with `files.pull_enabled` off the node refuses pulls with `pull_disabled` (D67); `server:file.pull` records host and path. The production client (public-unicast guard and deny tuples at dial time, e.g. `TestPullRedirectToPrivateRefusedAtDial`; TLS verification; followed https redirects; plain `http://` URLs refused), the timeouts, the size bound, the windowed S-06 reservation, the 3-per-server race and the cleanup on cancel are TASK-0133's tests (`files_pull_test.go`, `internal/daemon/fileops`).

### 4.5 G4/G5 – Backups

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-K01 | T/D | Compromised node deletes or encrypts all backups (ransomware) | Architecture assumption K4 | Append-only gateway, deletion only by the panel via a known snapshot ID (ADR-0022); both gateways store a `data`, `index`, `snapshots`, `keys` or `locks` object only if the SHA-256 of its body equals its ID: the gateway proxy withholds the last bytes of any other body, so rest-server (which also checks) and rclone (which does not) never receive it complete (TASK-0472) | **local node backups are not deletion-protected** (known) | h |
| T-K02 | T | Backdated snapshots displace real snapshots during `forget` | restic append-only gap (04 §3) | Panel only deletes known IDs, unknown snapshots are flagged as suspicious (ADR-0022) | – | m |
| T-K03 | I | Node reads backups of other servers | general | one repository per server, own password per repo (ADR-0023) | Node sees all backups of the servers it currently hosts (unavoidable) | m |
| T-K04 | I | Loss of the master key or the DB = backups unreadable | ADR-0014 | Recovery key (24 words, X25519/HPKE), password also stored encrypted next to the repo (ADR-0023) | Recovery key and master key both lost | m |
| T-K05 | E | Restore writes outside the server directory | Archive bug class | Unpack `restic dump --archive` via the fs layer, never `restic restore --target` onto a host path (04) | – | h |
| T-K06 | D | A tenant fills the shared backup storage with incompressible data and many backups | general | repository size bound `(backup_limit + 1) × disk limit` admitted per upload by the gateway proxy, target `max_bytes`/`min_free_bytes`, gateway `--max-size`, throttle (SPEC-0006 D19, D40, D87); the proxy authenticates (401/403) before reading a body or reserving budget, caps one upload at 256 MiB, requires at least 64 KiB/s and ends every upload after at most 6 h (SPEC-0006 D108); restore indexes have a 256-MiB retained-memory budget and fail with a typed limit error before purge (SPEC-0006 D111) | storage up to the bound per server; in `measured` quota mode a `node_local` repository can overshoot its bound by up to one 60 s monitor interval of writes (accepted by ADR-0045; project quotas give a hard limit); two overlapping uploads of the same object both count against the gateway's `--max-size` until the backend restarts, at most 256 MiB per overlap (ADR-0045 §8) | m |
| T-K07 | I/T | Compromise of the panel host exposes or deletes every repository | ADR-0022 consequence | master key outside the DB, recovery words never stored, gateway credential files 0600, recovery file next to each repository (SPEC-0006 D3, D9–D13) | full loss possible on panel-host compromise (accepted) | m |

### 4.6 G6 – Supply chain and releases

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-L01 | T | Malicious self-update | Parity list D1 (reference projects only check checksums from the same source) | minisign manifest with a key that CI never holds + Sigstore (ADR-0024) | Jonas' computer during signing (`v1.0.0-beta.1`: his everyday macOS user, ADR-0024 amendment) | h |
| T-L02 | T | Compromised Go or npm dependency | general | `go.sum`, lockfile, govulncheck, Renovate with a waiting period, minimal dependencies, SBOM (06 §6) | targeted attacks on popular packages | m |
| T-L03 | T | Agent produces insecure code in security-critical paths | Project assumption (implementation by AI agents) | `CODEOWNERS` on all S-16 paths (`internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`); CI checks S-16 ownership and runs the attack corpus; tasks declare `allowed_paths` and `forbidden_paths`, which `tools/repocheck scope` checks with the internal notes (07). Solo-mode branch protection requires a pull request and the core CI checks. | Agents push and merge with the maintainer's GitHub account. GitHub cannot enforce a second review when the maintainer is also the author. CODEOWNERS documents ownership. The remaining review controls are CI's scope and S-16 checks, cross-agent review and the S-16 review as a process rule, which Jonas may delegate to the coordinating agent (no independent human review is guaranteed). Jonas signs the D28 waiver in the release checklist (ADR-0045 §6). | **h** |
| T-L04 | T | Crafted community egg (install script, startup command, images) | K3 | Egg import only by admins; import shows images, script and variables before saving; images from a registry allowlist optional | Admin trusts a malicious egg | m |
| T-L05 | T | Malicious or outdated container image | OWASP Docker Rule #9, #13 | Images only from the trusted image set, digests pinnable, every pull by the checked digest (SPEC-0002 D15, D33, D46); no mandatory scans in v1 | no notice about outdated images in v1; a tag already present on a node is not re-pulled (accepted for v1 by ADR-0045; digest-drift notice is a post-v1 follow-up) | l |
| T-L06 | D | An image in the trusted set extracts to far more than its declared compressed size and fills the filesystem of Docker's data-root | SPEC-0002 B2(b), ADR-0040 item 3 | pulls only from the trusted image set, manifest size and layer checks, 3 × reservation, one pull per node, pull by checked digest (SPEC-0002 D33); a separate data-root filesystem is recommended by the node installer, `halvod doctor` and the node page (SPEC-0004 § 13, § 14) | without a separate data-root the extraction is not bounded by the kernel; accepted residual (ADR-0040) | m |
| T-U01 | T/E | A compromised download host or MITM serves a malicious update | Pelican/Wings checksum from the same source | minisign verification with built-in keys, key never in CI, verifier as S-16 path (SPEC-0012 D1–D4, D30) | compromise of one of Jonas's release keys (one key can rotate both slots, D38(9)) | h |
| T-U02 | E | The panel service user (after an RCE) abuses the update helper to run code as root | general | only a version crosses the boundary; root-only working directory, verified own copy, re-verified cache (SPEC-0012 D29) | a validly signed but buggy release | m |
| T-U03 | T | Freeze or rollback attack: an attacker keeps clients on an old vulnerable version | TUF threat classes | signed index with expiry, monotonic `issued_at`, downgrade refusal (SPEC-0012 D2) | up to 30 days of staleness before the warning | m |
| T-U04 | T | A compromised CI workflow publishes a malicious release | ADR-0024 | no signing secret in CI, local reproducible rebuild and key-ID check before manual signing outside CI, protected publish (SPEC-0012 D6, D32) | Jonas signs a malicious build he does not notice | m |
| T-L07 | T/E | After the public split, or through a job of this repository: scope and `security_critical` checks no longer run in the public CI, and a job on a long-lived self-hosted runner alters the installed start hook (the fork barrier, T-L03) | SPEC-0015 D33 (S-16 group D review, TASK-0335); TASK-0339 AC-03 | `tools/repocheck scope`/`tasks` and `releasecheck` fail without the task files unless the tree carries the public-export marker `.halvo-public`, which only `scripts/split/export.sh` writes and which the private repo and any PR refuse; the weekly runner update re-installs `job-hook.sh`, `cleanup.sh`, `verify.sh` and the hook config from the reviewed Mac copy and compares SHA-256 before `verify.sh` (a mismatch is logged and keeps that runner stopped); a hook re-install script run before going public; CODEOWNERS review of `/.github/`; the start hook sends SIGKILL to its verified Runner.Worker ancestor on refusal, preserving a shared listener group, or stops the runner unit and kills its remaining cgroup if identity is ambiguous (TASK-0339) | in the public CI, scope and `security_critical` rest on the maintainers running `task scope` with the internal notes before pushing plus the CODEOWNERS review (`docs/release/branch-protection.md`); the fork barrier relies on the hook killing the worker, not just exiting nonzero, and on GitHub's "Require approval for all external contributors"; the runner user has password-less sudo, so an in-repo job can disable the barrier until the VM is re-imaged; the weekly hook hashes are computed on the VM itself and do not cover the unit drop-in, runner binaries, sudoers or persistent Go caches (`/var/lib/halvo-ci/cache/go-build` and `/var/lib/halvo-ci/cache/root-go-build`); full/evidence testselect runs use `-count=1` to avoid cached test results, but the job-writable build cache and VM tools remain trusted; ephemeral runners are the full fix, after v1 | m |

**T-U01 to T-U04 evidence (SPEC-0012 AC-09, TASK-0119):** the verifier's attack corpus and fuzz targets (`TestAttack*`, `FuzzMinisignSignature`, `FuzzReleaseManifest`, `FuzzChannelIndex`, `FuzzVerifySigned` in `task attack`), the helper's symlink and request tests (`halvo_systemd`), the release workflow checks (`tools/release check`), and `test/install/fresh-vm.sh` end to end: a tampered package, an expired index and a downgrade are refused, panel and daemon updates and their rollbacks run on a fresh Ubuntu 24.04 VM (CI job `fresh-vm`).

### 4.7 G7 – Installation and setup

| ID | STRIDE | Threat | Evidence | Countermeasure | Residual | P |
|---|---|---|---|---|---|---|
| T-I01 | S/E | A stranger reaches the fresh setup page first and takes over the instance | general | one-time setup code only in the console, valid for 24 h (09) | – | h |
| T-I02 | T | Interrupted or tampered download of `curl \| bash` | general | HTTPS, call the function only at the end, only signed packages, signature verification for the cautious (09) | Compromised installation domain | m |
| T-I03 | I | Master key or recovery key end up in plain text in logs or shell history | general | Output only in the wizard, download as a file, not in the journal (09, S-13) | – | m |
| T-I04 | T | Self-signed certificate without a domain opens the door to MITM on first login | 09 | clear warning; node enrollment pins the panel certificate (02 §3) | User clicks the warning away, on the panel and on each node's self-signed data-path certificate (accepted for v1 by ADR-0045; Let's Encrypt IP address certificates for publicly reachable IP-only installs are a post-v1 follow-up) | l |

### 4.8 Privacy (LINDDUN checklist, short)

- **Personal data:** email, name, IP addresses and user agent in the activity log, OAuth IDs (Discord, Steam …). No data leaves the installation (ADR-0002).
- **Recommendation:** Configurable retention period for the activity log and IP addresses (default 90 days, partitions per month allow easy deletion, 01); export and deletion of an account by an admin; no telemetry in v1.

## 5. The three most dangerous chains

| Chain | Steps | Layers of protection (all must fall) |
|---|---|---|
| **K2 → root on the node** | Code in the container → kernel or runc vulnerability → host | (1) Warning for unpatched Docker/runc (S-14, ADR-0030; not enforced), (2) seccomp/AppArmor/cap-drop/no-new-privileges, (3) non-root in the container, (4) user namespaces (ADR-0028), (5) daemon minimum version for kernel notices |
| **K2 → secret → all servers** | Egg variable or file → read daemon config, token or key | (1) Template context without daemon values, and no variable value in a line that a shell evaluates (S-05, S-12; egg shell mode, SPEC-0002 D65), (2) node has no signing key (ADR-0011), (3) token with `aud` = node and short `exp`, (4) secrets via systemd credential, not readable in the server directory |
| **K1 → panel admin → all nodes** | Phishing/guessing → admin session → egg with a malicious install script or mount | (1) Passkey/2FA for admins configurable, not mandatory (ADR-0029); notice to admins without a second factor, (2) daemon policy limits mounts and images locally (T-P04), (3) admin actions in the activity log, (4) show and terminate sessions |

## 6. What are we going to do about it? (binding security rules)

**Recommendation.** These rules go into `AGENTS.md` (section "Security") and are referenced in every spec. Every rule has an automated test or a CI check.

| Rule | Content | Lesson from |
|---|---|---|
| **S-01** | Every writing API checks **every changed field** server-side via `authz.Check`. The frontend only hides. Permission matrix tests generated from `contracts/permissions.yaml`. | Pelican CVE-2026-92762 |
| **S-02** | Data path tokens have a mandatory field `scope`; every daemon endpoint requires exactly its scope. One generated negative test per endpoint and scope. | Wings CVE-2026-54593 |
| **S-03** | Permission change, subuser removal, password change, account deletion, suspension and server deletion create a revocation event; the daemon terminates running sessions (SFTP, WebSocket, running downloads). E2E test. | GHSA-hr7j-63v7-vj7g, CVE-2025-68954 |
| **S-04** | Every RPC between daemon and panel is bound to the node identity. Queries and reports about servers of other nodes are rejected. Negative test per RPC. | Pterodactyl CVE-2026-26016, Pelican GHSA-v97c-v3vw-p5ff |
| **S-05** | Egg templating: The context contains only an allowlist of server values. Daemon configuration, tokens and secrets are not reachable. Substitution in a single pass, never recursive. Fuzz test with placeholders in variable values. | Wings CVE-2026-52855 |
| **S-06** | Disk space is reserved **before** writing and enforced in the fs layer for all write paths (API, SFTP, archive, installer output, restore). The daemon keeps a minimum reserve free on the disk and stops writes before reaching it. | Wings CVE-2026-61617 |
| **S-07** | Every parser for user-controlled data has size, depth and time limits (configs, including the egg config editors `ini`, `xml` and `toml` of SPEC-0014 D17 and D46, archives, egg import, WebSocket messages). | Wings CVE-2026-52857 |
| **S-08** | Daemon endpoints and SFTP: handshake and read timeouts, connection limits per IP and token, fuzzing of the protocol handlers. | Wings CVE-2026-52856, CVE-2025-69199 |
| **S-09** | Rate limits never with a global key; login lockouts per account **and** IP, time-limited. | Pterodactyl CVE-2026-61609 |
| **S-10** | TOTP: store consumed time steps per user, reject reuse. Recovery codes single-use. | Pterodactyl CVE-2025-69197 |
| **S-11** | Check quotas (servers, databases, backups, allocations) in the same transaction with a row lock or constraint. Concurrency test. | Pterodactyl CVE-2025-69198, CVE-2026-35202 |
| **S-12** | User values never become file paths, template names, module names, or SQL without parameters. They are never passed as a shell argument; as an argument to an external program (e.g. restic, tar) they come only after `--`, so they cannot become an option (option injection). Shell only in the container. | Pterodactyl CVE-2025-49132 |
| **S-13** | Secrets have their own Go type that renders as `[redacted]` in slog, JSON and error messages. No request bodies in the log. CI check for log calls with password fields. | Pterodactyl CVE-2024-49762 |
| **S-14** | The daemon checks Docker, runc and kernel versions at startup and periodically against a signed, shipped list of known vulnerabilities (warning only, ADR-0030). | runc CVE-2025-31133/52565/52881, CVE-2026-31431 |
| **S-15** | Halvo bridge: containers reach neither host ports of the daemon/panel nor link-local metadata addresses; outgoing traffic otherwise open (plugins need internet). | OWASP Docker Rule #6 |
| **S-16** | Security-critical paths (`internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`) change only with `security_critical: true` in the task file, review by Jonas (`CODEOWNERS`) and a green attack corpus. | Project assumption K6 |

### 6.1 Comparison with the OWASP Docker Security Cheat Sheet

| OWASP rule | Halvo v1 |
|---|---|
| #0/#1 Host and Docker up to date, do not expose the daemon socket | S-14; Docker socket only local for the daemon, never in the container, no TCP |
| #2/#3 non-root, minimal capabilities | yes (03 §3) |
| #4 no-new-privileges | yes |
| #5 Control connectivity between containers | partially: one bridge per node, S-15; network per owner only in v2 (03 §3) |
| #6 Limit resources | yes |
| #7 read-only filesystem | yes for servers; installers are read-only unless the egg uses package mode (SPEC-0002 D68) |
| #9 Scan images | no in v1 (T-L05) |
| #11 Rootless mode | no: daemon needs root (ADR-0008); instead user namespaces by default on new nodes (ADR-0028, T-E2) |
| #13 Supply chain (signatures, provenance) | for Halvo itself yes (ADR-0024), for game images no |

Source: [OWASP Docker Security Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Docker_Security_Cheat_Sheet.html).

## 7. Decided (Jonas, 2026-11-22)

All four points were decided by Jonas on 2026-11-22 (ADR-0027 to ADR-0030). The options and recommendations stay as the record of the decision.

### T-E1 – For whom must the isolation between servers hold? (**decided 2026-11-22: Option A, [ADR-0027](../decisions/0027-isolation-against-other-tenants.md)**)

Context: Pelican and Pterodactyl are also used by hosters who rent servers to strangers. Halvo's initial focus is Minecraft networks, so often a team with trusted subusers.

- **A – Unrelated, paying tenants on the same node** (K2 is the main attacker). All rules from §6 are mandatory for v1, container escape is a release blocker.
- **B – Only our own team and trusted subusers.** Hardening "best effort", hosters are advised against it. Saves little: most measures are needed against malicious plugins (K3) anyway.

**Recommendation: A.** The extra effort is small because the draft is already designed for it, and you cannot control how operators use Halvo.

**Decision: A** ([ADR-0027](../decisions/0027-isolation-against-other-tenants.md)).

### T-E2 – User namespaces (userns-remap) as default on new nodes? (**decided 2026-11-22: Option A, [ADR-0028](../decisions/0028-user-namespaces-default-on-new-nodes.md)**)

Context: The CNCF names user namespaces as the most important additional layer against the runc escapes of 2025. With userns-remap, root in the container is an unprivileged user on the host. The architecture draft (03 §3) had deferred this to "later", because it applies to the entire Docker daemon and ownership of bind mounts must be prepared ([Docker Docs: userns-remap](https://docs.docker.com/engine/security/userns-remap/)). **Reassessed:** Since Halvo installs Docker on new nodes itself (ADR-0021) and creates the server directories itself, both objections no longer apply for fresh nodes.

- **A – Default on nodes that Halvo installs fresh**, can be disabled; on existing Docker installations only a recommendation in `halvo doctor`.
- **B – Optional, default off** (as previously in the draft).
- **C – Later (v2)**, not supported in v1.

**Recommendation: A.** A later switch is expensive because all server files have to change owner. Risk: images that strictly require real root, and other containers on the same Docker daemon. M2 (sandbox) must test both with the default eggs (Paper, Velocity, Vanilla); if the test fails, B applies.

**Decision: A** ([ADR-0028](../decisions/0028-user-namespaces-default-on-new-nodes.md)), with the same fallback: if the M2 test with the default eggs fails, B applies.

### T-E3 – Two-factor or passkey mandatory for admins? (**decided 2026-11-22: Option B, [ADR-0029](../decisions/0029-two-factor-for-admins-configurable.md)**)

- **A – Mandatory for all admin accounts** (passkey or TOTP); enforced at the first login after setup. Configurable for normal users as in Pelican.
- **B – Only configurable as in Pelican** (admin decides, default off).

**Recommendation: A.** Chain 3 in §5 is the one with the greatest damage. An admin can control arbitrary eggs, images and nodes.

**Decision: B** ([ADR-0029](../decisions/0029-two-factor-for-admins-configurable.md)); the recommendation was not followed. Admins without a second factor get a notice (§5).

### T-E4 – How does the daemon react to Docker/runc/kernel with a known escape vulnerability? (**decided 2026-11-22: Option B, [ADR-0030](../decisions/0030-outdated-container-runtime-warn-only.md)**)

- **A – Block new server starts**, let running servers keep running, warning in the panel; admin can override per node for 7 days (with an activity entry).
- **B – Only warn** in the panel and in `halvo doctor`.
- **C – Daemon does not start at all.**

**Recommendation: A.** B gets ignored, C takes down the entire network when kernel updates are behind. The list of vulnerabilities ships signed with the releases (ADR-0024), so that a compromised channel cannot empty it.

**Decision: B** ([ADR-0030](../decisions/0030-outdated-container-runtime-warn-only.md)); the recommendation was not followed. S-14 implements the warning.

## 8. Did we do a good enough job? (Maintenance)

**v1 walk-through record (2026-11-28, TASK-0160).** TASK-0141–TASK-0148
walked all eight boundaries on 2026-11-27 at `f02b4661`; TASK-0164
re-checked 24 original gap rows at `619fc5ab` on 2026-11-27 and retained
all 24 as gaps because source changes and CI wiring alone did not prove
passing candidate tests. The eight walk-through files contain 81 threat
rows plus privacy and 71 parity D/E rows; see
the external-review package (maintainers' internal notes) for the
original findings and the re-check task (TASK-0164)
for current re-check evidence. Its original review package predates some
merged fixes; it is not a current passing release verdict.

Release maintenance now uses [the seventeen release criteria](../release/v1-criteria.md)
and `task release:check`: no walk-through gap may remain; every priority-h
threat needs a passing candidate CI test (SPEC-0015 D28), and new residuals,
the M3 gate note, review/pentest completion or waiver and manual AC approvals
are collected only in the maintainers' release checklist (internal notes).
No approval is filled by an agent. The binding dedicated-host performance
run, new installation budgets (panel usable in 2 min / Paper reachable in
5 min, TASK-0201), candidate CI evidence and the RC VPS soak remain release
work; local smoke or historic evidence cannot stand in for them. Re-run the
walk-through re-check after each fix batch and the full release report on
the chosen clean commit. A report can say only “ready for Jonas's decision”.


- **Before every spec:** enter the affected `T-…` and `S-…`; new boundary or new asset → add it here.
- **Before the v1 release:** the external review of the packages from S-16 and the pentest are waived for v1.0.0 ([ADR-0049](../decisions/0049-release-gate-simplification.md)); an internal, agent-assisted review of the S-16 areas and the update chain with the attack corpus follows by 2027-06-30. Every threat with priority **h** has a test that runs in CI.
- **Ongoing:** monitor advisories of Wings, Pterodactyl Panel, Pelican, runc, Docker, `x/crypto`, restic (GitHub Security Advisories, govulncheck). Every new vulnerability in a reference project is added here as a row with "applies to Halvo? yes/no, why".
- **Note on research:** Pelican Wings is a fork of Wings; I have not checked whether the 2026 Wings vulnerabilities also exist there. The advisories for `pelicanplatform/pelican` (e.g. CVE-2026-42571) concern a **different project** (OSG data federation, versions 7.x) and are deliberately not considered here.

## Sources (all retrieved on 2026-11-22)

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
