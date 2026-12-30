# Uninstall

Both uninstall commands keep your data unless you ask for `--purge` and confirm it by typing a phrase. Run them as root.

Both commands wait for the dpkg lock like the installers: if another package manager (often `unattended-upgrades`) is running, they say so and wait up to 10 minutes before they call `dpkg`. If the lock is still held after that, the step fails with `dpkg_locked`. Wait until the named process has finished (`ps -p <pid>`) and run the command again.

Running a purge again after a partial run is safe. It deletes what is left. When nothing is left, it says `nothing left to purge` (panel: `Nothing left to purge`), makes sure the package is gone and exits 0. A unit or package that no longer exists is not an error. Both commands ask `dpkg-query` first and skip the `systemctl` and `dpkg` steps for a unit and package that are already gone, so a complete purge re-run prints only that one line. If the node package or its configuration remains, or its package status cannot be determined, the node still runs and reports the service/package steps; a failed step returns a non-zero exit code.

## Panel and node on one host

`/etc/halvo` holds files of both packages. The panel's are `halvo.env`, `update.env`, `backup-gateways/` and `credentials/`. The node's are `halvod.env`, `halvod-tls/` and, if you created it, `credentials/registry-auth`. Each uninstaller deletes only its own files and removes `/etc/halvo` once it is empty.

To remove everything from a host that runs both, purge the panel first, then the node:

```sh
sudo halvo uninstall --purge
sudo halvod uninstall --purge
```

The other order does not work. `halvod uninstall --purge` refuses while a panel is installed on the host, and changes nothing. A panel counts as installed while any of these exists: the `halvo` package, `/usr/bin/halvo`, `/etc/halvo/halvo.env` or `/var/lib/halvo/panel`. A panel removed without `--purge` still has `/etc/halvo/halvo.env`, so it blocks the node purge too. `halvod uninstall` without `--purge` works in either order.

## Panel

```sh
sudo halvo uninstall
```

Stops and disables `halvo.service` and removes the `halvo` package (`dpkg --remove`). It **keeps** `/var/lib/halvo`, the panel's files in `/etc/halvo` (including the credentials and the master key in `/etc/halvo/credentials/`), the logs, the database, its roles and every backup, so a reinstall picks up where you left off. (The command's own message names only `/var/lib/halvo` for the master key; on a package install it is in `/etc/halvo/credentials/`.)

```sh
sudo halvo uninstall --purge
```

Deletes:

- `/var/lib/halvo`, `/var/lib/halvo-update`, `/var/log/halvo` and `/var/log/halvo-install.log`;
- the panel's files in `/etc/halvo` (`halvo.env`, `update.env`, `backup-gateways/` and `credentials/`), and `/etc/halvo` itself if nothing else is left in it;
- the package (`dpkg --purge`);
- if the database is local: the panel database, the roles `halvo_activity_owner` and `halvo_maintenance` that the migrations create, and the logins named in the database URLs (`halvo` and `halvo_owner` after `install.sh`). The roles are dropped by exact name. A remote database is named and kept, along with its roles.

It first lists exactly what it will delete, names the node's files it keeps and asks you to type `delete everything`. Anything else aborts with nothing removed. After a plain `halvo uninstall` the `halvo` binary is gone: reinstall the package first if you want to purge later. The warning about the master key names only `/var/lib/halvo`; the key itself is in `/etc/halvo/credentials/`, which the purge deletes as well. Export the master key and the recovery words before you purge, if you might need the backups later ([Backups](backups.md)).

The purge reads the database from `HALVO_DATABASE_URL` or, by itself, from the installer's credential files in `/etc/halvo/credentials`. The credentials are deleted last, so a re-run after a partial purge still finds the database. If it cannot name the database while panel files are still there, it refuses and removes nothing.

**What stays after `halvo uninstall --purge`:**

