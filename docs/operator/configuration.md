# Configuration

Halvo has no configuration file format of its own (no TOML or YAML; SPEC-0014 D52). Settings are environment variables, kept in small `KEY=VALUE` env files that systemd reads with `EnvironmentFile=` and that the `halvo` and `halvod` commands read themselves. Secrets live in separate credential files. Everything a normal installation needs is set by the installer and the setup wizard; most instance settings are changed in the admin area, not here.

Every variable is listed in the generated [configuration key reference](reference/config.md).

## Files

| File | Read by | Owner and mode | Holds |
|---|---|---|---|
| `/etc/halvo/halvo.env` | `halvo.service` and every `halvo` command that reads configuration | `root:halvo 0640` (or `root 0644`) | the panel's `HALVO_*` settings, no secret |
| `/etc/halvo/update.env` | only the root update helper (`halvo update …`) | `root 0600` | `HALVO_UPDATE_*` |
| `/etc/halvo/halvod.env` | `halvod.service` and every `halvod` command | `root 0600` (`0640`/`0644` allowed) | the daemon's `HALVOD_*` settings, no secret |
| `/etc/halvo/credentials/` | `halvo.service` through `LoadCredential=` | files `root 0600` | `master.key`, `database-url` (runtime login), `database-owner-url` (owner login, only for `halvo migrate`) |

The installers create the env files only if they are missing and never overwrite them; package updates keep them too. Edit them with any editor and restart the service (`sudo systemctl restart halvo.service` or `halvod.service`).

Env files are never group- or world-writable and are owned by root (the service user is accepted too, SPEC-0014 D72); otherwise the start fails and names the file.

### The update helper

`halvo update` runs as root and reads only `/etc/halvo/update.env`, so nothing the panel can write changes how an update is installed. The installer sets the address; the rest has defaults that fit its installation.

