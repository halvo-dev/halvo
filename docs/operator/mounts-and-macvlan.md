# Mounts and macvlan

Both features give containers more of the host than the default sandbox, so both are **off until the node operator turns them on in `halvod`**; the panel alone cannot enable them (threat T-P04). Read the S-15 notes before you do.

S-15 is the rule that containers reach neither the host ports of the daemon or panel nor link-local metadata addresses (`169.254.169.254` and friends), while other outgoing traffic stays open (game servers and plugins need the internet).

## The default: the Halvo bridge

Every server starts on the Docker bridge network `halvo` (`halvo0`, IPv4 `172.29.0.0/16` and IPv6 `fd48:616c:766f::/64` by default; `--bridge-ipv4-subnet`, `--bridge-ipv6-subnet`). The daemon enforces S-15 in its own nftables table `inet halvo`: traffic from `halvo0` to the host is dropped (every host port, the daemon and panel included), and forwarding to link-local, metadata and the panel's non-public addresses is dropped. It verifies the table after every change and every 10 seconds; a deviation quarantines the containers.

- Do not flush the nftables ruleset or let another firewall manager delete the `inet halvo` table; the affected servers stop until the daemon has restored and verified it.
- Containers on the bridge reach each other (for example Velocity and its backend servers) and the internet. There is no host port publishing beyond the servers' ports.
- An existing Docker network named `halvo` with other settings is reported and the daemon fails closed instead of changing it.

## Admin mounts

A mount makes a host directory visible in a server at a path of its container, usually below `/mnt/` (SPEC-0011, SPEC-0017). Admins define mounts under **Infrastructure → Mounts** with **New mount** (**Neuer Mount**): source, target, read-only, and whether **Users may switch it on** (**Benutzer dürfen ihn einschalten**). They attach mounts to a server in the **Mounts** section of the server's admin page; users switch on user-mountable mounts that fit their server's node and egg on the server's **Mounts** tab. Changes apply at the next start.

### Turning mounts on for a node

Give `halvod` one or more allowed roots and restart it:

```sh
# /etc/halvo/halvod.env
HALVOD_MOUNT_ROOT=/srv/halvo/mounts
```

`--mount-root` is repeatable (comma-separated in the env file); without it the node offers no mounts. The daemon validates every mount itself at every start; the panel cannot override these rules:

