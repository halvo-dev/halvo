# Mounts and macvlan

These features give containers more of the host than the default sandbox, so all of them are **off until the node operator turns them on in `halvod`**; the panel alone cannot enable them (threat T-P04). Read the S-15 notes before you do. The page also describes the two other network modes that a node can allow: [host](#host-network-mode) and [custom networks](#custom-networks).

S-15 is the rule that containers reach neither the host ports of the daemon or panel nor link-local metadata addresses (`169.254.169.254` and friends), while other outgoing traffic stays open (game servers and plugins need the internet).

## The default: the Halvo bridge

Every server starts on the Docker bridge network `halvo` (`halvo0`, IPv4 `172.29.0.0/16` and IPv6 `fd48:616c:766f::/64` by default, or [another range](nodes.md#subnets-of-the-server-network) if one of these was in use on a new node; `--bridge-ipv4-subnet`, `--bridge-ipv6-subnet`). The daemon enforces S-15 in its own nftables table `inet halvo`: traffic from `halvo0` to the host is dropped (every host port, the daemon and panel included), and forwarding to link-local, metadata and the panel's non-public addresses is dropped. It verifies the table after every change and every 10 seconds; a deviation quarantines the containers.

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

A target below `/home/container` needs the consent of the node, see the next section. Every other path is possible, but a target outside `/mnt/` needs a daemon with protocol version 1.13. The form of the mount names the nodes that start their servers without it, and whether an update helps. A mount hides what the image has at that path, so a target such as `/usr` can keep the server from starting.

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

A node with a [rootless Docker](rootless.md#differences) has no macvlan, and its page says so instead of offering a pool. On every other node it needs both sides:

1. **Node:** start `halvod` with the parent interface: `HALVOD_MACVLAN_PARENT=eth1` in `/etc/halvo/halvod.env`, then restart `halvod`. Without it the node never creates a macvlan network, whatever the panel sends.
2. **Panel:** on the node's page, in the section **Macvlan network** (**Macvlan-Netzwerk**), configure the pool: subnet, gateway, address range (IPv4, optional IPv6), then **Set up the pool** (**Pool einrichten**). Then set a server's **Network mode** (**Netzwerkmodus**) to macvlan in the **Startup** section of the server's admin page (admins only).

The daemon owns one Docker network `halvo-macvlan` (`macvlan_mode=private`, no traffic between macvlan containers on the same parent) and fails closed if a different network of that name exists. A macvlan server's primary port (allocation) is an address from the pool; its ports are the egg's ports on that address, with no host port publishing. Forcing an outgoing IP is refused for macvlan servers (422), installer containers stay on the bridge, and a transfer needs a macvlan pool on the target node or a switch back to `bridge`.

### How S-15 holds on macvlan

The server runs inside a network namespace held by a small sandbox container (`halvo-net-<server>`). Before the server starts, the daemon installs and verifies a guard table there (`inet halvo_guard`) that drops traffic to every address of the host, to the panel's non-public addresses, to `169.254.0.0/16` (including `169.254.169.254`), to `fd00:ec2::254`, and to IPv6 link-local except neighbor and router discovery with the gateway. The server container has no capability to change it. The daemon re-verifies the table every 10 seconds; a deviation, a missing sandbox or a host address change stops (quarantines) the server with `network_guard_failed` until the table is verified again. At layer 2 the kernel never delivers frames between macvlan children and their parent interface, so the host itself is not reachable that way either.

### S-15 notes for macvlan

- S-15 protects the node, the panel and the metadata service, **not the rest of the network**. A macvlan server sits directly on the parent interface's network and can reach every other host there. Use a network segment meant for game servers, never a management or storage network, and let that network's firewall protect its other hosts.
- The addresses in the pool must be routable to that segment and unused by DHCP or other hosts.
- Inbound traffic to a macvlan server bypasses the node's host firewall: filter it on the network, not with `ufw` on the node.

## Host network mode

A server in host mode has no network of its own (SPEC-0017). It uses the addresses of the node directly, without the Halvo bridge and without published ports. Use it only for software that does not work on the bridge, and give such servers a node of their own if you can: the mode takes away one layer of isolation, and only the rules described below replace it.

### Turning host mode on

1. **Node:** set `HALVOD_ALLOW_HOST_NETWORK=true` in `/etc/halvo/halvod.env`, then restart `halvod`. The installer never sets it.
2. **Panel:** set the server's **Network mode** (**Netzwerkmodus**) to **Host** in the **Startup** section of the server's admin page (admins only). It applies at the next start.

The node refuses the start with `network_mode_unavailable` if one of these conditions is not met; the daemon log names it:

- The node allows the mode, as described above.
- The panel runs on another machine. A node next to its panel cannot offer the mode.
- Docker uses the `systemd` cgroup driver, its default on hosts with systemd. `docker info --format '{{.CgroupDriver}}'` shows it.
- The daemon knows a DNS server outside the node: one from the settings of the node, or one that the node itself asks. The local resolver of the node (`127.0.0.53`) is closed to servers.

If `ufw` or `firewalld` is active, allow the server's ports there. Its rules apply to a server in host mode. The ports of a server on the bridge are different: Docker opens them itself.

### How S-15 holds in host mode

Two nftables tables guard a server in host mode:

- `inet halvo_host_<server>` has the rules of this server. It matches the sockets in the systemd slice of the server, `halvo-host-<server>.slice`.
- `inet halvo_host` is there for all of them, for as long as the node allows the mode. It drops everything of a socket in such a slice unless the daemon runs that server with verified rules. This concerns a server that has stopped and left a socket with another one, a server whose rules failed, and a container that somebody starts with `docker start`.

| | Allowed | Dropped |
|---|---|---|
| **To the server** | TCP and UDP to its own ports (allocations); answers to the connections that it opened | everything else, also answers to a connection that somebody else opened, and packets from outside that carry an address of the node, of the panel or of a Docker bridge network as their source |
| **From the server** | the internet; the ports of the servers on this node, by the address of their allocation, but on a loopback address only its own; the database hosts and other addresses of the container access setting; answers on the connections to its own ports | every other port of the node, also on `127.0.0.1` and `::1`; `169.254.0.0/16` with the metadata address, `fd00:ec2::254` and other link-local addresses; broadcast and multicast; the panel on a non-public address; every Docker bridge network; every protocol but TCP, UDP and ICMP, except around the packets of a tunnel (see below); a source address that the node does not have |

The daemon loads both tables and reads them back before the container exists, so no program of the server ever runs without them. It checks them every 10 seconds. A deviation in the table of a server, or a change that the daemon cannot apply, stops this server with `network_guard_failed`; a deviation in `inet halvo_host` stops all servers in host mode. Such a server is cut off from the network before it is stopped. If that is not possible, it is killed at once.

A change of the allocations, of the container access or of Docker's networks reaches the tables of running servers within 10 seconds.

The rules leave the other traffic of the node alone, for example of a VPN, of a bridge or macvlan server or of a service of yours. There is one exception, for a server that sends from the address and port of a service of yours. Until the connection tracking of the node forgets that, the service gets no datagram and no new TCP connection from the remote address and port to which the server has sent. All other remote ends still reach it.

**Tunnels and VPNs.** A server can use a tunnel of the node like every other program, and the tunnel keeps working for the others. This holds for WireGuard, GRE, IPIP, 6in4, VXLAN, IPsec with and without UDP port 4500, and for every VPN whose program sends the packets itself, such as OpenVPN without data channel offload. The rules judge the packet inside the tunnel. The packet around it has to go where the server may send, so the other end cannot be on this node or in one of its Docker networks. Three details:

- If your firewall only lets answers in, open the UDP port of WireGuard, or port 4500 for IPsec. What a server sends through the tunnel does not count as a question to the firewall. Without the open port, WireGuard can take about 15 seconds when a server is the first to use it after a break; `PersistentKeepalive` prevents that, too.
- A server gets no answers on UDP port 4500, or on the port of a WireGuard interface up to 5 minutes after you removed the interface. An allocation on such a port works, also at once.
- **Do not allow the mode on a node that has an L2TP tunnel without a keepalive.** A server in host mode cannot use such a tunnel, and it can take the tunnel from everybody else: if it is the first to send through it after a pause of about two minutes, nobody on the node gets an answer through it any more. This lasts until nobody has used the tunnel for as long again, so a server that keeps sending decides how long. A keepalive of 20 seconds or less prevents it. Two other kinds send their packets in the same way and are not tested: FOU and GUE with one fixed port on both ends, and OpenVPN with data channel offload. `disable-dco` turns the offload off, and then a server can use OpenVPN.

**If you write firewall rules of your own:** the tables keep who opened a connection in its connection label (`ct label`), in the bits 32 to 127. Do not use these bits. The connection mark (`ct mark`) and the packet mark are not used.

### S-15 notes for host mode

- **Abstract Unix sockets are open.** Firewall rules do not apply to them, so a server in host mode can connect to every abstract socket of the node. `halvod doctor` lists them, and the services that listen on every address, in the check `host_network`. Do not allow the mode on a node where such a socket trusts whoever connects.
- **Servers in host mode are not separated from each other as on the bridge.** They run under the same user ID and share the ports of the node, so one can take a port before another one starts. They can also hand each other open sockets; such a socket stops working when the server that opened it stops. Let only servers of one owner use the mode on a node.
- **An allocation below port 1024 is refused.** The server has no privilege to use such a port, so the start fails with `allocation_unavailable`. The setting `net.ipv4.ip_unprivileged_port_start` of the node moves this limit, for every program on the node.
- **A server can occupy any other free port**, although nobody reaches it there. If it holds a port that the daemon needs, the daemon stops the server and takes the port; the server shows a port conflict. Start the other services of the node before. For a UDP service that sets `SO_REUSEADDR`, as IKE daemons often do, this does not help: a server can bind the same port next to it, and then the service gets nothing any more.
- **A program cannot connect to itself through `127.0.0.1`**, unless the server has an allocation there. Set such connections (RCON, a local database) to the address of an allocation. An allocation on a loopback address is for its own server only; no other server in host mode reaches it.
- **Servers on the Halvo bridge do not reach a server in host mode on the same node**, unless its allocation is added to the container access, which covers TCP only.
- **A program can only `ping` if the node lets it.** On the bridge Halvo allows it for the server. In host mode the setting `net.ipv4.ping_group_range` of the node decides, and it has to include the group of the server. Many systems have it closed; TCP and UDP do not depend on it.
- **The server sees the network interfaces of the node**, and the panel shows no network traffic for it. An outgoing IP address cannot be set.
- **Do not start the container of a server yourself after a reboot of the node before `halvod` runs.** The tables are gone then, and `halvod` loads them when it starts. Containers of Halvo never start by themselves.
- **There is a limit for the number of allocations.** Above 4096 entries in the rules, where ports in a row on one address count as one, the servers in host mode no longer reach the ports of the servers on this node. The daemon log says so. Everything else works on.
- **If you take the permission back** and restart `halvod`, it stops the servers that still run in host mode and removes their tables. `inet halvo_host` goes as well, once nothing of these servers is left in the kernel, and at the latest with the next reboot.

## Custom networks

A server can join a Docker network that you created yourself, for example to reach a database container that is on no other network (SPEC-0017).

### Turning a custom network on

1. **Create the network** with Docker. The daemon never creates, changes or removes it.

   ```sh
   sudo docker network create backend
   ```

2. **Node:** name it in `/etc/halvo/halvod.env`, then restart `halvod`. Several names are separated by commas, 32 at most.

   ```sh
   HALVOD_CUSTOM_NETWORK=backend
   ```

3. **Panel:** set the server's **Network mode** (**Netzwerkmodus**) to **Custom network** (**Eigenes Docker-Netzwerk**) in the **Startup** section of the server's admin page, and choose the network. It applies at the next start.

The daemon offers a network with the driver `bridge`, `macvlan` or `ipvlan`, the scope `local` and an IPv4 subnet between `/8` and `/30`; the drivers `macvlan` and `ipvlan` also need a gateway. It never offers the networks of Halvo, `host`, `none` and `default`. If it leaves out a network of the list, the daemon log says why (`a network of --custom-network is not offered`).

- With the driver `bridge` the server keeps its allocations, and Docker publishes their ports. Allocations with an IPv6 address are refused.
- With `macvlan` or `ipvlan` it gets an address of the network instead, from its `--ip-range` if it has one. Nothing is published on the node.

### How S-15 holds in custom networks

The server runs in the network namespace of a sandbox container, behind the same guard table as [in the macvlan mode](#how-s-15-holds-on-macvlan), whatever the driver is. Only the other addresses of the network are open to it in addition. The gateway of the network, the node, the panel and the metadata addresses stay closed. If the table is changed, or the network is removed or replaced, the server stops with `network_guard_failed`.

### S-15 notes for custom networks

- **The server reaches everything in the network**, on every port. Put only containers and hosts there that it may reach, and never the panel, its database or a service without a login.
- **The container access setting does not apply**, and the server does not reach other servers through the address of the node. Put both into the same network instead.
- **The gateway cannot be the DNS server.** If the router of a `macvlan` or `ipvlan` network is the only DNS server that the node knows, set other DNS servers in the settings of the node.
- **The gateway gets no answer either.** On a `macvlan` or `ipvlan` network this concerns connections that arrive with the address of the router itself, for example through NAT loopback. Players elsewhere on the LAN and on the internet are not affected.
