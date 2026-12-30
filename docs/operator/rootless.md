# Rootless Docker

By default Docker runs as root on a node, with user namespaces for the servers ([User namespaces](nodes.md#user-namespaces-userns-remap)). A node can instead run Docker as the unprivileged user `halvo-docker`. Someone who breaks out of a container **and** out of Docker is then that user, not root. `halvod` itself stays a root service, because it manages data directories, quotas and firewalls (ADR-0047).

This is an option for operators who want or must have it. The default is faster, supports every feature and is what we recommend for everybody else. What isolates the servers from each other and from the node is the same in both modes, except for the [differences](#differences) below.

## Installation

Rootless Docker needs a new server: Ubuntu or Debian as for every node ([Installation](install.md)), **without Docker and containerd** and without a user `halvo-docker`. The script refuses a server that has one of them and changes nothing there. Add `--docker-mode rootless` to the install command that the panel shows:

```sh
curl -fsSL https://get.halvo.dev/node.sh | sudo bash -s -- --panel https://panel.example.com --docker-mode rootless
```

The mode of a node cannot be changed later, because the files of its servers belong to the user IDs of one Docker. To change it, set up a second node on a new server and [move the servers](servers.md#transfers) there. Running the script again keeps the mode.

Compared with the default, the script

- creates the system user `halvo-docker` with the home directory `/var/lib/halvo-docker` (images and container layers are there, so it needs the room that `/var/lib/docker` needs otherwise) and a range of 65536 subordinate IDs for the users in the containers, which no user or group of the server has;
- also installs `docker-ce-rootless-extras`, `uidmap`, `slirp4netns` and `dbus-user-session`, and masks `docker.service`, `docker.socket` and `containerd.service`, so that no Docker runs as root beside it;
- loads the kernel modules `nf_tables` and `br_netfilter`, also after a restart of the server, because Docker cannot do that without root rights;
- starts Docker as a service of that user, also after a restart of the server, and hands it the cgroup controllers for the limits of servers;
- writes `HALVOD_DOCKER_MODE=rootless` and `HALVOD_DOCKER_HOST=unix:///run/user/<uid>/docker.sock` to `/etc/halvo/halvod.env`.

## Conditions

`halvod` starts with a rootless Docker only if all of these hold, and checks the first three every 10 seconds. `halvod doctor` names the one that fails under `docker_mode`. What `node.sh` sets up meets them; do not change these settings of the service.

- RootlessKit keeps the containers from the services on `127.0.0.1` of the node (`--disable-host-loopback`, the default of Docker).
- The network driver is `slirp4netns`. `pasta` and others are refused.
- Halvo's firewall table is in the network namespace of the containers and is complete. If it is not, the servers are cut off from the network until `halvod` has restored it.
- Docker runs as a service of its user below `user@<uid>.service`. Otherwise the limits of servers would have no effect.
- The user has exactly one range of subordinate IDs in `/etc/subuid` and in `/etc/subgid`. None of these IDs belongs to a user, a group or another range of the node. With a directory service, only users that `getent passwd` lists are known.

A rootless Docker without `HALVOD_DOCKER_MODE=rootless`, and a Docker that runs as root with it, are refused as well.

## Differences

The node's page in the panel says **Docker runs without root rights on this node (rootless)** (**Docker läuft auf diesem Knoten ohne Root-Rechte (rootless)**) and links to this table.

| Topic | With a rootless Docker |
|---|---|
| Ports below 1024 | A server with such a port does not start, because Docker's user may not open it. Use a higher port, or allow it for **all** users of the node: `net.ipv4.ip_unprivileged_port_start=80` in `/etc/sysctl.d/`, then `sudo sysctl --system` |
| ufw and firewalld | They **do** filter game ports, because an ordinary process of the node opens them. Allow the ports of your servers, for example `sudo ufw allow 25565:25665/tcp`. (With the default Docker, [game ports bypass ufw](security.md#ufw-and-firewalld).) |
| Macvlan, an outgoing address per server, host network, custom networks | Not available. `halvod` does not start with `--macvlan-parent`, `--allow-host-network` or `--custom-network`. The panel refuses **Force the outgoing IP** (**Ausgehende IP erzwingen**) for a server on such a node, and it does not move a server that has it there. A server that had it before does not start until you turn it off on its **Network** (**Netzwerk**) tab |
| Addresses of the players | Servers see them with RootlessKit 3.0 or newer and the userland proxy off, as the script installs them. Otherwise all players have one address, so a ban by address hits everybody; `halvod doctor` warns under `client_addresses` |
| A database host on the node itself | Servers reach it only through a real address of the node, not through the gateway of the Halvo bridge |
| The node's own addresses | Servers reach none of them, and none of the other bridges of the node. That includes the game port of another server through the node's public address: use its address on the Halvo bridge, as in a [Velocity network](velocity-network.md). The rules follow a new address of the node within 10 seconds. A bridge whose subnet contains the one of the Halvo bridge cannot be blocked: `halvod` names it in a warning in its log |
| Networks that Docker uses itself | A rootless Docker does not see the networks of the machine. It uses `172.17.0.0/16` for its default network, so servers do not reach addresses of your own network in this range, for example a database host |
| DNS | Servers ask the resolver of the node, through RootlessKit. They can look up every name that the node can, also names of an internal zone. The addresses behind these names stay blocked if they belong to the node |
| IPv6 | Servers have no outgoing IPv6 |
| Disk limits | The same modes as with the default Docker: hard project quotas need XFS or ext4 with project quotas ([Quota modes](nodes.md#quota-modes)). What a package-mode installer writes outside the server's directory is [limited by `halvod`](doctor.md#limit-of-package-mode-installers), not by the kernel |
| CPU, memory and IO limits | The same. The IO weight and the CPU burst need the `io` and `cpu` controllers for Docker's user, which the script hands over |
| AppArmor | Docker applies no AppArmor profile to containers in this mode. Seccomp, dropped capabilities and `no-new-privileges` stay |
| Network speed | Outgoing traffic goes through a process of the node and costs more CPU |

## What the user halvo-docker can do

Someone who breaks out of a container and out of Docker is `halvo-docker`. That user is not root and cannot read the keys of `halvod`, but it runs all servers of the node:

- It can read, change and delete the files of all servers on this node, and start containers of its own.
- It can remove the firewall rules, because the network of the containers belongs to it. `halvod` checks them every 10 seconds, cuts the servers off and restores them.
- It can reach what every ordinary user of the node reaches, such as services on `127.0.0.1` without a password.

So the servers of one node are not protected from each other after such a break-out. Move them to a new node and reinstall this one.

## Everyday work

The Docker commands of this guide need the socket of this Docker:

```sh
sudo docker --host "unix:///run/user/$(id -u halvo-docker)/docker.sock" ps
```

The service belongs to the user. These commands show its state, its log and restart it:

```sh
sudo systemctl --machine=halvo-docker@.host --user status docker.service
sudo journalctl _SYSTEMD_USER_UNIT=docker.service
sudo systemctl --machine=halvo-docker@.host --user restart docker.service
```

- **A restart of Docker stops every server on the node.** Do it when no one plays, and start the servers in the panel afterwards. Docker then has a new network without the firewall. `halvod` starts no server in it and refuses with `network_unavailable` until the firewall is there, which takes up to 10 seconds. This holds only for containers that `halvod` starts: do not start others on the network `halvo`.
- **An update of the Docker packages does not restart it.** Restart it yourself at a quiet time after an update, or the old version keeps running. `halvod doctor` compares the running version with the list of known vulnerabilities.

## Removal

`halvod uninstall` and `halvod uninstall --purge` work as described under [Uninstall](uninstall.md#node). They keep the rootless Docker and its user, like the Docker of a default node. If nothing else uses them, remove them after a purge. This also deletes the images:

```sh
uid=$(id -u halvo-docker)
sudo loginctl disable-linger halvo-docker
sudo systemctl stop "user@$uid.service"
sudo apt purge docker-ce docker-ce-cli containerd.io docker-ce-rootless-extras
sudo systemctl unmask docker.service docker.socket containerd.service
sudo rm -r "/etc/systemd/system/user@$uid.service.d" /etc/systemd/system/halvod.service.d/halvo-rootless.conf /etc/modules-load.d/halvo-rootless.conf
sudo systemctl daemon-reload
sudo rm -r /var/lib/halvo-docker
sudo userdel halvo-docker
```

Do the same before you install a node with the default Docker on this server.