| Key | Default | Meaning |
|---|---|---|
| `HALVO_UPDATE_BASE_URL` | set by the installer | Where releases come from. |
| `HALVO_UPDATE_HEALTH_URL` | `https://127.0.0.1:8443` | The address on which the helper checks the panel after an update. The installer writes the port that you chose. |
| `HALVO_UPDATE_HEALTH_TOKEN` | none | With the [monitoring token](operations.md#monitoring-from-outside), the helper also waits until every health check passes. Set it only if they all pass today; a node that is offline would otherwise undo the update. |
| `HALVO_UPDATE_HEALTH_CERTS` | `/var/lib/halvo/tls,/var/lib/halvo/acme` | See [Health certificate pin](updates.md#health-certificate-pin). |
| `HALVO_UPDATE_HEALTH_TIMEOUT` | 120 | Seconds until the panel has to answer after an update, 1 to 600. |
| `HALVO_UPDATE_DATABASE` | `halvo` | The name of the database, for the dump before an update. |
| `HALVO_UPDATE_POSTGRES_USER` | `postgres` | The system user that runs `pg_dump`. |
| `HALVO_UPDATE_USER` | `halvo` | The system user that runs the migrations. |
| `HALVO_UPDATE_SERVICE` | `halvo.service` | The unit to stop and start. |
| `HALVO_UPDATE_CREDENTIALS_DIR` | `/etc/halvo/credentials` | Where the database logins are. |
| `HALVO_UPDATE_RUNTIME_DIR` | `/run` | Where the helper puts short-lived files. |

### Paths of the panel

An installation from the packages or with Compose needs none of these.

| Variable | Meaning |
|---|---|
| `HALVO_DATA_DIR` | The directory whose free space `halvo doctor` checks, `/var/lib/halvo` by default. It does not move any data. |
| `HALVO_MASTER_KEY_FILE` | The file with the master key, if it is not the credential `master.key`. |
| `HALVO_ACME_DIRECTORY` | The directory URL of another certificate authority that speaks ACME. Default: Let's Encrypt. |
| `HALVO_RESTIC_PATH` | Another restic program than the one that comes with Halvo. |
| `HALVO_BACKUP_GATEWAY_DIRECTORY`, `HALVO_BACKUP_GATEWAY_STATE_DIRECTORY` | Where the panel keeps the files and counters of the [backup gateways](backups.md#backup-targets). |

## Rules of an env file

- One `KEY=VALUE` per line; `#` starts a comment line. At most 16 KiB and 64 keys. No variable expansion, at most one pair of quotes around a value.
- An unknown `HALVO_*` or `HALVOD_*` key, a duplicate key or an over-long value fails the start with the key and line. A typo never goes unnoticed.
- A daemon key belongs in `halvod.env`, a panel key in `halvo.env`: the other program's keys count as unknown.
- **No secret value in an env file.** A key that would hold one is refused with the fix: write the secret to a file (mode `0600`) and set the key's `_FILE` form to its path or to `credential:<name>` (a file in `$CREDENTIALS_DIRECTORY`). Examples: `HALVO_DATABASE_URL_FILE`, `HALVO_MAIL_PASSWORD_FILE`, `HALVOD_TOKEN_FILE`.
- Other variables (`TZ`, …) are passed on by systemd and ignored by Halvo.

## Precedence

Flag > process environment > env file > built-in default. Under systemd, the process environment and the env file hold the same values.

Commands run from a shell read the default env file if it exists. `--env-file PATH` names another file; `--env-file=` (empty) reads none. `halvo version`, `halvo update …`, `halvo recover` and the backup gateway commands read no env file.

`halvo serve`, `halvo backup-gateway-upstream` and the other gateway commands are started by the units of the package. You do not run them yourself.

## Secret files

A secret file (a `_FILE` target, a credential, a registry credentials file) is accepted with mode `0600` or `0400`, owned by root or the service user, or `0440` when its group is the service user's own group. Anything group- or world-writable, readable by another group or by everyone, or carrying POSIX ACLs is refused (SPEC-0014 D69). The file itself must not be a symlink; directories on the way to it may be symlinks owned by root or the service user. Credentials from `$CREDENTIALS_DIRECTORY` (`credential:<name>`) follow systemd's rule instead: there POSIX ACLs and read access for root's group are accepted.

The **database owner URL** is special: it is read only from the credential `database-owner-url` and only by `halvo migrate`. `HALVO_DATABASE_OWNER_URL` in an env file or the environment fails every command, so the owner login cannot leak into the running panel (SPEC-0012 D43). `halvo doctor` warns when an installation runs with one login only.

### Database connection pool

The panel opens at most **37** PostgreSQL connections, independent of the CPU count: a pool of 36, and one more on which it learns of revoked access at once. The pool has one connection for each of the 26 background job workers (20 general, four for revoked access, one each for node settings and webhooks), six for HTTP requests and node connections, and four for job coordination and headroom. Pool connections are opened on demand. The installer and the Compose deployment write a database URL without a pool size, so this default applies; PostgreSQL's default `max_connections` of 100 leaves room for `halvo` commands and migrations next to the running panel. To change the size of the pool, add `pool_max_conns` to the database URL in the `database-url` credential, for example `postgres://halvo:…@127.0.0.1:5432/halvo?pool_max_conns=48`. A value below 26 makes background jobs wait for connections. The panel uses PostgreSQL's `LISTEN`, which does not work through a connection pooler in transaction mode. Point the URL at PostgreSQL itself or at a pooler in session mode.

### Connections to the panel

The panel counts open connections by the address that connects. All visitors behind one reverse proxy therefore share the connections of that proxy, and a node shares them with the game servers on its host.

| Open files of `halvo` | Connections in all | Any address (IPv6: a /64 network) | Each address in [Trusted proxies](security.md#trusted-proxies) |
|---|---|---|---|
| 524288, the usual limit of systemd | 209715 | 20971 | 104857 |
| 1024 | 409 | 40 | 204 |

- With a certificate from Let's Encrypt, one eighth of the connections is for port 80. On port 443 an address then has 18350 or 35, and a trusted proxy 91750 or 179. The panel logs the numbers when it starts, in the line `panel connection cap`.
- When an address or a proxy has used up its share, a new connection takes the place of the oldest one without a request of a node or of a user who is signed in. An API key counts as its user. If there is none, the panel answers 503. Other addresses are not affected.
- When all connections are in use, the panel closes those without traffic for 10 seconds, unless they serve a request of a node or of a user who is signed in.
- One user keeps at most 16 connections of an address this way, and all users together keep half of its share. Further requests are served as well, but their connections make room first.
- A change of the trusted proxies applies to new connections, without a restart. Open ones stay open.
- Keep the limit for open files high, above all with a reverse proxy: with a small one, few connections are enough to disturb others behind the same address. To raise it, run `sudo systemctl edit halvo.service`, add `LimitNOFILE=524288` below `[Service]`, and restart the service. If a proxy needs more connections, use a larger number, up to 1048576 on a usual Linux system.

## Running halvo commands from a shell

`halvo.service` gets the database URL and the master key from systemd (`LoadCredential=`). A command started from a shell has no `$CREDENTIALS_DIRECTORY`, and `halvo.env` holds no database URL. Every `halvo` command that reads configuration then uses the installer's credential directory `/etc/halvo/credentials` itself, if it can open it: that is root on a package install, so run these commands with `sudo`:

```sh
sudo halvo doctor
sudo halvo recovery init
sudo halvo node list
```

The files are checked by the same rule as systemd's credentials. An explicit `CREDENTIALS_DIRECTORY` still wins. As another user the directory stays closed, and the commands stop with `config: HALVO_DATABASE_URL is not set (or HALVO_DATABASE_URL_FILE, or the credential database-url)`. `sudo halvo migrate` from a root shell also reads the owner login there, as the installer does.

In the Compose deployment the container already has `CREDENTIALS_DIRECTORY=/run/secrets`: `docker compose exec panel /usr/bin/halvo doctor`.

`halvod` commands need nothing extra: `sudo halvod doctor` reads `/etc/halvo/halvod.env` and the daemon's state directory.

## Instance settings from the environment

The panel's public origin is `app.public_url`, stored in PostgreSQL and editable as **Public panel URL** under **Settings → General**. The installer writes `HALVO_INITIAL_PUBLIC_URL` only as a one-time seed; existing DB values take precedence. `HALVO_PUBLIC_URL` instead overrides and locks the field. URL consumers reload committed changes without a restart. See [TLS and domains](tls-and-domains.md#setting-the-domain) for certificates and existing passkeys.

Every instance setting (`app.name`, `mail.host`, `auth.mfa_required`, `security.trusted_proxies`, …) has a variable, for example `HALVO_AUTH_MFA_REQUIRED=admins`. A value in `halvo.env` or the environment **locks** the setting: **Settings** shows it read-only with the badge **Set by the environment** (**Aus der Umgebung**) until the line is removed. Use this for settings you manage centrally; otherwise change them there. [Instance settings](settings.md) explains every setting. The list with types, defaults and ranges is in the [reference](reference/config.md#instance-settings-set-from-the-environment).

## Daemon flags

Every flag of `halvod enroll|run|doctor|uninstall` has a `HALVOD_*` form: `--servers-dir` is `HALVOD_SERVERS_DIR`, `--mount-root` (repeatable) is `HALVOD_MOUNT_ROOT=/srv/a,/srv/b`. The installer writes `HALVOD_RELEASE_URL`, the TLS lines and, for a custom data directory, `HALVOD_SERVERS_DIR`. Per-invocation flags (`--json`, `--probe`, `--quick`, `--purge`, `--force`, `--token`, `--env-file`) have no environment form. All of them are in the [daemon table](reference/config.md#daemon-etchalvohalvodenv).

Most flags are explained where they matter. These have no page of their own:

| Flag | Default | Meaning |
|---|---|---|
| `--allowed-image-prefix`, `--allowed-image` | see `halvod run -h` | From where the node may take images. A prefix ends with `:` or `/`. Naming one replaces all default prefixes, so repeat those you want to keep. `--allowed-image` allows a single image that is already on the node. |
| `--image-max-compressed` | 4 GiB | The largest image the node downloads. |
| `--container-uid`, `--container-gid` | 988 | The user and group that game servers run as. Do not change them on a node that has servers. |
| `--search-skip` | `node_modules`, `.git`, `cache`, `logs` | Directories the file search skips. Naming one replaces the list. |
| `--cpu-burst`, `--installer-memory`, `--log-max-size`, `--log-max-file` | on, 1024 MiB, 10 MiB, 3 | See [Daemon settings](nodes.md#daemon-settings). A flag wins over the value in the panel. |
| `--restic-path` | `/usr/lib/halvo/restic` | The restic program that comes with the package. |

`--volume-dir` names the old loop volumes and is only read to migrate them. `--docker-root-dir` is for development.

### Directories behind a symlink

`--state-dir`, `--servers-dir`, `--backups-dir`, `--install-log-dir` and `--update-dir` may be symlinks or lie behind one, for example to keep the servers on a data disk. On a node without servers:

```sh
sudo systemctl stop halvod.service
sudo mkdir -p -m 0700 /mnt/data/halvo/servers
sudo rmdir /var/lib/halvod/servers
sudo ln -s /mnt/data/halvo/servers /var/lib/halvod/servers
sudo halvod doctor
sudo systemctl start halvod.service
```

`rmdir` refuses a directory that still holds servers.

`halvod` follows the links once, when it starts, and from then on works with the real path. A link you change later counts from the next start. `sudo halvod doctor` shows both paths in the check `directories`, for example `--servers-dir /var/lib/halvod/servers → /mnt/data/halvo/servers`.

The start fails and names the path if

- a link belongs to another user than root, or lies in a directory that belongs to another user or that others can write to;
- a directory above the real directory belongs to another user, or others can write to it, because they could put another directory in its place (a sticky directory such as `/tmp` is accepted here if the next directory belongs to root);
- more than 8 links follow each other, or a link leads to nothing;
- a link leads to `/proc`, `/sys` or `/dev`;
- the real directories would overlap where servers write, for example the state directory inside the servers directory or around a `--mount-root`. This also counts when a bind mount hides it;
- the real directory does not pass the [checks for every data directory](troubleshooting.md#node-data-directory-permissions) or is read-only for the service.

The message names the path, the reason and what to do. Only directories behind a link are checked this strictly. For `--install-log-dir` and `--update-dir` without a link, and for an overlap that only a mount makes, `halvod` starts and `halvod doctor` warns.

`--mount-root` and `--mount-staging-dir` must be real directories without a link.

The installed `halvod.service` does not restrict the file system. If you added a drop-in with `ProtectSystem=`, `ProtectHome=` or similar settings, the service may not see the target or may not write to it. Run `sudo systemctl edit halvod.service`, remove that setting and restart the service. If you want to keep a setting that only makes the directory read-only, add `ReadWritePaths=/mnt/data/halvo/servers` below `[Service]` instead. Admin mounts do not work while such a setting is active ([`mount_namespace`](doctor.md#halvod-doctor)). If the disk is not mounted at boot yet when `halvod` starts, add `RequiresMountsFor=/mnt/data` below `[Unit]`.

#### Check the links before an update

`halvod` 1.0.0-beta.1 followed a link to the state, backups, install-log or update directory without most of these checks. A newer version refuses some setups that run today, for example:

- a link in a directory with mode `0775`, even if that directory belongs to root;
- a link in a user's home directory, or one that leads into it: the user could replace the link or the directory;
- a state directory that leads to `/data` while `--mount-root` is `/data/mounts`: servers with such a mount would write inside the state directory.

If none of the directories is behind a link, nothing changes for you. Otherwise look at every directory you set in `/etc/halvo/halvod.env`, and at the defaults, before you update:

```sh
sudo namei -l /var/lib/halvod /var/lib/halvod/servers /var/lib/halvod/backups /var/lib/halvod/install-logs
```

The output has one line for each directory and link on the way:

```text
drwxr-xr-x root root     halvod
lrwxrwxrwx root root     servers -> /mnt/data/halvo/servers
drwxr-xr-x root root       /
drwxr-xr-x root root       mnt
drwxrwxr-x root root       data
```

1. For a path with a link (a line that starts with `l`), every line must name `root` as the owner. Change it with `sudo chown -h root PATH`, or move the link or the data to a directory of root.
2. No line of such a path that starts with `d` may give the group or others a `w`, as `data` does above. Take it away with `sudo chmod go-w /mnt/data`.
3. No `--mount-root` may contain one of the real directories or lie inside one. Move it, for example to `/srv/halvo/mounts`.

If you miss something, an update from the panel is undone by itself: the new daemon does not start, and after about 5 minutes the previous version runs again. Game servers keep running meanwhile. After an update with `node.sh` the daemon stays off until the path is fixed; the journal (`journalctl -u halvod.service`) and `sudo halvod doctor` name it.

### Time zone of servers

A server container gets its time zone in the variable `TZ`. The first of these that is set counts:

1. the server's own time zone (**Time zone** (**Zeitzone**) on its tab **Startup**, or when you create it);
2. `--timezone` of `halvod`;
3. **Time zone of the servers** (**Zeitzone der Server**) in the section **Daemon** of the node's page in the panel, which cannot be changed there while `--timezone` or `--no-remote-settings` is set;
4. the time zone of the host.

A change applies from the next start of a server. Installers always run in the time zone of the node: they skip the first step.

Halvo sets only this variable and mounts no file into the container. What a program makes of it depends on the program and the image:

- Java and Node.js bring their own time zone data and need nothing from the image.
- Programs that use the C library, for example `date`, read `/usr/share/zoneinfo` of the image. An image without it (many small ones) shows UTC to them. The server starts all the same.

The daemon looks a server's own time zone up in the time zone data of the host before it starts the server. A name that is not there fails the start with `daemon_timezone_unknown`. A host without the package `tzdata` knows only `UTC`.

### Registry credentials

A node that pulls images from a private registry gets a Docker-format credentials file (`{"auths": {"<registry prefix>": {"auth": "<base64 user:password>"}}}`, mode `0600`, at most 64 KiB and 64 entries). Hand it to the daemon as a systemd credential with a drop-in (`sudo systemctl edit halvod.service`):

```ini
[Service]
LoadCredential=registry-auth:/etc/halvo/credentials/registry-auth
```

or set `HALVOD_REGISTRY_AUTH_FILE` to its path. The longest matching prefix wins.

## Logs

- Both services log to journald: `journalctl -u halvo.service`, `journalctl -u halvod.service`. Size journald's storage with `SystemMaxUse=` in `/etc/systemd/journald.conf`.
- The panel also writes its own log files to `/var/log/halvo` (`HALVO_LOG_DIR`), shown under **System → Panel logs** (**Panel-Protokolle**).
- `--log-level`/`HALVO_LOG_LEVEL` and `HALVOD_LOG_LEVEL` take `debug`, `info`, `warn` or `error`. The instance setting `app.debug` raises the panel to `debug`.
- The console output of game servers stays with Docker, 3 files of 10 MiB per server. Change this in the [daemon settings of the node](nodes.md#daemon-settings) or with `--log-max-size` and `--log-max-file`.
- A host without journald can let the daemon write rotated JSON lines itself: `HALVOD_LOG_FILE=/var/log/halvod.json` (50 MiB × 5 files).
- Logs never contain secrets, tokens or request bodies (S-13).