| What | Why | Remove it with |
|---|---|---|
| PostgreSQL 18 (`postgresql-18`, `postgresql-client-18`, `postgresql-common`) | Other software may use it | `sudo apt purge postgresql-18 postgresql-client-18 postgresql-common && sudo apt autoremove` |
| The PGDG apt source `/etc/apt/sources.list.d/pgdg.sources` and its key `/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc` | They belong to PostgreSQL | `sudo rm /etc/apt/sources.list.d/pgdg.sources /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc && sudo apt update` |
| The system user and group `halvo` | Debian keeps system users, because files elsewhere may still carry their IDs | `sudo userdel halvo`, then `sudo groupdel halvo` if the group is still there |
| A remote database and its roles | Only a local database is dropped | Drop them on the database server |
| Backups in remote targets | They are your off-host copies | Delete them at the target |
| The node's files in `/etc/halvo` | They belong to `halvod` | `sudo halvod uninstall --purge` |

**Compose:** `docker compose down` keeps the volumes (`postgres-data`, `halvo-data`) and `./secrets/`; `docker compose down -v` deletes the database and the panel data.

## Node

```sh
sudo halvod uninstall
```

Stops the daemon and removes the `halvod` package. It **keeps** the node state, every server's data and the node-local backups, and lists the kept directories, including `/etc/halvo/halvod-tls/` (the data-path certificate and key). Server containers and the Docker networks are not touched, and the nftables tables that guard the servers stay until the next reboot. They apply only to traffic of the servers. The one exception is `netdev halvo_macvlan` on the parent interface of [macvlan servers](mounts-and-macvlan.md), which would also drop traffic of the node itself once its address changes: it is removed, unless a macvlan server still runs. The command says so then, with the command that deletes it.

`halvod uninstall` reads `/etc/halvo/halvod.env` like `halvod run` (flag > environment > env file), so it uses the installation's `HALVOD_SERVERS_DIR`, `HALVOD_BACKUPS_DIR` and `HALVOD_STATE_DIR`. Pass `--servers-dir` (or another path flag) only to override the env file, for example when it is missing; a flag wins over the file.

```sh
sudo halvod uninstall --purge
```

