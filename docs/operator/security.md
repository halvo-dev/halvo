# Security hardening

Halvo assumes that every server owner may run arbitrary code in their own container and must not reach other tenants, the node or the panel (ADR-0027). The defaults enforce that; this page lists what the operator adds on top.

## Shared hosts: check that disk limits are hard

**Run this on every node before you give servers to people you do not fully trust.** The one-command install also succeeds on a filesystem without project quotas. The node then only *measures* disk use: it scans each running server every 60 seconds (`--disk-check-interval`) and stops a server above its limit. Between two scans a server can write until the filesystem is full, and every other server on that filesystem, and the host itself, runs out of disk with it ([Quota modes](nodes.md#quota-modes)). Halvo's own uploads, file manager writes and restores reserve space first; writes from inside the container do not.

On the node, as root:

```sh
sudo halvod doctor --probe | grep -A1 '^disk_quota'
```

`--probe` runs the quota enforcement probe: a test directory below the servers directory with at most 3 MiB of writes, removed again afterwards ([Quota modes](nodes.md#quota-modes)). Without `--probe` the line only says `not probed` and proves nothing.

**Hard limits** (mode `project_quota`: the kernel enforces every write, and Docker userns-remap keeps containers from changing their project) print `ok` and no `fix:` line, so `grep -A1` shows the next check after it:

```text
disk_quota               ok
memory                   ok
```

**Soft limits** (mode `measured`: no project quotas on the servers directory's filesystem, or the probe write did not finish in 30 seconds) print a warning with the fix:

```text
disk_quota               warning
    fix: use a dedicated XFS data volume mounted with prjquota at --servers-dir, or run tune2fs -O project,quota on the unmounted ext4 filesystem and mount it with prjquota
```

**Kernel limits without userns-remap** (mode `project_quota_without_userns`) are not hard either: root in a container can move its files out of its project until the next start's repair. They print:

```text
disk_quota               warning
    fix: enable Docker userns-remap (ADR-0028): halvod setup-docker --userns-remap=default on a fresh Docker
```

Accept only `ok`. A `failed` line means the probe could not run at all; the detail in brackets names the reason. For a servers directory that is not `0700` and owned by root, or `probe project ID in use`, fix it as the line says and probe again.

With `halvod` 1.0.0-beta.1 the probe fails on a node that was re-enrolled (`halvod enroll --force`, for example after a [panel restore](disaster-recovery.md#reconnect-the-nodes) or a re-pin): `the quota probe could not run: the daemon store cannot be opened`. The `fix:` line about `--servers-dir` does not apply then. Update `halvod`, or read the mode the running daemon detected at its last start:

```sh
sudo journalctl -u halvod -b -o cat | grep '"disk quota' | tail -n 1
```

Hard limits show `"mode":"project_quota"`. Soft limits show `"mode":"measured"` or the warning `disk quota probe not enforced; the node uses measured disk limits`:

```text
{"time":"…","level":"INFO","msg":"disk quota mode detected","mode":"measured","filesystem":"ext4"}
```

On the panel host, `sudo halvo doctor` lists the result each node reported at its last start, one line per node (`WARNING  node NAME: disk_quota  halvod doctor: warning` for a soft node). The panel shows the same result: a node with hard limits says **Hard disk quotas active** (**Harte Speicherquoten aktiv**) under **Host** on its page; a soft node carries the warning **Disk limits are only measured, not enforced** (**Speicherlimits nur gemessen, nicht hart durchgesetzt**) or **Disk limits are not fully enforced** (**Speicherlimits nicht vollständig durchgesetzt**) on its page and its card.

To get hard limits, follow [Getting hard quotas](nodes.md#getting-hard-quotas) and [User namespaces](nodes.md#user-namespaces-userns-remap), restart `halvod` and run the check again. Repeat it after you change the data disk or reinstall Docker, and after a start on a busy disk: a probe that timed out leaves the node in `measured` mode until `halvod` restarts.

## Firewall ports

Open only these ports. Everything Halvo does not list here can stay closed.

**Panel host, inbound**

| Port | From | Purpose |
|---|---|---|
| 443/tcp (`--https-port`, `HALVO_LISTEN`) | browsers, API clients, every node | the panel and the nodes' outbound control connection (nodes connect to the panel, never the other way, ADR-0019) |
| 80/tcp (`--http-port`, `HALVO_HTTP_LISTEN`) | the internet | ACME HTTP-01 validation and the redirect to HTTPS; needed for Let's Encrypt |
| gateway ports | nodes only | only if you run backup gateways on this host ([Backups](backups.md#backup-targets)) |

PostgreSQL (5432) must not be reachable from outside; the installer's PostgreSQL listens locally.

**Node, inbound**

| Port | From | Purpose |
|---|---|---|
| 8443/tcp (`HALVOD_LISTEN`), or 443/tcp with `--tls-acme-domain` | browsers | the data path: console, file manager, downloads |
| 2022/tcp (`HALVOD_SFTP_LISTEN`) | SFTP clients | server files over SFTP; empty value disables it |
| the servers' ports (TCP and UDP) | players | game traffic, exactly the ports assigned to servers |

The Docker API must never listen on TCP (2375/2376). Macvlan servers have their own addresses on the parent network; filter them on that network ([Mounts and macvlan](mounts-and-macvlan.md#s-15-notes-for-macvlan)). The rules of the host firewall apply to servers in [host mode](mounts-and-macvlan.md#host-network-mode), so their ports must be allowed there.

**Outbound** the panel needs HTTPS to the download host, the ACME CA, your SMTP server and webhook targets. It also fetches from URLs that people enter: an egg to import, and a picture for a server or an egg ([Server and egg pictures](eggs.md#server-and-egg-pictures)). Once a day it fetches the update URL of every egg that has one ([Updates of imported eggs](eggs.md#updates-of-imported-eggs)). These fetches use HTTPS only and never reach private, loopback, link-local or metadata addresses; without outbound access they fail, uploads still work and new versions of eggs are not found. A node needs HTTPS to the panel, the download host, the image registries and the ACME CA. Game servers keep internet access by design (S-15).

Containers never reach the host's ports or the metadata address, whatever your firewall says: the daemon enforces this in its own nftables table ([Mounts and macvlan](mounts-and-macvlan.md#the-default-the-halvo-bridge)).

### ufw and firewalld

Halvo never changes the host firewall on its own. When `ufw` or `firewalld` is active, `install.sh` checks the panel's HTTPS and HTTP ports, and `node.sh` and `halvod doctor` (check `firewall`) check the node's data-path and SFTP ports, each as configured (`HALVO_LISTEN`, `HALVO_HTTP_LISTEN`, `HALVOD_LISTEN`, `HALVOD_SFTP_LISTEN`; loopback listeners and a disabled SFTP are skipped). For every port that is not allowed they print the exact commands, for example on a node with the defaults:

```sh
sudo ufw allow 8443/tcp
sudo ufw allow 2022/tcp
```

or with firewalld (the permanent and the runtime rule; no `--reload` is needed):

```sh
sudo firewall-cmd --permanent --add-port=8443/tcp --add-port=2022/tcp
sudo firewall-cmd --add-port=8443/tcp --add-port=2022/tcp
```

Pass `--open-firewall` to `install.sh` or `node.sh` to let the script run these commands; it then checks again and stops with an error if a port is still not allowed. Without the data-path port the console and the file manager fail from outside (the panel shows **Your browser does not trust this node yet** (**Ihr Browser vertraut diesem Knoten noch nicht**), because the browser cannot tell a blocked port from an untrusted certificate); without the SFTP port SFTP clients time out. The node page lists the same check as **Firewall** under **Checks** (**Prüfungen**) and, while a port is blocked, shows these commands with **Copy the firewall commands** (**Firewall-Befehle kopieren**); it refreshes when the daemon reconnects. **Check reachability** (**Erreichbarkeit prüfen**) in the section **Reachability from this browser** on the same page tests from your browser whether the node's data-path address answers, and names these causes when it does not.

The check reads ufw's own rules files (`/etc/ufw/user.rules`, `/etc/ufw/user6.rules`) and the default input policy, and asks firewalld with `firewall-cmd --query-port` in its default zone. It looks for allow rules only: a ufw deny rule placed before an allow rule, a rule limited to an interface you do not use, or a firewalld zone other than the default one are not detected. Run `halvod doctor` as root; without root it cannot read ufw's rules and reports that instead.

**Game ports bypass ufw** (not with a [rootless Docker](rootless.md#differences), where you must allow them). Halvo publishes each server's ports (allocations in the API) through Docker. Docker forwards published ports in its own firewall chains before ufw's rules see the traffic, so ufw rules neither open nor block game ports (Docker documentation, "Packet filtering and firewalls", section "Docker and ufw"). You therefore do not add ufw rules for game ports, and a `ufw deny` does not close one: a game port is reachable exactly while a server holds it. To restrict who reaches game servers, filter in front of the node (your provider's firewall or a network firewall). With firewalld, Docker puts its bridges into its own `docker` zone; published ports work without a firewalld rule as well.

## Two-factor authentication for admins

Halvo supports TOTP, email codes and passkeys as second factors (passkeys need a real domain in `app.public_url`). The instance setting `auth.mfa_required` decides who must have one (ADR-0029):

| Value | Effect |
|---|---|
| `none` (default) | nobody is forced; an admin without a second factor sees a permanent warning on **Security and sign-in** in the user menu, and the admin dashboard and **Health** count the admins without one |
| `admins` | root admins and every user with an admin role must enroll a factor at their next sign-in; their API keys are refused (`mfa_required`) until they have one |
| `all` | every user |

Set it to `admins` (or `all`) as a root admin under **Settings → Sign-in** (**Einstellungen → Anmeldung**): **Require a second factor** (**Zweiten Faktor verlangen**) offers **Nobody**, **Admins (root admins and role holders)** and **Every user** (**Niemand**, **Admins (Root-Admins und Inhaber von Rollen)**, **Alle Benutzer**). Or lock it in `halvo.env` with `HALVO_AUTH_MFA_REQUIRED=admins`. A change applies to existing sessions at their next request.

If an admin loses every factor, recover on the panel host:

```sh
sudo halvo auth recover USERNAME     # removes the factors, prints a one-time recovery link
sudo halvo user disable-mfa EMAIL    # removes every second factor, ends all sessions
```

Login lockouts count per account and per address and expire by themselves (S-09); nobody can lock out an account from everywhere.

## Trusted proxies

Behind a reverse proxy or a CDN, the panel sees the proxy's address as the client. Every per-address limit (login lockout, rate limits, setup code attempts) would then treat all users as one. Tell the panel which proxies to trust:

- `security.trusted_proxies`: the proxies that connect to the panel, up to 64 CIDRs (root-only setting; `HALVO_SECURITY_TRUSTED_PROXIES=198.51.100.10/32,2001:db8::10/128`). Only when the direct peer is in this list does the panel read `X-Forwarded-For`, from right to left, skipping trusted hops; the first untrusted hop is the client. Without a trusted peer the socket address is used and the headers are ignored.
- `security.edge`: for a proxy of your own that has Cloudflare in front of it. `cloudflare` makes the panel also accept `CF-Connecting-IP` when the hop in front of your trusted proxies is a Cloudflare address. The Cloudflare ranges for this check come from a file shipped with the release (nothing is fetched at runtime).

Both are in **Settings → Proxies and client addresses** (**Einstellungen → Proxys und Client-Adressen**): **Trusted proxies** (**Vertrauenswürdige Proxys**) and **Edge proxy** (**Edge-Proxy**, values **None or another proxy** and **Cloudflare**).

With Cloudflare, `security.trusted_proxies` depends on who connects to the panel:

- **Cloudflare connects directly:** list Cloudflare's ranges. `security.edge` alone does nothing here, and the panel sees every visitor as Cloudflare. Cloudflare publishes the current ranges on its page `www.cloudflare.com/ips`; Halvo does not update your entries. All customers of Cloudflare share these ranges ([what that means](nodes.md#cloudflare)).
- **A proxy of your own stands between Cloudflare and the panel:** list only that proxy and set `security.edge` to `cloudflare`.

Each address in the list may have half of the connections of the panel, any other address a tenth. With the usual limit for open files, that is 104857 connections for a proxy; without the entry, all of its visitors share 20971. [Connections to the panel](configuration.md#connections-to-the-panel) has the numbers and how to raise the limit.

List the single addresses of proxies you control, not a whole private network such as `10.0.0.0/8`. Whoever connects from an address in the list can name any client address. In a private network that includes the game servers on your nodes: they could get past the login lockout and the limits per address, and put false addresses into the activity. The proxy connects to the panel over HTTPS (the panel does not serve cleartext in production) and must keep the `Host` header.

## Client IP addresses and account privacy

Activity events, including successful and failed login events, can store the client IP address and user agent in `activity.events`. Login sessions store them in `auth.sessions`; API keys can store their last-use IP in `auth.api_keys`. Behind a proxy, the [trusted-proxy configuration](#trusted-proxies) determines which client address is recorded.

Whoever reads a database password leaves `server:database.view-password` in the activity log: an owner or a subuser who shows it on the page of the databases, an admin, or an API key, also through the API for tools made for Pterodactyl and Pelican. The event has who asked, the server, the number of databases and the names of the first 20, never a password. If it cannot be stored, the password is not given. Owners see in the activity of their server when a subuser reads a password. They see the read of an admin there only with the setting `activity.show_admin_on_servers`, like every other action of an admin. The log of the administration always shows both.

The instance setting `activity.retention_days` controls activity and client-data retention: the default is 90 days and the allowed range is 30–3650 days. Set it under **System → Settings**, section **Activity log** (**Aktivitätsprotokoll**), as **Keep activity for (days)** (**Aktivität aufbewahren (Tage)**), or lock it with `HALVO_ACTIVITY_RETENTION_DAYS` ([Configuration reference](reference/config.md)). The daily retention job drops only whole monthly activity partitions that lie entirely before the cutoff, so an event and its IP may remain beyond the configured number of days until its whole partition expires. The same job clears the IP and user agent of sessions created before the cutoff and the last-use IP of API keys last used before it; locked rows are retried on a later run. This clears client metadata without ending the session or deleting the key.

Deleting an account removes its login sessions and API keys, but keeps its activity events, including their recorded IP addresses and actor ID, until normal activity retention removes the partition. Account deletion does not immediately erase that audit history.

Users can download their own account data in their account with **Export data** (**Daten exportieren**, `GET /api/client/account/export`) after they confirm their identity. The export includes retained account activity and live-session client metadata, subject to the export's size limits.

Administrators find the same button on the page of a user (`GET /api/application/users/{user_id}/export`). It needs a fresh confirmation of their identity and `admin.users.export`. The acting admin must cover the target's effective admin permissions and hold `admin.servers.read` and `admin.servers.delete` on each node where the target owns a server or is a subuser. Only a root admin can export another root admin's account. The audit log records both accounts. Without `admin.activity.ips`, the download redacts session and activity IPs, API-key last-use IPs and API-key IP allowlists.

## More hardening

- **Keep secrets off the server.** Store the recovery words and the exported master key offline ([Backups](backups.md)); delete the export file from the server. Never put a secret into an env file; Halvo refuses it anyway.
- **Treat terminal output as secret.** The setup code, enrollment tokens and the recovery words are printed once to the terminal. If one may have leaked, revoke it: `halvo setup code --regenerate`, a new node token, `halvo recovery rotate`.
- **Verify what you install.** Check the install scripts with minisign before running them ([Installation](install.md#verify-the-script-first-recommended)). Halvo verifies every package and update against its built-in release keys; never bypass a `release_signature_invalid`.
- **Give nodes hard quotas and user namespaces.** A node in `project_quota` with userns-remap is the strongest isolation ([Nodes](nodes.md#quota-modes)). Leave `userland-proxy` off.
- **Keep the two database logins.** The panel runs on a login that cannot change roles; `halvo doctor` warns about single-login mode.
- **Leave private-network access off.** `mail.allow_private_network` and `webhooks.allow_private_network` are off by default, so SMTP and webhook targets cannot point at internal services; turn them on only for a known internal host.
- **Update promptly.** `halvo doctor` and the **Updates** page warn when update information is older than 30 days.
- **Restrict mounts and the other network modes.** Admin mounts, macvlan, the host network and custom networks are off by default; read the S-15 notes before you enable them ([Mounts and macvlan](mounts-and-macvlan.md)).
- **Keep node maintenance honest.** Maintenance mode refuses client access to a node's servers for everyone, root admins included ([Nodes](nodes.md#node-maintenance-mode)).
