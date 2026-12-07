# 09 – Installation and setup: one command, then a wizard in the browser

As of 2026-11-30 (checked against `deploy/install/*.sh`, the setup service and the web setup wizard, TASK-0252; earlier flow update TASK-0221) · Part of [Architecture v1](README.md)

## Requirement (Jonas, 2026-11-22)

> [Halvo's] installation and configuration process should be considerably simpler than with Pterodactyl/Pelican. There you first have to pre-install packages. Ideally, installation should work via **a single Bash command** followed by a **setup wizard on the web**.

This is a separate differentiator for v1 (alongside quality and security, ADR-0004), recorded in [ADR-0021](../decisions/0021-one-command-install-panel-native.md).

## Starting point in the reference projects

With Pterodactyl, the operator first needs PHP with extensions, Composer, nginx or Apache with upload limits, MySQL/MariaDB, Redis, a cron entry for the scheduler, a systemd service for the queue worker ("pteroq") and certificates via certbot (`analyses/pterodactyl/03-admin-ops.md` §5). Pelican has a web installer, but the same PHP chain (PHP-FPM, Composer, queue worker, cron; in the Docker image additionally supervisord, Caddy, supercronic) (`analyses/pelican/PELICAN_FEATURE_INVENTORY.md` T4 §4.2–4.3). On every node, Wings comes on top with its own Docker installation and config file.

## Why this is easier with Halvo

Halvo is two static Go binaries. The panel binary contains API, SPA, worker and scheduler in one process (01 §1): no web server, no queue service, no cron, no Redis (River uses PostgreSQL, 01 §5). The daemon connects to the panel by itself ([ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)), so nothing needs to be configured on the panel for control. Only PostgreSQL and Docker remain, and the script installs them itself.

## Panel flow

```bash
curl -fsSL https://get.halvo.dev/install.sh | sudo bash -s -- [--https-port 443] [--http-port 80] [--public-url URL] [--open-firewall]
```

The download host is `https://get.halvo.dev`, which redirects to the GitHub Release assets of `halvo-dev/halvo` (ADR-0041, [setup](../release/get-halvo-dev.md)); `--release-url` overrides it. `--help` lists every option; [deploy/install/README.md](../../deploy/install/README.md) has the full reference.

The script (`deploy/install/install.sh`; documented and readable, signed with every release; each script is self-contained, `install.sh` about 1 500 lines and `node.sh` about 1 760, so "small" means one file you can read, not a line budget):

1. Checks the system: root, Ubuntu 24.04/26.04 or Debian 12/13, amd64/arm64, systemd, cgroup v2, at least 900 MiB memory and 5 GiB free under `/var/lib/halvo`. It then installs only the distribution's base tools (`ca-certificates`, `curl`, `openssl`, `iproute2`), checks that the HTTP and HTTPS ports (default 80 and 443, `--http-port`/`--https-port`) are free unless the panel already runs, and that it can form a public URL (`--public-url`, else `https://<first IPv4 address>`). Clear error message with a solution instead of a half-finished installation.
2. Downloads the channel index, the release manifest and the Halvo `.deb`, verifies their minisign signatures, the index expiry, the version and the package's SHA-256, refuses a downgrade, and later installs exactly that local file (no APT repository in v1, SPEC-0012 D31). Nothing third-party is added before this verification.
3. Writes `/etc/halvo/halvo.env` (ports, `HALVO_INITIAL_PUBLIC_URL`, no secrets) and `update.env` once, then installs missing dependencies **itself**: PostgreSQL 18 from PGDG with a pinned key (ADR-0021), and the verified panel package. The panel host gets no Docker; Docker comes with `node.sh` on hosts that run game servers (including the panel host when it is also a node).
4. The package creates the master key (06 §2; `/etc/halvo/credentials/master.key`, once); the script creates the two database logins (`halvo_owner` for migrations, `halvo` at runtime, D43), runs the migrations, starts the panel via systemd and waits up to 60 s for `/health/live`.
5. Checks the host firewall (TASK-0223, audit J-10): when `ufw` or `firewalld` is active and does not allow the panel's HTTPS or HTTP port (`HALVO_LISTEN`, `HALVO_HTTP_LISTEN`), it prints the exact allow commands as a warning and goes on; with `--open-firewall` it runs them itself and stops if a port is still blocked (see [Firewall handling](#firewall-handling)).
6. Runs `halvo setup code`, which prints to the terminal only and never to the log (SPEC-0012 D19): the setup URL (`https://<public URL or IP>/setup`, without the code), the **one-time setup code** with its expiry (24 h) and, while the panel serves its self-signed certificate, that certificate's SHA-256 fingerprint to compare with the browser. Below that the script lists the two terminal commands the wizard will ask for (D33): `sudo halvo recovery init` and `sudo halvo master-key export --out /root/halvo-master.key`.

Along the way the script prints one `Phase <name>: <seconds>s` line per timed phase (`base-tools`, `release-verification`, `postgres-and-panel-packages`, `database-logins`, `migrations`, `panel-start-and-tls`, `firewall`); `node.sh` does the same for its phases. Everything is also logged to `/var/log/halvo-install.log` (node: `/var/log/halvo-node-install.log`), without secrets. A re-run is safe: it keeps the configuration, credentials, logins and data.

**Setup wizard in the browser** (P-BASE-03, SPEC-0012 D20; operator view in [setup-wizard.md](../operator/setup-wizard.md)):

1. Enter the setup code (prevents a stranger from taking over the fresh instance; the code expires after 24 h and trades for a 2 h setup session; failed attempts are rate limited, D35).
2. Language.
3. Panel name and optional domain. If a domain is set, the panel **obtains a Let's Encrypt certificate** right away (ACME in the binary, TLS-ALPN-01 or HTTP-01, at most 3 minutes, no certbot), makes `https://<domain>` the public URL and moves the wizard there with a one-time handover link. If the certificate cannot be obtained, the step fails with a hint to check DNS and ports 80/443 or to continue without a domain. Without a domain: the self-signed certificate stays.
4. Create the admin account (the root admin), then the normal sign-in; if sign-in needs a second factor, the operator sets it up right then.
5. Mail: a link to the mail settings (SMTP and a test mail are there) and the delivery status; the operator marks the step done or skips it.
6. **Recovery words** (ADR-0014, ADR-0023): the wizard shows `sudo halvo recovery init`; the words appear once on the terminal, never in the browser (D33). The step completes only when the panel sees the recovery configuration.
7. **Master key backup**: the wizard shows `sudo halvo master-key export --out /root/halvo-master.key`; the operator copies the file off the server (a terminal export, not a browser download, D33). The step completes only after an export has run.
8. Backup target: a link to the backup targets (on the node or S3-compatible); mark done or skip.
9. **Use this server as a node**: the wizard creates the node itself, with the instance name (else "Local node") and `https://<panel host>:8443` suggested from the public URL, and shows the `halvod enroll` command and the install line with `--local` and, while the panel is self-signed, `--fingerprint`. The install line carries no token; `node.sh` asks for the token the page shows. The command runs in a terminal on the server (no privilege escalation from the browser); the wizard waits live until the node has connected and only then lets the operator continue; the server also refuses "continue" until an enrolled node exists (TASK-0216, audit J-05). An unconnected node from an earlier attempt gets a new command instead of a second node.
10. Eggs: Paper, Velocity and Vanilla ship with Halvo (in the web bundle) and are **preselected**; already installed ones are not offered again. One click previews the selected eggs through the normal import preview and one more imports them. This works when the egg index cannot be reached; the same step also lists the eggs of the egg index (P-EGG-06, TASK-0221, audit J-07).
11. Finish: closes the setup for good (the setup code and session stop working) and opens the admin dashboard.

Language, instance and admin are required; all later steps can be skipped and changed later in the admin area.

## Flow for an additional node

In the panel: **Nodes → Add node** → name and public URL (default port 8443) → the panel shows the one-time token (1 h, single use), the `halvod enroll` command with that token for a server that already has halvod, and the one-command install line without the token (02 §3, TASK-0186):

```bash
curl -fsSL 'https://get.halvo.dev/node.sh' | sudo bash -s -- --panel https://panel.example [--fingerprint <sha256>] --public-host node-1.example [--local]
```

The install line carries no token: `node.sh` asks for it on the terminal (or reads a `0600` `--token-file`), so it stays out of the shell history and the process list (audit J-11). `--token` still works but warns. `--fingerprint` appears while the panel serves its self-signed certificate; `node.sh` compares it with the certificate the panel serves before installing anything, and halvod then trusts exactly that certificate. `--local` (added by the wizard's node step) skips the reachability check over the public address. The script checks the system (at least 2 GiB memory, 5 GiB free, no Docker from snap, a case-sensitive servers directory), installs Docker CE only if no Docker is present, installs the verified daemon package, sets up the data-path TLS (given files, `--tls-acme-domain` for Let's Encrypt, or a self-signed certificate for the public host), enrolls the node and starts it. The panel page waits live and switches to "Node connected" as soon as the control channel is up. The operator does not have to touch a config file. After the daemon starts, `node.sh` checks the firewall for the data-path and SFTP ports (default 8443 and 2022) the same way as `install.sh` does for the panel, and `--open-firewall` opens them ([Firewall handling](#firewall-handling)). It ends with `halvod doctor` and prints the matching `halvod uninstall` command.

### Firewall handling

Halvo never changes the host firewall on its own; a blocked port is a warning, not an error, so the one-command path keeps working (TASK-0223, audit J-10).

- **Check.** With an active `ufw` (`ENABLED=yes` and the `ufw` program present) or `firewalld` (`firewall-cmd --state` running), `install.sh` checks the panel's HTTPS and HTTP ports and `node.sh` and `halvod doctor` check halvod's data-path and SFTP ports (`HALVOD_LISTEN`, `HALVOD_SFTP_LISTEN`; loopback listeners and a disabled SFTP are skipped). The check is read only: ufw's rules files and default input policy, `firewall-cmd --query-port` (and `--query-service=http(s)` for 80/443) in the default zone.
- **Report.** For every blocked port the scripts and `halvod doctor` print the exact commands: `sudo ufw allow <port>/tcp`, or `sudo firewall-cmd --permanent --add-port=<port>/tcp` plus the same runtime rule (never `--reload`, so the daemon's `inet halvo` nftables table and Docker's rules stay untouched).
- **`--open-firewall`.** `install.sh` and `node.sh` run these commands only with this flag, then check each port again and stop with an error when one is still blocked; a re-run is safe.
- **Node page.** The daemon sends the same check to the panel as the node check `firewall` (NodeLink `NodeCheckId` 9 with the manager and the blocked ports, v1.10; TASK-0240). The node page lists it under **Checks** and, on a warning, shows the exact allow commands with a copy button. The check is warn only (never failed) and refreshes with every Hello.
- **Game ports.** Ports that Docker publishes for allocations bypass ufw; filtering them belongs in front of the node. Operator view: [Security, ufw and firewalld](../operator/security.md#ufw-and-firewalld).

## Security of `curl | bash`

The one-command path is convenient, but you run someone else's code as root. Countermeasures:

- Script only via HTTPS from our own domain; it does nothing before it has been downloaded completely (function called at the end, protection against interrupted downloads).
- The script only installs Halvo packages whose minisign signature it has verified (SPEC-0012 D31); the script itself is documented and runs nothing before its last line.
- Alternative for the cautious in the docs: download the script and its `.minisig`, verify it with `minisign` against the release key, read it, run it ([deploy/install/README.md](../../deploy/install/README.md)). Sigstore covers the package, not the script: `--verify-sigstore` additionally checks the package's keyless signature (D5, E-05).
- The node install line carries no token. Enrollment tokens are short-lived (1 h) and single-use; the `halvod enroll` line for an existing daemon still contains one, and once used it is worthless in the shell history.

## Configuration after installation

- No `.env` files to edit: settings in the UI (01 §9). Config files in `/etc/halvo/` only for bootstrap and for operators who want to automate.
- `halvo doctor` (panel and daemon) checks the installation and explains every deviation with a suggested fix; the health page shows the same checks (P-BASE-05).
- Updates: one click in the panel (self-update, 06 §4); `apt upgrade` does not update Halvo, because there is no APT repository (SPEC-0012 D31).
- Uninstall: `halvo uninstall` keeps `/var/lib/halvo`, the database and backups; `--purge` deletes them after a typed confirmation. Nodes: `halvod uninstall` (`node.sh` prints the exact command).

### E-08 – How does the panel run after the one-command install? (**decided 2026-11-22: Option A, [ADR-0021](../decisions/0021-one-command-install-panel-native.md)**)

| Option | What happens |
|---|---|
| **A: Native packages, PostgreSQL from the official PostgreSQL APT repository** (recommendation) | Panel as a systemd service from `.deb`, PostgreSQL 18 from the PGDG repository (same version on all distros instead of distro versions). Self-update with rollback is simple (swap binary, `pg_dump`), no Docker socket needed, the panel host does not need Docker if it is not a node. Docker Compose remains as a second, documented path for operators who want containers. |
| B: Containers: script installs Docker and starts panel + PostgreSQL as a Compose stack, plus a small host service for updates | Same environment everywhere, PostgreSQL version fixed in the image. Self-update needs the host service (the panel itself does not get a Docker socket). Docker becomes mandatory even on pure panel hosts. |
| C: Offer both as equals, script asks | Maximum freedom, but double the tests and support for the installation, which is supposed to be simple in the first place. |

## Consequences for other documents

- 06 §5 (Installation and packages) is refined by this document and aligned with ADR-0021.
- README, risk 3 ("Self-update in Docker deployments") is mitigated with option A, because the default path is native.
- New parity deviation in the positive sense: "One-command install and setup wizard" is a Halvo goal in the parity list (P-BASE-03, ADR-0021).
- Acceptance for v1 (SPEC-0012 D59, D60, decided by Jonas on 2026-11-28): from the install command, without editing a file, the panel answers the setup API over TLS within **120 seconds** (hard limit). The first Paper server's TCP time is recorded against a **300-second target that is not a release blocker** for now. The binding measurement is the release candidate on a fresh VPS (the RC-INSTALL-BUDGET row of the maintainers' release checklist). The nested-KVM fresh-VM run on the maintainers' test VM ([test/install/README.md](../../test/install/README.md)) is a regression guard: it fails above 120 seconds for the panel or above a **900-second Paper ceiling** and reports the actual Paper time against 300 seconds.