Stops the daemon, then stops and removes every Halvo container (a container with a copy of Halvo's labels but another name than Halvo's stays) and unmounts the mounts below the paths it deletes and below the mount staging directory (`/run/halvo/mounts`). Then it removes the Docker networks `halvo` (with its bridge `halvo0`) and `halvo-macvlan`, the nftables tables `inet halvo`, `netdev halvo_macvlan`, `inet halvo_host` and `inet halvo_host_<server>`, the systemd slices `halvo-host-<server>.slice` of the servers in [host mode](mounts-and-macvlan.md#host-network-mode) with the empty slices above them, and the images `halvod` built itself for macvlan servers (`halvo/netns-holder:<version>`, label `halvo.netns_holder.sha256`; only images with that label), purges the package and deletes the daemon's own paths:

- the servers, backups, install-log, volume and update directories;
- the daemon's entries in the state directory, including `panel.pem` (the pinned panel certificate) and the `.docker-installed-by-halvo`, `.docker-configured-by-halvo` and `.docker-rootless-by-halvo` markers;
- `/etc/halvo/halvod.env`, `/etc/halvo/halvod-tls/` and `/var/log/halvo-node-install.log`;
- the state directory and `/etc/halvo`, each only once nothing else is left in it.

If a process still runs in the slice of a server, for example one that you moved there, the slice and the tables that guard it stay. The command names the slice and exits 1. End the process and run the command again.

It lists every container, path and mount first and asks you to type `purge`. **Read that list before you confirm:** if it names a servers or backups directory you did not expect (an override flag, or an env file that was changed since the install), abort and fix the paths; whatever is listed is deleted. It refuses, with nothing changed, when:

- a Halvo panel is installed on the same host (see [Panel and node on one host](#panel-and-node-on-one-host)): purge the panel first or uninstall the node without `--purge`;
- Docker is not reachable (it must remove the containers before deleting their data);
- one of the directories is behind a symlink that `halvod` would refuse at its start ([Directories behind a symlink](configuration.md#directories-behind-a-symlink)), for example because another user could change it; a symlink that leads to nothing is accepted, see below;
- the daemon is still running after the stop.

If a directory is [behind a symlink](configuration.md#directories-behind-a-symlink), the purge lists and deletes the real directory. The symlink is yours and stays. At the end the command names every symlink that now leads to nothing. Remove it with `sudo rm LINK` before you install `halvod` again, because the daemon does not start with it.

A symlink that already leads to nothing counts as deleted, so you can run an interrupted purge again. The command names such a symlink before it asks for confirmation. **If its disk is only not mounted, do not confirm:** the data on it would stay. Mount the disk and run the purge again.

The mounts it unmounts are the ones Halvo makes: each server's quota bind mount in the servers directory and the staging mounts of admin mounts. It unmounts them deepest first, after the containers are gone; unmounting never deletes the data of the mounted filesystem, so an admin mount's source stays as it is. A mount *at* a configured directory itself (for example a dedicated disk mounted on the servers directory) stays mounted: its contents are deleted and `rm` reports that it cannot remove the mount point. Mounts outside these paths are never touched. If a mount below them cannot be unmounted, the purge names it and stops before the package and any data are deleted (the containers are already removed); unmount it by hand and run `halvod uninstall --purge` again.

`halvod uninstall` without `--purge` leaves the quota bind mounts in place along with the data; they disappear at the next reboot and a re-installed daemon sets them up again.

After a purge, `node.sh` treats any Docker still installed on the host as operator-managed. To apply Halvo's Docker defaults on a fresh install, let `node.sh` install Docker CE after you remove it. A purge done with an older `halvod` left the markers `/var/lib/halvod/.docker-installed-by-halvo` and `/var/lib/halvod/.docker-configured-by-halvo` behind; while they exist, `node.sh` treats Docker as Halvo-managed and merges Halvo's settings into `/etc/docker/daemon.json`. If you manage Docker yourself after such a purge, delete both files first.

A purge done with an older `halvod` can also leave `daemon-settings.json` and files named `runtime-advisories.*` in `/var/lib/halvod`, and the directory with them. They do no harm. To delete them, if you do not install `halvod` again:

```sh
sudo sh -c 'cd /var/lib/halvod && rm -f daemon-settings.json runtime-advisories.* && cd / && rmdir /var/lib/halvod'
```

**What stays after `halvod uninstall --purge`:**

| What | Why | Remove it with |
|---|---|---|
| Docker CE and `/etc/docker/daemon.json` (unchanged) | Other software may use Docker | `sudo apt purge docker-ce docker-ce-cli containerd.io && sudo apt autoremove` |
| A [rootless Docker](rootless.md) with its user `halvo-docker` and `/var/lib/halvo-docker`, and the firewall tables `inet halvo` and `inet halvo_host` in its network namespace | Like Docker CE. The tables are gone when that Docker stops | [Removal of a rootless Docker](rootless.md#removal) |
| The egg images the servers ran on, for example `ghcr.io/pelican-eggs/yolks:java_21` and `ghcr.io/pelican-eggs/installers:alpine` | They are the egg authors' images, carry no Halvo label and may be used by other containers or Docker users on the host | List them with `sudo docker image ls`, then remove the ones nothing else uses: `sudo docker image rm IMAGE...` (Docker refuses an image a container still uses). With nothing but Halvo on the host, `sudo docker image prune -a` removes every image no container uses |
| The Docker apt source `/etc/apt/sources.list.d/docker.sources` and its key `/etc/apt/keyrings/docker.asc` | They belong to Docker | `sudo rm /etc/apt/sources.list.d/docker.sources /etc/apt/keyrings/docker.asc && sudo apt update` |
| Anything else in the state directory that is not the daemon's, and the contents of a mount *at* a configured directory's mount point | They are not Halvo's | Check them and delete by hand |
| `/etc/halvo/credentials/registry-auth`, if you created it, and so `/etc/halvo/credentials/` and `/etc/halvo` | You created it, not the installer | `sudo rm -r /etc/halvo/credentials && sudo rmdir /etc/halvo` (after the panel purge) |
| Symlinks that led to a data directory | You created them, not the installer | `sudo rm LINK` for each link the purge named |
| The node entry in the panel | The panel owns it | Delete the node in the panel |
