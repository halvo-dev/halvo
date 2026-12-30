# Doctor output reference

`halvo doctor` checks the panel host, `halvod doctor` a node. Both print one line per check and exit with **0** (all ok), **1** (warnings) or **2** (a failure, or a usage error). `--json` prints the same as JSON for a support request. Neither prints a token, JWT or password: the output is redacted.

## halvo doctor

```sh
sudo halvo doctor [--json]
```

(Compose: `docker compose exec panel /usr/bin/halvo doctor`.) Text output is `STATUS  CHECK  DETAIL` per line and a final `overall:` line. A status is `ok`, `unknown`, `warning` or `failed`; the overall status is the worst one. Run it as root: some state files are root-only (`channel_index` reports `unknown` otherwise).

| Check | ok | warning | failed / unknown | What to do |
|---|---|---|---|---|
| `service` | `halvo.service is active` | – | failed: the unit's state; unknown: no systemd | `journalctl -u halvo.service` |
| `database` | `PostgreSQL <version>` | older than PostgreSQL 17 | failed: unreachable | check PostgreSQL and the database URL credential; when the version is too old, upgrade PostgreSQL |
| `migrations` | `schema <n>` | – | failed: `schema <n>, binary <m>: run halvo migrate`, or the schema is newer than the binary (`schema_too_new`) | run `halvo migrate`; for `schema_too_new` see [Updates](updates.md#rollback) |
| `database_logins` | separate owner and runtime logins | single-login mode (the runtime login owns the schema) | unknown: roles unreadable | install with the two logins of the installer ([Configuration](configuration.md#secret-files)) |
| `disk` | the data directory's free share | below 10 % or 2 GiB free | failed: below 2 % or 256 MiB free | free space below `/var/lib/halvo` |
| `certificate` | kind (`file`, `acme`, `self-signed`) and expiry | expires within 14 days; self-signed ("browsers warn until a domain with ACME is configured"); no certificate found | failed: expired, not PEM, unparsable | [TLS and domains](tls-and-domains.md) |
| `self_signed` | (only with a self-signed certificate) each certificate with its names, SHA-256 fingerprint and expiry; several are normal after a change of the public URL | one has expired or expires within 14 days | unknown: the directory cannot be read | [TLS and domains](tls-and-domains.md) |
| `acme` | no domain configured, or the domain's certificate | – | failed: no ACME certificate for the domain yet | DNS and ports 80/443 for the domain |
| `smtp` | delivery works | no SMTP server configured, or deliveries failing or paused (with the last error) | unknown: status unreadable | **Settings → Mail** in the panel |
| `update` | no update has run, a run's state | a run `rolled_back` (the previous version is running), or `rollback_failed` marked resolved | failed: `rollback_failed` with the manual steps | [Updates](updates.md#rollback) |
| `maintenance` | `off` | maintenance mode is on (an update is running) | unknown: marker unreadable | wait for the update, or see `update` |
| `release_keys` | the built-in key IDs | no built-in release key: updates are unavailable (`release_keys_missing`) | – | use an official release build |
| `channel_index` | issue date per channel, or none accepted yet | older than 30 days ("update information outdated") | unknown: not root, or state unreadable | check `update.base_url` and the panel's outbound HTTPS |
| `node <name>: <check>` | one line per check a node reported (see below) | the node's warning | the node's failure; `doctor` unknown: no result reported yet | run `halvod doctor` on that node |

## halvod doctor

```sh
sudo halvod doctor [--json] [--probe]
sudo halvod doctor --quick
```

It uses the same flags and `halvod.env` as `halvod run`. Without `--probe` it writes nothing: the quota mode comes from the mount options and is reported as "not probed". With `--probe` it runs the quota enforcement probe (it writes a probe directory below the servers directory). `halvod run` computes the main checks at every start and reports them to the panel. Text output is `CHECK  STATUS (DETAIL)` per line, and a `fix:` line under every check that is not ok.

| Check | ok | warning | failed |
|---|---|---|---|
| `disk_quota` | `project_quota` | `project_quota_without_userns` (fix: enable userns-remap) or `measured` (fix: an XFS volume with `prjquota` at the servers directory, or ext4 with `project,quota`) | the probe could not run (servers directory not writable for root), or the probe project ID is in use (fix: another `--project-id-range`) |
| `memory` | node RAM ≥ 2048 MiB | – | less, or unknown |
| `docker_data_root` | `/var/lib/docker` and the directories with images and container layers on filesystems of their own | one of them is on the same filesystem as `/`; the detail and the fix name it. With the containerd image store that can be the directory of containerd, even if `/var/lib/docker` has its own filesystem. Also if the filesystem of one of them cannot be read (fix: `halvod doctor` as root on the host of Docker), or if it is not certain where the images are, see `image_storage` | Docker unreachable |
| `docker_mode` | (not in the Docker image, which refuses a rootless Docker) Docker runs as root, with or without userns-remap; or it is rootless, the node is set up for that and all [conditions](rootless.md#conditions) hold | – | `halvod` does not start. Docker is rootless and the node is not set up for it, so Halvo's firewall would have no effect (fix: a Docker that runs as root; remove `DOCKER_HOST` and `HALVOD_DOCKER_HOST` from the settings of `halvod.service`). The other way round: the node is set up for a rootless Docker and this one runs as root (fix: the socket of the rootless Docker in `HALVOD_DOCKER_HOST`). The rootless Docker does not meet a condition, which the detail names. Also if Docker does not say which one it is |
| `client_addresses` | (only with a [rootless Docker](rootless.md)) servers see the addresses of the players | servers see one address for all players, so a ban by address hits everybody; or it is not known (fix: RootlessKit 3.0 or newer from `docker-ce-rootless-extras`, and `"userland-proxy": false`; restart the rootless Docker) | – |
| `image_storage` | names the directories whose free space decides about image pulls: Docker's data-root, or the root of containerd (usually `/var/lib/containerd`) with the containerd image store. If the snapshotter has a filesystem of its own, as with zfs and btrfs, it names both, and each needs room for the whole image | Docker does not say where its images are, or it is not certain: `halvod` connects to the containerd socket that Docker uses and takes the directories that the process behind it has open. That needs root on the host of Docker. Without them it goes by `root` in `/etc/containerd/config.toml`, which can be wrong, and the detail says which directory it checks and why it is in doubt (fix: `halvod doctor` as root on the host of Docker while Docker runs; if the warning stays, see whether Docker's images are on the filesystem in the detail. If not, set `root` in that file to the directory in which containerd keeps its data: the warning stays, but the right filesystem is checked). The log of `halvod` has the same doubt once. Not shown while Docker is unreachable | – |
| `installer_scratch` | the kernel limits what a package-mode installer writes outside the server's directory (`--installer-scratch`), or not known before the first start of `halvod` | only `halvod` enforces the limit, see [below](#limit-of-package-mode-installers) (fix: Docker's data-root on XFS mounted with `pquota`, the `overlay2` storage driver, not the containerd image store, and userns-remap) | – |
| `userland_proxy` | disabled | enabled or unknown (fix: `"userland-proxy": false` in `/etc/docker/daemon.json`, or in the file that the fix names for a [rootless Docker](rootless.md); restart Docker) | – |
| `transparent_huge_pages` | `madvise` | `always`, `never` or unknown (fix: `echo madvise \| sudo tee /sys/kernel/mm/transparent_hugepage/enabled`, persist it in the boot configuration; the fix line `halvod doctor` prints uses `>`, which needs a root shell) | – |
| `cgroup` | `cpu`, `cpuset`, `memory` and `cpu.max.burst` available | `burst_unsupported` (kernel older than 5.14; servers start without burst) | a cgroup v2 controller missing |
| `legacy_volumes` | no old loop volumes, or all migrated | a migration is running or waiting for the server's start | a migration failed (with the reason, for example raise the disk limit) |
| `container_access` | (only shown on a problem) | `container_access_protected` or `network_unavailable` (fix: correct the database host access settings and resend the node settings) | – |
| `bridge_mtu` | (only shown on a difference) | the Docker network `halvo` has another MTU than the node settings; servers run and start as before (fix: none, `halvod` recreates the network as soon as no server uses it; a network that `halvod` did not create has to be removed by hand; if the network cannot get the MTU, the check names the reason, for example a VPN route over its subnets) ([Nodes](nodes.md#mtu-of-the-server-network)) | – |
| `bridge_network` | (only shown on a problem) | – | the Docker network `halvo` is missing or has other settings than it must have, so no server on the node starts; the check names the reason (fix: remove that cause, for example a VPN route over the subnets of the network, or set another subnet and restart `halvod`; `halvod` checks again every 10 seconds) |
| `bridge_subnet` | (only shown if a default subnet was in use when `halvod` created the Docker network `halvo`) the range that it took instead, and the setting for another one ([Nodes](nodes.md#subnets-of-the-server-network)) | – | – |
| `deployment` | (only in [the Docker image](docker-daemon.md)) the container has the network, the cgroups and the Docker of the host | – | the container lacks an option or a directory of the recipe, which the detail names; `halvod` does not start in it (fix: create the container again with the options of [the recipe](docker-daemon.md#the-checks-at-the-start)). On a host the check only appears if `halvod` takes the host for a container |
| `host_network` | off, or allowed with two lists: the abstract Unix sockets that a server in [host mode](mounts-and-macvlan.md#s-15-notes-for-host-mode) can reach, and the ports with a listener on every address | allowed, and the sockets of the node cannot be read (fix: run `halvod doctor` as root) | – |
| `mount_namespace` | the host's mount namespace | `halvod` runs in a private mount namespace, mounts unused (fix: remove `PrivateMounts=`, `ProtectSystem=`, `ReadWritePaths=` from the unit) | the same with mount roots configured |
| `firewall` | no active `ufw` or `firewalld`, or it allows the data-path and SFTP ports (`HALVOD_LISTEN`, `HALVOD_SFTP_LISTEN`; loopback listeners are skipped) | the active `ufw` or `firewalld` does not allow one of them, or its rules could not be read (run as root); the fix line is the exact `ufw allow` or `firewall-cmd` command. The node page shows the same check under **Checks**, with the allow commands on a warning ([ufw and firewalld](security.md#ufw-and-firewalld)) | – |
| `acme_http01` | (only on a node that uses `http-01`) the domain and the address that answers it, open only during an order | the last order failed or was not started, for example because port 80 is in use; the current certificate stays until the date shown | the same, and the node has no valid certificate ([No Let's Encrypt certificate on a node](troubleshooting.md#no-lets-encrypt-certificate-on-a-node)) |
| `directories` | state, servers and related directories root-owned, not writable by others; for one behind a symlink, the configured and the real path | the backups directory is group-writable, the install-log or update directory is unsafe but not behind a symlink, or a bind mount makes two directories overlap where servers write (fix: as named) | a directory is group- or world-writable or not root-owned (fix: `chown root`, `chmod go-w`); `halvod` refuses a symlink, or a setting in a drop-in of `halvod.service` keeps the service from the real directory ([Directories behind a symlink](configuration.md#directories-behind-a-symlink)) |
| `quota_directories` | the servers and backups directories are owned by root and not writable by others | – | one of them is not, and `halvod` does not start (fix: as named, then restart `halvod.service`) ([Troubleshooting](troubleshooting.md#node-data-directory-permissions)) |
| `docker_userns_remap` | (only shown on a problem) | – | userns-remap is off although Halvo set up this Docker with it, or it cannot be checked (fix: `"userns-remap": "default"` in `/etc/docker/daemon.json`, restart Docker) |
| `deployment` | (only when `halvod` runs as a container) the container has the network, the cgroups and the Docker of the host | – | it does not, and `halvod` does not start in it ([The daemon as a container](docker-daemon.md)) |
| `connection_limits` | the running daemon's open-file limit and the HTTP and SFTP connection caps it allows | `RLIMIT_NOFILE` unreadable (fix: check `LimitNOFILE=`) | – |
| `timezone` | the zone and its source | the zone could not be determined; UTC is used (fix: `--timezone`/`HALVOD_TIMEZONE`, for example `Europe/Berlin`) | – |
| `remote_settings` | enabled, or disabled with the locked fields | disabled and the panel's values for these fields were not applied (fix: change them locally or remove `--no-remote-settings`) | – |
| `io_weight` | supported (`bfq` or iocost on the data disk) | not supported: per-server IO weight is ignored (fix: the `bfq` scheduler or iocost for the data disk) | – |
| `orphan_containers` | none | containers with Halvo labels that belong to no server of this node; Halvo never touches them (fix: inspect, then `docker rm` if not needed) | – |
| `container_cgroups` | (only with a reachable Docker) the cgroup of every running container belongs to root | this is not so for some running containers, or it cannot be checked (fix: restart `halvod.service`, which corrects it without restarting a server; if the warning stays, restart the servers) | – |

`halvod doctor --quick` runs only what a freshly updated daemon must pass before the updater keeps it ([Updates](updates.md#node-updates)): `enrollment` (the node identity loads; fix: re-enroll with a new token), `docker` (a supported Docker, 29.4.3 or newer, answers; threat T-C02, CVE-2026-31431), `docker_mode`, `cgroup`, `quota_directories`, and `directories` if a directory or a symlink to one would stop the start. A failed quick check makes the updater roll back; warnings do not.

The panel's node page shows the reported checks, and `halvo doctor` repeats them per node.

### Limit of package-mode installers

An egg whose installer has a writable root filesystem can write to Docker's storage, which all servers of the node share. `halvod` reserves `--installer-scratch` there before it starts such an installer, and refuses the install if the space or 5 % of the inodes are not free. It stops the installer when it

- wrote more than that (measured every 5 seconds, except for the files under [What remains](#what-remains)), or
- left less free space than `--disk-reserve`, or less than 5 % of the inodes (checked every 250 milliseconds).

The kernel limit makes writes fail at the limit instead. It covers the container's layer, not the container's `/etc/hosts`, `/etc/hostname` and `/etc/resolv.conf`, which Docker keeps outside of it, so `halvod` watches the installer in both cases. Without userns-remap the installer could leave the kernel limit, so `halvod` does not count on it there.

Every file and directory takes an inode, even an empty one, so each one counts at least the space per inode of that filesystem: 16 KiB on ext4 with default settings, between 512 bytes and 64 KiB elsewhere. With the containerd image store Docker measures instead, and does not count empty files.

#### What remains

- Without the kernel limit, `halvod` does not see what an installer writes to a file that it has deleted and keeps open, and with the containerd image store it does not see how many empty files there are. Only `--disk-reserve` and the 5 % of the inodes end that, and then `halvod` stops **every** package-mode installer that runs on the node, including the ones of other servers. Those installs fail and have to be repeated.

  The kernel limit covers deleted files. A node with tenants who do not trust each other needs it: Docker's data-root on XFS mounted with `pquota`, and userns-remap.
- An installer can take all free space at once. The disk then stays full until `halvod` has noticed it and Docker has stopped and removed the installer, usually a second or two.
- An installer keeps running while `halvod` is stopped, and nobody watches it until then. `halvod` checks it as soon as it runs again. With the kernel limit, only the three files are without a limit in this time.