- The source resolves **beneath** a mount root with no symlink and no `..` anywhere on the way.
- Every directory from the root to the source is owned by root or a UID you list with `--mount-owner-uid`, and is not writable by the container's IDs (mode and POSIX ACL are checked). With userns-remap, prepare the ownership for the remapped IDs.
- Roots that are or contain `/`, `/etc`, `/root`, `/boot`, `/usr`, `/var/lib/docker` (and Docker's data root), the daemon's state, servers, backups and install-log directories, the panel's `/var/lib/halvo`, or the TLS key directories are refused at start. Sources under `/proc`, `/sys`, `/dev`, `/run` or the Docker socket are never mounted.
- A **writable** mount whose root is on the same filesystem as `--servers-dir`, `--backups-dir` or `--state-dir` is refused (`mount_shares_filesystem`). Put writable mounts on their own filesystem and size it yourself: what a server writes there is outside its disk quota (S-06 residual, threat T-C05).
- Mounts are `nosuid` and `nodev`; writable mounts are also `noexec`; read-only mounts are read-only in the kernel.

A mount that fails a rule is skipped and the server starts without it. The console names it, for example `[halvo] mount /mnt/maps skipped: mount_invalid`, the start reports it in `skipped_mounts`, and the daemon log has the reason (`mount skipped`, field `detail`). In the panel, the server's **Mounts** page shows the mount with a note and the reason until a start has all mounts. A node with NodeLink v1.13 or newer reports this for every start, an older one only for starts that the panel ordered.

`halvod` must run in the host's mount namespace so Docker sees its staging mounts (`/run/halvo/mounts`, `--mount-staging-dir`). The packaged unit does; do not add `PrivateMounts=`, `ProtectSystem=` or `ReadWritePaths=` to it. `halvod doctor` checks this (`mount_namespace`, failed when mount roots are configured).

### Where a mount may appear

The target is an absolute path without empty, `.` or `..` parts, without a slash at the end and without control characters. The daemon refuses these targets itself, whatever the panel sends:

- `/`, `/etc`, `/home` and `/home/container`;
- `/proc`, `/sys`, `/dev`, `/tmp` and every path below them;
- `/etc/passwd`, `/etc/group`, `/etc/machine-id`, `/etc/hosts`, `/etc/hostname` and `/etc/resolv.conf`;
- a target that is the same as the target of another mount of the server, or lies above or below it.

These rules hold for the place where the mount ends up. An image can have a symlink on the way to a target, for example `/data` that leads to `/home/container`; a mount at `/data/maps` then ends up in `/home/container/maps`. Before every start with mounts the daemon looks the targets up in the image, without running anything from it, and applies the rules to the resulting path:

- A mount that ends up at one of the paths above, or in the same place as another mount, is skipped with `mount_invalid`. So is a target that leads nowhere usable: symlinks in a circle, more than 40 of them, or a file on the way.
- If a symlink of the image leads one of the paths above into the directory of a mount, for example `/etc/machine-id` to `/maps/id`, the mount at `/maps` is skipped with `mount_invalid`: Halvo's own file would appear in your directory.
- A mount that ends up below `/home/container` needs the consent of the node like any other, whatever its target looks like.
- If the image cannot be looked at, for example because Docker does not answer within 15 seconds, the start fails, usually with `runtime_failed`, and the console says that the image could not be checked. The server does not start without its mounts in this case.

The daemon log names the path when it differs from the target (`the image leads a mount target to another path`). For the lookup the daemon creates a container named `halvo-<server>-look-<command>`, which never starts, and removes it at once.

A target below `/home/container` needs the consent of the node, see the next section. Every other path is possible. A mount hides what the image has at that path, so a target such as `/usr` can keep the server from starting.

### Mounts among the files of a server

A target below `/home/container`, for example `/home/container/maps`, puts the mount among the server's own files. A node allows that only with this line, and otherwise skips the mount with `mount_not_allowed`:

```sh
# /etc/halvo/halvod.env
HALVOD_ALLOW_DATA_MOUNT_TARGETS=true
```

The panel knows whether a node allows it and cannot change it. Everything below `/home/container` belongs to the users of the server, so this setting gives up some of what holds for the other targets:

- **The users can take the mount away.** Halvo creates the missing directory at the start, owned by the user of the server. Whoever may delete files can delete it in the file manager or over SFTP, also while the server runs: the running server then loses the mount until its next start. A renamed directory takes the mount along. The files of the mount itself stay in both cases.
- **A mount can be kept from appearing.** If a symlink or a file among the server's files is at the target or on the way to it, the mount is skipped with `mount_invalid`. Halvo never follows such a link and never replaces the file. Only the symlinks of the image are followed, as described above.
- **The files exist only inside the container.** The file manager, SFTP and backups see the directory below the mount, which is normally empty. If it has files, the server does not see them while the mount is there. Back up the source yourself.
- **The disk limit of the server does not count them**, as with every writable mount.
- **Other changes to the files wait during a start.** From the last check of the directory until the container runs, the file manager, SFTP and backups cannot write to this server, usually for less than a second. If Docker does not answer the start, this lasts until the daemon has found out what became of the container, one minute at most. A start in turn waits up to 10 seconds for a running write. If that is not enough, it fails with `file_operation_timeout`; while a restore or a transfer has locked the files, it fails at once with `server_busy`. In both cases the server does not start without its mount.

### S-15 notes for mounts

- The network rules do not apply to files. A Unix socket inside a mounted directory gives the container a path to whatever listens on it, even a service S-15 blocks on the network. Never mount a directory that holds sockets of host services (databases, Docker, the panel), and do not create sockets in mount roots later.
- Mounting the same writable directory into servers of different owners lets them exchange data and tamper with each other's files. Share writable mounts only between servers of one owner; share read-only mounts for common data (maps, mod packs).

## Macvlan network mode

A macvlan server gets its own address on a physical network instead of a bridge address (SPEC-0013), for game servers that need a dedicated IP.

### Turning macvlan on

It needs both sides:

1. **Node:** start `halvod` with the parent interface: `HALVOD_MACVLAN_PARENT=eth1` in `/etc/halvo/halvod.env`, then restart `halvod`. Without it the node never creates a macvlan network, whatever the panel sends.
2. **Panel:** on the node's page, in the section **Macvlan network** (**Macvlan-Netzwerk**), configure the pool: subnet, gateway, address range (IPv4, optional IPv6), then **Set up the pool** (**Pool einrichten**). Then set a server's **Network mode** (**Netzwerkmodus**) to macvlan in the **Startup** section of the server's admin page (admins only).

The daemon owns one Docker network `halvo-macvlan` (`macvlan_mode=private`, no traffic between macvlan containers on the same parent) and fails closed if a different network of that name exists. A macvlan server's primary port (allocation) is an address from the pool; its ports are the egg's ports on that address, with no host port publishing. Forcing an outgoing IP is refused for macvlan servers (422), installer containers stay on the bridge, and a transfer needs a macvlan pool on the target node or a switch back to `bridge`.

### How S-15 holds on macvlan

The server runs inside a network namespace held by a small sandbox container (`halvo-net-<server>`). Before the server starts, the daemon installs and verifies a guard table there (`inet halvo_guard`) that drops traffic to every address of the host, to the panel's non-public addresses, to `169.254.0.0/16` (including `169.254.169.254`), to `fd00:ec2::254`, and to IPv6 link-local except neighbor and router discovery with the gateway. The server container has no capability to change it. The daemon re-verifies the table every 10 seconds; a deviation, a missing sandbox or a host address change stops (quarantines) the server with `network_guard_failed` until the table is verified again. At layer 2 the kernel never delivers frames between macvlan children and their parent interface, so the host itself is not reachable that way either.

### S-15 notes for macvlan

- S-15 protects the node, the panel and the metadata service, **not the rest of the network**. A macvlan server sits directly on the parent interface's network and can reach every other host there. Use a network segment meant for game servers, never a management or storage network, and let that network's firewall protect its other hosts.
- The addresses in the pool must be routable to that segment and unused by DHCP or other hosts.
- Inbound traffic to a macvlan server bypasses the node's host firewall: filter it on the network, not with `ufw` on the node.
