# Troubleshooting by error code

API errors are RFC 9457 problem responses: the `code` field is stable and listed with its HTTP status in the generated [error code reference](reference/errors.md); the web interface shows a translated message for it. The `detail` field (English) names the concrete cause. This page covers the codes an operator meets most often.

First steps for any problem:

1. `sudo halvo doctor` on the panel host and `sudo halvod doctor` on the node ([Doctor output](doctor.md)).
2. The logs: `journalctl -u halvo.service`, `journalctl -u halvod.service`, and for the installers `/var/log/halvo-install.log` and `/var/log/halvo-node-install.log`.
3. For a support request, attach `halvo doctor --json` and `halvod doctor --json`; both are redacted.

## Installation and setup

| Code | Meaning | What to do |
|---|---|---|
| `release_keys_missing` | The build has no production release keys, so it can neither install nor update. | Use an official release; development builds cannot install. |
| `release_signature_invalid` | A downloaded index, manifest or package did not verify. | Do not work around it. Retry later; if it persists, the download host or the path to it is serving something else. |
| `setup_not_initialized` | The wizard was opened before `halvo setup code` ran. | Run `halvo setup code` ([Configuration](configuration.md#running-halvo-commands-from-a-shell)). |
| `setup_code_invalid` | Wrong or expired code (valid 24 hours). | Check for typos; `halvo setup code --regenerate` issues a new one. Repeated failures are delayed, never locked. |
| `setup_step_done` | That wizard step is already done or skipped. | Continue with the next step. |
| `setup_completed` | Setup is finished; every setup endpoint is closed. | Sign in normally. |
| `enrollment_token_invalid` | The node's token is wrong, used or older than 1 hour. | Issue a new token with **New enrollment token** (**Neues Registrierungstoken**) on the node's card under **Infrastructure → Nodes** (or `halvo node token NODE_ID`) and re-run `node.sh`. |
| `node_auth_failed` | The panel refused a node's identity (unknown node, replaced key, replayed assertion). | If the node was deleted or reinstalled, enroll it again with a new token (`halvod enroll --force`). After a panel restore from a dump, a node re-enrolled after that dump needs the same ([Reconnect the nodes](disaster-recovery.md#reconnect-the-nodes)). |

A panel that does not start: `journalctl -u halvo.service` shows the reason. Common ones are a missing `app.public_url` with no `HALVO_INITIAL_PUBLIC_URL` seed, an unknown or secret key in `halvo.env`, an env file with wrong owner or mode ([Configuration](configuration.md#rules-of-an-env-file)), or `schema_too_new`. `keys: the master key does not match the encrypted data in the database` means the master key file belongs to another database, typically after a restore: put the exported key of that database in place ([Panel disaster recovery](disaster-recovery.md#5-start-the-panel-and-check-it)); never start it with a new key.

### Installer and uninstaller messages

These codes are not API errors: `install.sh`, `node.sh`, `halvo uninstall` and `halvod uninstall` print them in their error message (the installers also write them to their log).

| Code | Printed by | Meaning | What to do |
|---|---|---|---|
| `dpkg_locked` | `install.sh`, `node.sh` | Another package manager (often `unattended-upgrades` right after a server's first boot) held the dpkg lock for the whole 10 minutes the installer waited. The installer changed nothing. | Wait until the process named in the message has finished (`ps -p <pid>` prints nothing any more), then run the script again. Check with `sudo fuser /var/lib/dpkg/lock-frontend` that nothing holds the lock. Do not delete the lock files. |
| `dpkg_locked` | `halvo uninstall`, `halvod uninstall` | Same cause, at the uninstaller's `dpkg` step (it also waits up to 10 minutes). The panel uninstaller has stopped `halvo.service` but deleted nothing. The node uninstaller leaves the `halvod` package installed and exits 1; with `--purge` it still carried out its other steps. | Wait for the named process as above, then run the same uninstall command again. A re-run is safe: it removes only what is left ([Uninstall](uninstall.md)). |
| `dpkg_interrupted` | `install.sh`, `node.sh` | An earlier `dpkg` run was interrupted (power loss, a killed `apt`), so `/var/lib/dpkg/updates/` still holds unfinished journal files and `apt-get` cannot install anything. The installer stopped before its first `apt-get` and changed nothing. | Run `sudo dpkg --configure -a`, then the script again. If that fails with `parsing file /var/lib/dpkg/updates/...` and the message says those files contain only zero bytes, the server image is broken: reinstall the server from another image or ask the hosting provider for a fixed one. |

## Updates

| Code | Meaning | What to do |
|---|---|---|
| `update_index_expired` | The signed channel index expired: "update information outdated". | Check that the panel reaches `update.base_url` over HTTPS; the next check fetches a fresh index. |
| `update_preflight_failed` | A preflight check failed (platform, minimum version, disk space, `pg_dump` version, another run). | The `detail` and **Checks before the update** on the **Updates** page name the check; fix it and start again. |
| `update_in_progress` | Another update run is active. | Wait for it; see **Latest updates** on the **Updates** page. |
| `update_unsupported_platform` | The release has no package for this distribution or architecture. | Use a supported OS ([Installation](install.md#requirements)). |
| `update_panel_first` | A node was to get a release whose contract is newer than the panel's. | Update the panel, then the node. |
| `maintenance` (503) | The panel is updating. | Wait; admins with `admin.updates.manage` can still follow the update. If it stays on, `halvo doctor` check `update` shows whether a rollback failed ([Updates](updates.md#rollback)). |
| `schema_too_new` (503) | The database schema is newer than this binary, typically after starting an older version. | Start the newer version again, or restore the dump of the update you are undoing ([Updates](updates.md#rollback)). |
| `migrate: pg_dump failed` (Docker Compose, no error code) | The `migrate` service of 1.0.0-beta.1 may not read the activity log, so only the first `docker compose up -d` works. | Give its login read access, once ([Updates](updates.md#migrate-fails-with-pg_dump-failed)). |
| `permission denied to grant role "halvo_activity_owner"` (Docker Compose, no error code) | The rollback steps of 1.0.0-beta.1 took a right from the login of the `migrate` service. | Give it back, once: `docker compose exec -T postgres psql -U postgres -d halvo -c 'GRANT halvo_activity_owner TO halvo_owner WITH ADMIN TRUE, INHERIT FALSE, SET FALSE'`, then `docker compose up -d`. For a rollback use the [current steps](../../deploy/compose/README.md#rollback). |

## Nodes and servers

| Code | Meaning | What to do |
|---|---|---|
| `node_offline` | The node's daemon is not connected. | On the node: `systemctl status halvod`, `journalctl -u halvod.service`; check that the node reaches the panel's HTTPS port. |
| `invalid project quota configuration: quota directory ...` (daemon startup error) | The named servers or backups directory has the wrong mode or owner. The message prints the actual mode and numeric UID:GID; both roots require `0700`, owned by UID `0` (`root`), even in measured quota mode. Any GID is accepted because group permissions are zero. | Verify that the path is the intended Halvo data root, then apply the exact `chown` and `chmod` commands in the message. See the directory repair steps below. |
| `node_maintenance` | The node is in maintenance mode; client actions on its servers are refused, also for root admins. | Turn maintenance off when your work is done ([Nodes](nodes.md#node-maintenance-mode)). |
| `node_full`, `node_capacity_exceeded` | The node has no free server slot or not enough memory, CPU or disk for the request. | Choose another node, or raise the node's limits or overallocation in its settings. |
| `disk_allocation_exceeded`, `disk_reserve_exceeded` (507) | The requested disk does not fit without dipping into the node's reserve (`--disk-reserve`, default 1 GiB). | Free disk on the node or lower the request; Halvo never overcommits disk. If an image pull was refused, the daemon log names the filesystem (`image pull refused`, field `path`). |
| Node shows **Disk limits are only measured, not enforced** (no error code) | At start the quota probe failed: the servers directory has no project quotas, or a probe write exceeded its 30 s bound on a slow or busy disk. The daemon log says which (`disk quota probe not enforced`, field `reason`). | Put the servers directory on an XFS (or ext4 with `project`) volume mounted with `prjquota` ([Nodes](nodes.md#getting-hard-quotas)); for a timeout, restart `halvod` when the disk is idle and check with `sudo halvod doctor --probe`. |
| `quota_repair_limit_exceeded` | In `project_quota_without_userns`, the start-time quota repair exceeded `--repair-max-entries` or `--repair-max-duration`; the server stays stopped. | Raise the bound for that node, or enable userns-remap so no repair is needed ([Nodes](nodes.md#quota-modes)). |
| `image_not_allowed`, `image_unavailable`, `image_pull_failed` | The node's image policy refuses the image, the image has a label or a volume path that Halvo does not accept, it is missing locally, or the pull failed. | If the daemon log has `image refused`, use another image ([Eggs](eggs.md#what-halvo-takes-from-an-image)). Otherwise allow the registry prefix (`--allowed-image-prefix`), add registry credentials ([Configuration](configuration.md#registry-credentials)), check the node's outbound access. |
| `runtime_failed`, `start_timeout` | Docker failed to create or start the container, or the container did not run in time. During an installation Halvo waits up to two minutes for a Docker that is slow to do it. | `journalctl -u halvod.service` and the server's console. `Docker is slow` in the log means that the node is under load. |
| A server stays **Starting** (no error code) | No console line matched the started detection of its egg. After the start timeout the console shows `[halvo] no started line after <n> s`. The server is not stopped. | Correct the started detection of the egg ([Eggs](eggs.md#how-long-a-server-may-take-to-start-and-to-stop)). |
| `crash_locked` | The server crashed twice within the time set for it (60 seconds by default) and is not restarted automatically (crash loop). | Read the console output, fix the cause, start the server by hand. |
| `config_patch_failed` | An egg's config file could not be patched; for ini, xml and toml files, and for a file whose name comes from a variable, this is only a warning in the start log and the server starts. | Fix the file or the egg's config definition. |
| `network_guard_failed` (503) | The network guard of a server in the macvlan, host or custom mode could not be verified; the server is stopped. | Check nftables and the node's address changes ([Mounts and macvlan](mounts-and-macvlan.md#how-s-15-holds-on-macvlan)). Check with `docker network inspect` that a custom network still exists. |
| `network_mode_unavailable` when a server starts | The node does not offer the network mode of this server, or not this network. | The daemon log has the reason. See the conditions for [host mode](mounts-and-macvlan.md#turning-host-mode-on) and for [custom networks](mounts-and-macvlan.md#turning-a-custom-network-on), or choose another network mode. |
| `allocation_unavailable` when a server in host mode starts | The address of the allocation is not on this node, or its port is below 1024, which no server can use. | Give the server another allocation. The daemon log has the reason. |
| A server stops with a port conflict | It runs in host mode and held a port that the daemon needs. | Give its program another port. If it took the port on purpose, read the [notes for host mode](mounts-and-macvlan.md#s-15-notes-for-host-mode). |
| `mount_invalid`, `mount_not_allowed` in the console (`[halvo] mount … skipped: …`) | The server started without this mount. `mount_invalid`: its source or target breaks a rule, or a symlink or a file is in the place of its directory below `/home/container`. `mount_not_allowed`: the target is below `/home/container`, or a symlink of the image leads it there, and the node does not allow that. | The daemon log has the reason (`mount skipped`, field `detail`). Correct the mount, or allow such targets on the node ([Mounts](mounts-and-macvlan.md#mounts-among-the-files-of-a-server)). |
| `file_operation_timeout` when a server starts | The server has a mount below `/home/container`, and other work kept writing to its files for more than 10 seconds. | Start the server again when the upload or the other file operation is done. |
| `[halvo] start failed: the image of this server could not be checked for its mounts` | The server has mounts, and Docker could not show the daemon where their targets are in the image. | The daemon log has the reason (`image lookup failed`). Check that Docker answers (`docker info`) and that the image is on the node, then start the server again. |
| `daemon_timezone_unknown` when a server starts | The host has no time zone data for the time zone of this server. | Correct the name (`Europe/Berlin`), or install `tzdata` on the node ([Time zone of servers](configuration.md#time-zone-of-servers)). |
| A server is killed at its memory limit although `oom_killer` is `false` | The value is stored and has no effect: every node runs cgroup v2, where the kernel's OOM killer cannot be switched off for a container. The kill counts as a crash. | Raise the memory limit of the server, or lower the memory that the game uses. |
| `mount_shares_filesystem` | A writable mount lies on the same filesystem as the servers, backups or state directory. | Move the mount root to its own filesystem ([Mounts](mounts-and-macvlan.md#turning-mounts-on-for-a-node)). |
| `pull_target_forbidden` | A pull from a URL was refused: not `https://`, or an address that this node does not allow, also after a redirect. | Use a public `https://` URL, or allow the private target for the node ([Nodes](nodes.md#a-mirror-in-your-own-network)). |
| `pull_disabled` | Pulls are off (`files.pull_enabled` or the node's `--no-remote-download`). On a node that allows private addresses or `http://` for downloads: it could not read its Docker networks or the address of the panel. | Turn them on if you want them. Otherwise check that Docker runs and that the node resolves the name of the panel. |
| `network_unavailable` | The Docker network `halvo` or its firewall table is not as it must be, so the node starts no server. | Usually nothing: `halvod` checks every 10 seconds and repairs what it can. If the error stays, `sudo halvod doctor` (check `bridge_network`) and `journalctl -u halvod.service` name the reason. If the subnets of the network are in use, for example by a VPN, set others ([Nodes](nodes.md#subnets-of-the-server-network)). |
| `halvod doctor` warns about `bridge_mtu` (no error code) | The MTU in the settings of the node is not in force yet, because servers use the network. They run and start as before. | Nothing: `halvod` recreates the network by itself as soon as no server on the node uses it. To have it sooner, stop all servers of the node at a quiet time and start them again after 10 seconds ([Nodes](nodes.md#mtu-of-the-server-network)). If the check says that `halvod` could not change it, remove the cause that it names. |
| `remote_settings_disabled` | The field is managed on the node: it runs with `--no-remote-settings`, or a flag of `halvod` sets this field. | Change it in `halvod.env`, or remove the flag. |

### Node data directory permissions

If the node stays offline after installation, run `sudo halvod doctor` and inspect `journalctl -u halvod.service`. The `quota_directories` check in both the full and quick doctor reads the servers and backups roots without writing a quota probe. A pre-existing `0755 root:root` servers directory fails this check and daemon startup. Doctor exits 2 for failures; exit 1 denotes warnings.

Halvod creates missing data directories with mode `0700`. It never chmods or chowns an existing directory, including one created by an earlier Halvo run: the configured path may be an operator's shared directory or a mounted volume. Choose a dedicated Halvo directory and verify the path before changing its permissions. Repair only the directory named in the error; do not apply recursive ownership changes to server files.

For the default servers root:

```sh
sudo stat -c '%a %u:%g %n' -- /var/lib/halvod/servers
sudo chown 0 -- /var/lib/halvod/servers
sudo chmod 0700 -- /var/lib/halvod/servers
sudo halvod doctor
sudo systemctl restart halvod.service
```

Use the path from the error for a custom `--servers-dir` or backups root. Re-run `node.sh` after resolving failures. The installer waits up to 120 seconds for the active daemon's API listener and then runs the doctor, also after a timeout. It stops on any failed doctor check, including failures outside `quota_directories`; advisory warnings remain non-fatal. `halvod is running` at the end means that the daemon is ready and that no check failed; the panel's node page confirms the connection to the panel. If the wait times out, inspect the journal and the configured listen address; a successful `systemctl restart` alone does not mean initialization finished.

### Data directory behind a symlink

If `halvod` does not start and the journal says `unsafe directories`, the message names the setting, the link and the reason. `sudo halvod doctor` shows the same in the check `directories`, with the command that fixes it where there is one. The rules are in [Directories behind a symlink](configuration.md#directories-behind-a-symlink).

| Message | What to do |
|---|---|
| `is owned by another user than root` | `sudo chown -h root LINK`, after you checked where it leads. |
| `is in a directory that other users can write to` | Put the link into a directory of root, or take the write permission away: `sudo chmod go-w DIR`. |
| `another user could exchange`, `other users could exchange` | A directory above the real one is not only root's. Run the `chmod` from the message, or move the data below directories of root. |
| `is or overlaps a refused directory`, `would be inside` | Servers could reach a directory of the daemon. Move the directory or the `--mount-root` the message names. If the paths look separate, `findmnt` shows the bind mount that joins them. |
| `which does not exist` | Mount the disk or correct the link. If the directory exists, a drop-in of `halvod.service` hides it from the service. |
| `it is read-only` | Mount the disk writable. If a drop-in of `halvod.service` makes it read-only, add `ReadWritePaths=` with the real directory. |
| `was replaced during the start` | Something changed the directory while `halvod` started. Restart `halvod.service`. |

### No Let's Encrypt certificate on a node

`sudo halvod doctor` shows the last order of a node that uses `http-01` in the check `acme_http01`. It is a warning while the node still has a valid certificate, and a failure when it has none.

- **The address is in use by another program.** Something else uses port 80, often a web server. Find it with `sudo ss -ltnp 'sport = :80'`. Stop it, or let it forward the path to `halvod` ([Let's Encrypt on another port than 443](tls-and-domains.md#lets-encrypt-on-another-port-than-443)).
- **The order failed.** `http://NAME/` must reach the node from the internet on port 80: check the DNS record, the firewall and a router in between. The journal (`journalctl -u halvod.service`) has the answer of Let's Encrypt. After a failed order the next one waits, and a restart does not shorten that.

## Backups

| Code | Meaning | What to do |
|---|---|---|
| `backup_target_unavailable` | The node cannot reach the backup target or gateway. | Check the gateway services and TLS ([Backups](backups.md#backup-targets)). |
| `backup_storage_limit`, `backup_limit_reached` | The target's budget or the server's backup limit is used up. | Delete old backups or raise the limit. |
| `backup_busy`, `backup_locked` | Another backup or restore of this server runs, or the backup is locked against deletion. | Wait, or unlock it first. |

A restore that succeeded but skipped absolute symlinks is not an error; see [restore drills](backups.md#drill-1-restore-in-the-panel).

## Console or files stay blank in the browser

The panel shows **Your browser does not trust this node yet** (**Ihr Browser vertraut diesem Knoten noch nicht**) when the browser cannot reach a node over TLS. With the default self-signed data-path certificate, the user opens the node's address once in a new tab, accepts the certificate and selects **Try again** (**Erneut versuchen**); see [One-time browser trust](tls-and-domains.md#one-time-browser-trust). If the certificate is already accepted, the cause is the node itself: check that `halvod` runs (`sudo halvod doctor`), that the data-path port (`8443` by default) is open in the firewall, and that the node's public URL in the panel names the host and port the browser can reach. A node with a trusted certificate (Let's Encrypt or your own files) needs no browser step.

**Safari: the console works, the files do not.** In current Safari, accepting the node's certificate in a tab makes the console work, but the file manager keeps showing the hint. Safari does not apply the exception to file requests, which run without cookies on their own connection. Trust the node's certificate in the macOS keychain (Keychain Access, **Always Trust**, or `security add-trusted-cert`), after you compare its fingerprint; see [Safari: trust the node certificate in the keychain](tls-and-domains.md#safari-trust-the-node-certificate-in-the-keychain). A domain with Let's Encrypt for the node removes the step.

## Accounts and access

| Code | Meaning | What to do |
|---|---|---|
| `mfa_required` | The user falls under `auth.mfa_required` and has no second factor, or tried to remove the last one. | Enroll a factor. An admin locked out of their factors: `halvo auth recover USERNAME` prints a one-time recovery link, `halvo user disable-mfa EMAIL` removes the factors. |
| `sudo_required`, `root_session_required` | The action needs a fresh password confirmation, or a human root session. | Confirm in the dialog; API keys cannot do these actions. |
| `setting_locked` | The setting is set in `halvo.env` or the environment and therefore read-only. | Change or remove the variable ([Configuration](configuration.md#instance-settings-from-the-environment)). |
| `rate_limited`, `mfa_locked` | Too many requests or second-factor attempts. | Wait. If all users behind a proxy are limited together, set [trusted proxies](security.md#trusted-proxies). |
| `cross_origin_rejected` | A browser request came from another origin. | Open the panel through its own URL; a reverse proxy must keep the `Host` and `Origin` headers. For your own page that uses a node, see [additional browser addresses](nodes.md#behind-a-reverse-proxy). |
| `bad_request` from a node behind a proxy | A trusted proxy sent forwarding headers that name no client. | Look for `invalid forwarding headers` in the log of `halvod` and correct the headers of that proxy ([Behind a reverse proxy](nodes.md#behind-a-reverse-proxy)). |
