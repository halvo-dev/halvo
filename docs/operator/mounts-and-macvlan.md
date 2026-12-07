# Mounts and macvlan

Both features give containers more of the host than the default sandbox, so both are **off until the node operator turns them on in `halvod`**; the panel alone cannot enable them (threat T-P04). Read the S-15 notes before you do.

S-15 is the rule that containers reach neither the host ports of the daemon or panel nor link-local metadata addresses (`169.254.169.254` and friends), while other outgoing traffic stays open (game servers and plugins need the internet).

## The default: the Halvo bridge

Every server starts on the Docker bridge network `halvo` (`halvo0`, IPv4 `172.29.0.0/16` and IPv6 `fd48:616c:766f::/64` by default; `--bridge-ipv4-subnet`, `--bridge-ipv6-subnet`). The daemon enforces S-15 in its own nftables table `inet halvo`: traffic from `halvo0` to the host is dropped (every host port, the daemon and panel included), and forwarding to link-local, metadata and the panel's non-public addresses is dropped. It verifies the table after every change and every 10 seconds; a deviation quarantines the containers.

- Do not flush the nftables ruleset or let another firewall manager delete the `inet halvo` table; the affected servers stop until the daemon has restored and verified it.
- Containers on the bridge reach each other (for example Velocity and its backend servers) and the internet. There is no host port publishing beyond the servers' ports.
- An existing Docker network named `halvo` with other settings is reported and the daemon fails closed instead of changing it.

## Admin mounts

A mount makes a host directory visible in a server at a path below `/mnt/` (SPEC-0011). Admins define mounts under **Infrastructure → Mounts** with **New mount** (**Neuer Mount**): source, target, read-only, and whether **Users may switch it on** (**Benutzer dürfen ihn einschalten**). They attach mounts to a server in the **Mounts** section of the server's admin page; users switch on user-mountable mounts that fit their server's node and egg on the server's **Mounts** tab. Changes apply at the next start.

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

A mount that fails a rule is skipped, the server starts without it, and the start reports `skipped_mounts`.

`halvod` must run in the host's mount namespace so Docker sees its staging mounts (`/run/halvo/mounts`, `--mount-staging-dir`). The packaged unit does; do not add `PrivateMounts=`, `ProtectSystem=` or `ReadWritePaths=` to it. `halvod doctor` checks this (`mount_namespace`, failed when mount roots are configured).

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
