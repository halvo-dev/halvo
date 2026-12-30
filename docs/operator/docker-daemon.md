# The node daemon in a container

`halvod` normally runs as a service of its host; the node script installs it that way, and it is the right choice for almost every node. This page describes the second way, `halvod` in a Docker container (SPEC-0017 D14), and what the daemon expects of that container.

The container is no additional protection. `halvod` needs root, Docker's socket and the namespaces of the host in both cases, so the container has the same rights as the service. Do not reduce them: with fewer rights the firewall and the limits that separate the servers from each other and from the host would not work, and `halvod` refuses to start.

The image is part of every release whose files on the release page include `halvod_<version>_linux_<arch>.tar`. Its package is `ghcr.io/halvo-dev/halvod`, and the recipe is in [`deploy/compose/daemon/`](../../deploy/compose/daemon/README.md).

## Install the node

You need a Linux host with systemd and cgroup v2, a Docker Engine that runs as root, and its Compose plugin. Run the commands as root. In the examples the panel is `panel.example.com` and the node is `node1.example.com`.

1. **Prepare a new Docker**, before its first container, with the settings that the node script gives it: userns-remap on, so that root in a server's container is no root on the host, and the userland proxy off. If the file exists, add the two keys to it.

   ```sh
   mkdir -p /etc/docker
   cat > /etc/docker/daemon.json <<'EOF'
   { "userns-remap": "default", "userland-proxy": false }
   EOF
   systemctl restart docker
   ```

   Leave an existing Docker as it is. Turning userns-remap on there affects every container on that Docker, so do it only on a node without servers ([User namespaces](nodes.md#user-namespaces-userns-remap)). Without it the node works as well, and `halvod doctor` recommends it.

2. **Create the directories and the certificate** for the connections of browsers to the node. The name in it is the host of the node's public URL; for an address write `IP:203.0.113.7` instead of `DNS:…`.

   ```sh
   install -d -m 0755 /etc/halvo
   install -d -m 0700 /etc/halvo/halvod-tls /var/lib/halvod
   mkdir -p /etc/docker /etc/containerd /var/lib/containerd     # the recipe binds them
   touch /etc/subuid /etc/subgid     # the recipe binds them; Docker writes to them with userns-remap
   (umask 077; openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 \
     -subj '/CN=Halvo node' -addext 'subjectAltName=DNS:node1.example.com' \
     -keyout /etc/halvo/halvod-tls/halvod.key -out /etc/halvo/halvod-tls/halvod.crt)
   ```

3. **Write the settings** to `/etc/halvo/halvod.env`. They are the same as for the service ([Configuration](configuration.md)):

   ```sh
   (umask 077; cat > /etc/halvo/halvod.env <<'EOF'
   HALVOD_TLS_CERT=/etc/halvo/halvod-tls/halvod.crt
   HALVOD_TLS_KEY=/etc/halvo/halvod-tls/halvod.key
   HALVOD_TIMEZONE=Europe/Berlin
   EOF
   )
   ```

   For a certificate from Let's Encrypt, leave out step 2's `openssl` and set `HALVOD_TLS_ACME_DOMAIN=node1.example.com` and `HALVOD_LISTEN=:443` instead of the first two lines ([TLS and domains](tls-and-domains.md#node-data-path-certificate)).

4. **Get the recipe** and name the image in `.env`. Copy `compose.yaml` and `env.example` from `deploy/compose/daemon/` of the source of your version to a directory of the host, for example `/opt/halvod`:

   ```sh
   cd /opt/halvod
   cp env.example .env     # set HALVOD_IMAGE, see "The image" below
   ```

5. **Enroll the node.** Create it in the panel ([Adding a node](nodes.md#adding-a-node)) and put the token into a file that only root can read. `--fingerprint` is only needed for a panel with a self-signed certificate:

   ```sh
   (umask 077; cat > /root/halvo-token)     # paste the token, then press Ctrl-D
   docker compose run --rm -v /root/halvo-token:/root/halvo-token:ro halvod \
     enroll --panel https://panel.example.com --token-file /root/halvo-token --fingerprint <sha256>
   rm /root/halvo-token
   ```

6. **Start it** and look at the checks:

   ```sh
   docker compose up -d
   docker compose logs halvod
   docker exec halvod halvod doctor
   ```

The daemon's ports (8443 and 2022 by default) have to be open in the firewall of the host ([Firewall](security.md#ufw-and-firewalld)).

### The image

Set `HALVOD_IMAGE` to the exact version with its digest, never to `latest`. The digest makes sure that Docker runs exactly the image that you checked, so check it first:

1. Read the digest:

   ```sh
   docker buildx imagetools inspect ghcr.io/halvo-dev/halvod:<version>     # prints "Digest: sha256:…"
   ```

2. Check with `cosign verify` that the image with this digest has the signature of the release workflow. [Verify an image](../release.md#verify-an-image) has the command. If it fails, do not use the image.

3. Pin the digest:

   ```sh
   # .env: HALVOD_IMAGE=ghcr.io/halvo-dev/halvod:<version>@sha256:<digest>
   ```

You can also do without the registry. The archive `halvod_<version>_linux_<arch>.tar` on the release page holds the same image, and the manifest that is signed with the release key lists its SHA-256 ([Verifying a release yourself](../release.md#verifying-a-release-yourself)):

```sh
sha256sum halvod_<version>_linux_<arch>.tar     # compare with manifest.json
docker load --input halvod_<version>_linux_<arch>.tar
# .env: HALVOD_IMAGE=halvod:<version>-<arch>
```

The image contains programs of Debian, for example `nft`. Their source packages are in `halvod-sources_<version>.tar` on the same release page. You do not need them to run the node; pass them on if you pass the image on.

### Update

The servers keep running while the container of `halvod` is replaced. The console, the file manager and SFTP are not available for a few seconds.

```sh
# .env: HALVOD_IMAGE=… of the new version
docker compose pull     # not for an image from an archive
docker compose up -d
```

Update the panel before its nodes, as with the service. To go back, set the previous image and run `docker compose up -d` again.

## The options of the container

| Compose | `docker run` | Why |
|---|---|---|
| `privileged: true` | `--privileged` | disk quotas, mounts, cgroups and nftables |
| `network_mode: host` | `--network host` | the firewall that keeps servers away from the host's ports and from link-local addresses (S-15) must be in the host's network |
| `pid: host` | `--pid host` | the processes of the servers, Docker's process |
| `cgroup: host` | `--cgroupns host` | CPU, memory and IO limits of the servers |
| `userns_mode: host` | `--userns host` | required if Docker uses `userns-remap`, harmless otherwise |

The recipe also has `stop_grace_period: 60s` (`--stop-timeout 60`). When it stops, `halvod` closes its connections and then has up to 10 seconds to save the last entries of the activity log; Docker's default of 10 seconds in all could cut that off. A normal stop takes only a moment.

Docker itself has to run as root. `halvod` does not support a rootless Docker, neither as a service nor in a container.

## What the container needs from the host

Bind every directory **at the same path** as on the host. Docker resolves the paths that `halvod` gives it on the host, not in the container.

Every directory has to exist before the container starts, and it has to belong to root. With `-v`, Docker creates a missing one, and with `userns-remap` it gives it to the first remapped user, which is root of the servers' containers; `halvod` refuses such a directory. The recipe therefore has `create_host_path: false` for every bind: Docker creates nothing and ends with `bind source path does not exist: …`. Create the directory as root, or remove the bind if the table says that the host may lack it.

| Path | Mode | Without it |
|---|---|---|
| `/var/run/docker.sock` | read and write | `halvod` does not start. It has to be the socket of the host's own Docker; `DOCKER_HOST=tcp://…` is refused |
| `/var/lib/halvod` | `rshared` | `halvod` does not start. The directory holds the identity of the node and, unless they are elsewhere, the servers and the backups |
| the servers directory (`HALVOD_SERVERS_DIR`), if it is elsewhere | `rshared` | `halvod` does not start. Docker would mount the data directories into the servers without `nosuid` and `nodev` |
| the backups directory (`HALVOD_BACKUPS_DIR`), if it is elsewhere | `rslave` or `rshared` | `halvod` does not start. It would not see a backup disk that you mount later, and would write the backups below its mount point |
| `/etc/halvo` | read-only | the settings of `halvod.env` and the TLS files; `halvod` checks owner and mode of the file as it does on the host |
| Docker's data directory (`/var/lib/docker`), and `/var/lib/containerd` with Docker's containerd image store | read and write | `halvod` cannot measure the free space for images and containers; without Docker's data directory it does not start |
| `/run/containerd`, unless Docker starts a containerd of its own | `rslave` | `halvod` is not sure on which file system the images are, and `halvod doctor` warns (`image_storage`) |
| `/run/docker/netns` | `rslave` | servers in the macvlan network mode do not start (`network_guard_failed`) |
| `/run/halvo/mounts` | `rshared` | only for [admin mounts](#admin-mounts); with them `halvod` does not start |
| each mount root (`HALVOD_MOUNT_ROOT`) | `rslave` or `rshared` | only for [admin mounts](#admin-mounts); with them `halvod` does not start |
| `/etc/subuid`, `/etc/subgid` | read-only | only with Docker's `userns-remap`; with it `halvod` does not start |
| `/etc/projid`, if the host has it | read-only | `halvod` does not see project IDs that another program uses for disk quotas |
| `/etc/docker/daemon.json`, `/etc/containerd/config.toml`, if the host has them | read-only | `halvod` assumes Docker's defaults, for example for the place of the images |
| `/etc/timezone`, or `HALVOD_TIMEZONE` | read-only | servers use UTC. A bind of `/etc/localtime` is not enough, because the name of the zone is in its link |

`rshared` and `rslave` are options of the bind: `-v /var/lib/halvod:/var/lib/halvod:rshared`. They decide which mounts pass between the host and the container. With `rshared` Docker sees what `halvod` mounts, and with both `halvod` sees a disk that you mount on the host while the container runs. A bind without an option has neither. Docker refuses `rshared` with `… is not a shared mount` if the host's own mount is private; with systemd the mounts of a host are shared.

## The checks at the start

The image sets `HALVOD_DEPLOYMENT=image` in the environment of the process. Do not set it yourself, neither in the container nor on a host: any value other than `image` stops `halvod`, and in `halvod.env` it is an unknown key.

Also never pass the variable without a value (`docker run -e HALVOD_DEPLOYMENT`, or `HALVOD_DEPLOYMENT:` below `environment` in Compose). Docker then removes the one of the image, and `halvod` does not start: it is not the service of a host in a container, which it recognizes by the file `/.dockerenv` (Docker) or `/run/.containerenv` (Podman). The same happens with an image of your own that does not set the variable.

With it, `halvod run` first compares its container with the process behind Docker's socket and stops if one of the options is missing. It never continues with less. The message names the option:

| Message | Fix |
|---|---|
| `halvod runs in a container (… exists), but HALVOD_DEPLOYMENT is not set` | use the image of `halvod` and do not override the variable. If you see this on a host, the file is left over from a container, for example because the system was made from a container image: delete it |
| `the Docker image does not reach Docker on …` | bind `/var/run/docker.sock`; check that Docker runs |
| `the Docker image needs the Docker of its own host …` | remove `DOCKER_HOST`, or set it to the path of the socket |
| `the container is not in the host's PID namespace` | `pid: host` |
| `the container is not in the host's network namespace` | `network_mode: host` |
| `the container is not in the host's cgroup namespace` | `cgroup: host` |
| `the container is not in the host's user namespace` | `userns_mode: host` |
| `the container may not look at the processes of its host` | `privileged: true` |
| `this is a rootless Docker …` | use a Docker that runs as root |
| `root in this container is not root of the host …` | the Docker is rootless or runs in an unprivileged container (for example LXC); use a Docker that runs as root of the host |
| `the container does not have the cgroup tree of its host …` | `privileged: true` and `cgroup: host`; the host needs cgroup v2 |
| `the container does not bind its directories as the Docker image needs them: --servers-dir …: not shared with the host` (also for `--mount-staging-dir`) | bind the directory, or one above it, at the same path with `rshared` |
| `the container does not bind its directories …: --backups-dir …: the mounts of the host do not reach it` (also for `--mount-root`) | bind the directory, or one above it, at the same path with `rslave` |

With `userns-remap`, Docker gives all files of an image to the first remapped user, although `halvod` runs as root of the host. `halvod` gives the directories of its own container, and its copy of restic, back to root at the first start. It changes nothing that is mounted into the container. For that the root file system of the container has to be writable: with `read_only: true` (`docker run --read-only`) the start ends with `… the root file system of the container is read-only`.

One check comes later, when Docker has created the network of the servers. If the log says that `the bridge halvo0 of Docker's network halvo is not in the network namespace of halvod`, Docker's socket leads to a Docker in another network, for example through a proxy. `halvod` then starts no server, because its firewall would protect nothing.

`halvod doctor` runs in the same container and shows the results as `deployment` and `mount_namespace`:

```sh
docker exec <container> halvod doctor
```

## Admin mounts

For [admin mounts](mounts-and-macvlan.md#admin-mounts) `halvod` prepares each directory below `/run/halvo/mounts` (`--mount-staging-dir`), and Docker takes it from there. `/run` is empty after a restart of the host, so let systemd create the directory at every start, before Docker:

```sh
install -d -m 0755 /srv/halvo/mounts     # your mount root
echo 'd /run/halvo/mounts 0700 root root' > /etc/tmpfiles.d/halvod.conf
systemd-tmpfiles --create /etc/tmpfiles.d/halvod.conf
```

A container has its own list of mounts, so Docker only sees them if the directory is shared with the host. The recipe has these binds as comments; with `docker run` they are:

```sh
docker run … \
  -v /run/halvo/mounts:/run/halvo/mounts:rshared \
  -v /srv/halvo/mounts:/srv/halvo/mounts:rslave \
  -e HALVOD_MOUNT_ROOT=/srv/halvo/mounts …
```

The staging directory needs `rshared`; `rslave` or a bind without an option is not enough. A mount root needs at least `rslave`, so that a disk that you mount below it later reaches the servers and not the empty directory under its mount point. The rules for sources and targets are the same as on a host: `halvod` compares a source with the refused directories of the host, not with those of the container. The mounts of running servers stay when the container of `halvod` is replaced.

## What is different from the service

- **Updates.** The self-update is always off, also with `HALVOD_SELF_UPDATE=enabled`: a new version is a new image. If you start an update of this node in the panel, it ends without a change and with the text of a node whose self-update was turned off (`HALVOD_SELF_UPDATE=disabled … update its packages by hand`). That text does not fit here; pull the new image and create the container again.
- **Commands.** `halvod uninstall`, `halvod update apply` and `halvod setup-docker` only know the service of a host. In the container they end with `refused: halvod runs in its Docker image …` and change nothing. See [Remove the node](#remove-the-node), and [User namespaces](nodes.md#user-namespaces-userns-remap) for the keys of Docker on the host.
- **A restart of Docker** also stops the container of `halvod`, unless Docker's `live-restore` is on. The restart policy of the recipe (`restart: unless-stopped`) brings it back with Docker. The servers stop with Docker as well and stay off until you start them. With `live-restore` the container runs on, but it still looks at the Docker process that is gone: restart the container after each restart of Docker. Until then the node page shows no disks.
- **The disks on the node page** are those of the host. A directory that the container does not have from the host is left out, for example its own `/tmp`.
- **The firewall check** of the doctor and of the node page looks for `ufw` and `firewalld` in the container and does not see those of the host. Check yourself that they allow the daemon's ports ([ufw and firewalld](security.md#ufw-and-firewalld)).
- **Fixes with `systemctl` or `halvod.service`** in messages of `halvod` mean the service. Restart the container instead.

## From the service to the container

Never run both at the same time. Stop the service and keep it off (`sudo systemctl disable --now halvod`), then restart the host if it had admin mounts: the service leaves `/run/halvo/mounts` as a private mount, and Docker refuses to share it (`… is not a shared mount`) until it is gone. The container uses the same `/var/lib/halvod` and `/etc/halvo`, so the node keeps its identity and its servers.

## From the container to the service

Remove the container of `halvod` first (`docker rm -f <container>`), then start the service (`sudo systemctl enable --now halvod`). The host does not have to restart: the service removes what the container left in `/run/halvo/mounts`. Servers keep running meanwhile, and those with admin mounts keep them until they stop.

## Remove the node

`halvod uninstall` does not work in the container, so remove the node by hand. Transfer or delete its servers in the panel first, or **the last step deletes their data for good.** Run the commands as root on the host.

1. Remove the container of `halvod`, then the containers of the servers and of running installations, and last the helper containers of servers with macvlan (`halvo-net-…`). Without a server with macvlan there are none, and the last command does nothing:

   ```sh
   docker rm -f <container>
   docker ps -aq --filter label=halvo.server_id | xargs -r docker rm -f
   docker ps -aq --filter label=halvo.task=true | xargs -r docker rm -f
   docker ps -aq --filter label=halvo.netns_for | xargs -r docker rm -f
   ```

2. Remove Halvo's networks and firewall table. An error for one that does not exist is fine. On a host without the program `nft` leave out the second command; the restart in step 3 removes the table as well:

   ```sh
   docker network rm halvo halvo-macvlan
   nft delete table inet halvo
   ```

3. Restart the host. This ends the mounts that `halvod` made in the servers directory and in `/run/halvo/mounts`.
4. Delete the node in the panel.
5. To delete the data as well, remove `/var/lib/halvod`, `/etc/halvo/halvod.env`, `/etc/halvo/halvod-tls`, `/etc/tmpfiles.d/halvod.conf` (admin mounts), and the servers and backups directories if they are elsewhere. If a panel runs on the same host, leave its files in `/etc/halvo` alone ([Panel and node on one host](uninstall.md#panel-and-node-on-one-host)).

The images stay; `docker image ls` lists them.
