# Installation

Halvo installs with one command per host (ADR-0021). The panel host gets PostgreSQL and the panel; every node gets Docker and the daemon. Docker Compose is a second, documented way to run the panel. For nodes, use the node script: `halvod` then runs as a service of the host. There is also an image of `halvod` with [a Compose recipe](docker-daemon.md), for hosts on which you want to install nothing but Docker.

The script sources and their tests live in `deploy/install/` ([details](../../deploy/install/README.md)) and `deploy/compose/` ([details](../../deploy/compose/README.md)).

## Requirements

| | Panel host | Node |
|---|---|---|
| Operating system | Ubuntu 24.04 or 26.04, Debian 12 or 13 | the same |
| Architecture | amd64 or arm64 | the same |
| Init and cgroups | systemd, cgroup v2 (the script aborts with the fix otherwise) | the same |
| Memory | at least 1 GiB | at least 2048 MiB (`halvod doctor` check `memory`) |
| Disk | at least 5 GiB free | the game servers' data; see [Nodes](nodes.md#data-directory) |
| Ports | 80 and 443 free, or `--http-port`/`--https-port` | see [Security hardening](security.md#firewall-ports) |
| Docker | not installed on a panel-only host | installed by the script if absent; an existing Docker must be 29.4.3 or newer (`halvod` refuses to start otherwise; threat T-C02, CVE-2026-31431); Docker from snap is refused |

The operator installs nothing beforehand. Both scripts need root.

The panel in one command (the browser wizard does the rest). Until the first stable release, install the newest public beta:

```sh
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta
```

From the first stable release on, the short form installs the latest stable version. Before that its address answers 404:

```sh
curl -fsSL https://get.halvo.dev/install.sh | sudo bash
```

`https://get.halvo.dev` redirects to the GitHub Release assets of `halvo-dev/halvo` (ADR-0041); the scripts follow those redirects only to GitHub's hosts and verify everything they install with the Halvo release keys.

The fresh-install acceptance target is a usable panel within two minutes
and the first Paper server reachable over TCP within five minutes of the
install command, on a fresh system with a 100 Mbit/s class connection and
low host load (SPEC-0012 D59, D60). The release candidate's fresh-VPS run
records both times and its hardware, storage, resources, link and load in
the RC-INSTALL-BUDGET row of the maintainers' release checklist.
The panel's 120-second limit is hard; Jonas has made the 300-second Paper
target nonblocking for release for now. The nested fresh-VM test uses a
900-second Paper regression ceiling, which is not the performance target.
Both installers print phase durations and
record them in their install logs without credentials. Package mirrors,
image downloads and Paper's first world generation affect the total time.

## Verify the script first (recommended)

Piping `curl` into `bash` trusts TLS to the download host. To check the script's signature before it runs, download it with its minisign signature and verify it with the Halvo release key:

```sh
HALVO_VERSION='<version>'
HALVO_CHANNEL=stable
HALVO_RELEASE_URL="https://get.halvo.dev/releases/$HALVO_VERSION"
HALVO_RELEASE_KEY='RWSc+2ki6hjjzXhiXUmAf6W/RVmIv8raYLcuok8Ntj66gHMIvLKe/giI'
curl --proto '=https' --proto-redir '=https' -fsSLo install.sh "$HALVO_RELEASE_URL/install.sh" &&
curl --proto '=https' --proto-redir '=https' -fsSLo install.sh.minisig "$HALVO_RELEASE_URL/install.sh.minisig" &&
minisign -Vm install.sh -P "$HALVO_RELEASE_KEY" &&
sudo bash install.sh --channel "$HALVO_CHANNEL" --version "$HALVO_VERSION"
```

Install `minisign` for this optional check (for example
`sudo apt-get install minisign` on Ubuntu/Debian). Replace `<version>` with
the release you install and set `HALVO_CHANNEL=beta` for a prerelease.
`HALVO_RELEASE_KEY` is the Halvo release public key
with key ID `CDE318EA2269FB9C`, the key built into `halvo` and `halvod` and
listed in [Release keys](../release/release-keys.md). Before you trust it,
compare it with a copy from a channel independent of the download host, for
example `internal/shared/release/keys.go` in the repository on GitHub. When a
release announces a key rotation, use the key that announcement names. The
`&&` chain stops before execution if either download or verification fails.
For a node, replace every `install.sh` in the block with `node.sh` and pass
the node options to `sudo bash node.sh`.

Each release publishes both scripts with `.minisig` (standard minisign) and
`.sigs` (the index signature format) sidecars, made outside CI with the same
release key as the index. See [the signature layout](../release/install-script-signatures.md)
for publication and key rotation.

The scripts only define functions; the last line starts them, so a truncated download does nothing. Whatever path you choose, the scripts themselves verify every package against the signed release manifest before installing it, and add no Halvo APT repository. With `cosign` installed, `--verify-sigstore` also checks the package's Sigstore provenance; `docs/release.md` shows the manual `cosign verify-blob` and `gh attestation verify` commands.

A build without production release keys refuses with `release_keys_missing` before it changes anything.

## Panel

### Install a prerelease

Betas and release candidates are published to the `beta` channel. This
installs the newest one; the command stays the same for every beta:

```sh
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta
```

To install a particular version, name it in the address and the options:

```sh
curl -fsSL https://get.halvo.dev/releases/1.0.0-beta.1/install.sh | sudo bash -s -- --channel beta --version 1.0.0-beta.1
```

The short `install.sh` URL tracks the latest stable release and is
unavailable before the first stable release. A beta does not yet have every feature of Pelican and
Pterodactyl; its release notes list the known gaps. You do not need to pass
anything extra for the nodes: the node install command the panel shows
already carries the panel's channel and version ([Node](#node)). A fresh package install sets the panel's
initial update channel to the selected channel. You can change it later in
Settings. For the first stable update, follow [Moving from beta or RC to stable](updates.md#moving-from-beta-or-rc-to-stable).

### Installer options

```sh
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta [--https-port 443] [--http-port 80] [--public-url https://panel.example.com] [--acme-email ops@example.com]
```

`--help` lists every option (`--release-url`, `--channel stable|beta`, `--version`, `--verify-sigstore`, `--open-firewall`). The script:

1. checks the system and refuses with the reason (unsupported OS, architecture, cgroup v1, too little RAM or disk, busy ports);
2. downloads and verifies the signed channel index, manifest and `halvo` package;
3. writes `/etc/halvo/halvo.env` and `/etc/halvo/update.env` once, before the package is installed (never overwritten later);
4. installs PostgreSQL 18 from the PostgreSQL project's repository (key pinned in the script) together with the verified panel package in one APT transaction on a fresh host;
5. creates two database logins and their credential files in `/etc/halvo/credentials/`: `halvo_owner` (owns the schema, used only by `halvo migrate`) and `halvo` (runtime, no `CREATEROLE`), then runs `halvo migrate` and starts `halvo.service`;
6. checks an active `ufw` or `firewalld` for the panel's HTTPS and HTTP ports and prints the exact allow commands for any that are blocked; with `--open-firewall` it runs them and verifies the result ([Firewall](security.md#ufw-and-firewalld));
7. prints the setup URL, the one-time **setup code** and the certificate fingerprint to the terminal only (never to the log), and names the two terminal steps of the wizard, `halvo recovery init` and `halvo master-key export --out FILE`. Run them with `sudo`: as root they read the database URL and the master key from `/etc/halvo/credentials` ([Running halvo commands from a shell](configuration.md#running-halvo-commands-from-a-shell)).

The install log is `/var/log/halvo-install.log`; it holds no secret.

What `install.sh` writes into `/etc/halvo/halvo.env`:

```sh
HALVO_LISTEN=:443
HALVO_HTTP_LISTEN=:80
HALVO_TLS_AUTO=true
HALVO_UPDATE_BASE_URL=https://get.halvo.dev
HALVO_INITIAL_UPDATE_CHANNEL=stable      # the selected channel on a fresh install
HALVO_INITIAL_PUBLIC_URL=https://203.0.113.7 # --public-url, else the first IPv4 address; seeds the DB once
HALVO_ACME_EMAIL=ops@example.com            # only with --acme-email
```

The initial URL seeds the database setting `app.public_url` once. The wizard replaces it after obtaining an ACME certificate for a domain; without a domain it stays unchanged. Later starts and installer reruns keep the stored value. `HALVO_PUBLIC_URL`, if explicitly set, overrides and locks the field. `HALVO_TLS_AUTO=true` makes the panel serve a self-signed certificate until the wizard sets a domain, then an ACME certificate ([TLS and domains](tls-and-domains.md)).

Next: open the printed URL and follow the [setup wizard](setup-wizard.md).

### Re-running the script

To repair a package installation, pass its installed release with
`--version` and select the channel that published it. This keeps the panel
package, configuration, working credentials and data, and repairs missing
installation prerequisites. An unpinned rerun selects the channel's latest
release. If the requested version differs from the installed package, the
installer exits before changing packages, services or the database. Start
an upgrade on the [Updates page](updates.md#panel-update-package-install),
or undo the last update with [`sudo halvo update rollback`](updates.md#rollback).
If the first install stopped after installing the package, use the
`--channel` and `--version` values printed by the refusal to finish setup.

## Node

The panel's install command downloads the script for the installed panel
version and pins that version and its publishing channel (`beta` for a
prerelease, `stable` otherwise). On a `1.0.0-beta.1` panel it reads
`https://get.halvo.dev/releases/1.0.0-beta.1/node.sh` and passes
`--channel beta --version 1.0.0-beta.1`, so copy it as shown. Reading the installed version
information requires `admin.updates.read`. The `halvod enroll` command
remains available for a node that already has the daemon installed.

Create the node in the panel under **Infrastructure → Nodes** with **Add a node** (**Knoten hinzufügen**), or in the wizard's **This server as a node** (**Dieser Server als Knoten**) step. After **Create node** the dialog shows the exact install command for that node, the enrollment token and the `halvod enroll` command, once ([Adding a node](nodes.md#adding-a-node)). The enrollment token is valid for 1 hour and works once; **New enrollment token** on the node's card issues a new one. From a shell on the panel host, `halvo node create --name NAME --public-url https://node1.example.com:8443` prints a token once, and `halvo node token NODE_ID` issues a new one (run them as shown in [Configuration](configuration.md#running-halvo-commands-from-a-shell)).

Put the token into a file only root can read and run the script on the node:

```sh
sudo sh -c 'umask 077; cat > /root/halvo-token'    # paste the token, then press Ctrl-D
HALVO_VERSION='<version>'    # the panel's version, for example 1.0.0-beta.1
curl -fsSL "https://get.halvo.dev/releases/$HALVO_VERSION/node.sh" | sudo bash -s -- --channel beta --version "$HALVO_VERSION" \
  --panel https://panel.example.com --token-file /root/halvo-token \
  [--fingerprint <sha256>] [--public-host node1.example.com] [--tls-acme-domain node1.example.com | --tls-cert FILE --tls-key FILE] [--local] [--open-firewall]
```

For a stable panel version pass `--channel stable`. Without `--token-file` the script asks for the token on the terminal. `--token TOKEN` still works but shows the token to other users in `ps` for the whole run; the script warns.

| Option | Use |
|---|---|
| `--fingerprint SHA256` | The panel uses a self-signed certificate: give the fingerprint `halvo setup code` printed. The script compares it with the certificate the panel serves, refuses on a mismatch, and stores the certificate in `/etc/halvo/panel-trust/`. |
| `--local` | The panel runs on this server (the wizard's node step adds it). |
| `--public-host HOST` | The node's public IP or DNS name, used for the self-signed data-path certificate. The install command from the panel's **Add a node** dialog passes it. |
| `--tls-acme-domain NAME` / `--tls-cert`, `--tls-key` | A Let's Encrypt or your own certificate for the data path instead of a self-signed one ([TLS and domains](tls-and-domains.md#node-data-path-certificate)). `--tls-acme-domain` puts the node on port 443; [another port](tls-and-domains.md#lets-encrypt-on-another-port-than-443) is set in `halvod.env`. |
| `--servers-dir DIR` | Server data directory (default `/var/lib/halvod/servers`); written to `halvod.env` as `HALVOD_SERVERS_DIR`. It may be [a symlink](configuration.md#directories-behind-a-symlink). |
| `--docker-mode rootless` | Run Docker as an unprivileged user instead of root. Only on a server without Docker, and with some differences: [Rootless Docker](rootless.md). |
| `--open-firewall` | With an active `ufw` or `firewalld`, allow the data-path and SFTP ports instead of only printing the commands ([Firewall](security.md#ufw-and-firewalld)). |

The script:

1. checks the system like the panel script and refuses Docker from snap with the fix;
2. downloads and verifies the `halvod` package;
3. writes `/etc/halvo/halvod.env` once, sets up the data-path TLS (see above) and prints the self-signed certificate's SHA-256 fingerprint if it made one;
4. installs the verified daemon package, together with Docker CE in one APT transaction if Docker is absent, then runs `halvod setup-docker --fresh-install` (userland proxy off, userns-remap on; Docker restarts once). An existing Docker and its `/etc/docker/daemon.json` are never changed; `halvod doctor` shows its warnings instead. If a partial APT failure installed Docker, a retry still applies the fresh-Docker security settings;
5. enrolls the node with the token (`halvod enroll`, the token reaches it only through a `0600` file);
6. starts `halvod` and checks an active `ufw` or `firewalld` for the data-path and SFTP ports: it prints the exact allow commands for any that are blocked, or with `--open-firewall` runs them and verifies the result ([Firewall](security.md#ufw-and-firewalld));
7. waits up to 120 seconds until `halvod` is ready, then runs `halvod doctor` and prints the result, also when `halvod` did not become ready. Some checks need the running daemon, for example whether servers can use its network. A failed check ends the script with an error; warnings do not. The node's page in the panel shows most of these checks under **Checks** (**Prüfungen**).

The script never formats a device. When the data filesystem cannot enforce disk quotas it prints the commands for a dedicated volume ([Nodes](nodes.md#quota-modes)). On a host you share with other tenants, check that the limits are hard before you sell servers on it: [Shared hosts: check that disk limits are hard](security.md#shared-hosts-check-that-disk-limits-are-hard). The log is `/var/log/halvo-node-install.log`.

If the self-signed data-path certificate is used, every browser must trust it once before the console and file manager work: see [one-time browser trust](tls-and-domains.md#one-time-browser-trust).

A re-run keeps the enrollment, Docker, `halvod.env` and an existing TLS setting.

## Docker Compose (panel only)

The second, documented install path for the panel (`deploy/compose/`). It runs PostgreSQL 18 (pinned by digest), a one-shot `migrate` service and the panel.

```sh
sudo ./init.sh                 # writes ./secrets/ once (0400): DB passwords, both database URLs, master.key
cp env.example .env            # required: set HALVO_PUBLIC_URL
docker compose up -d
docker compose exec panel /usr/bin/halvo setup code
```

- `HALVO_PUBLIC_URL` is **required**: `docker compose up` refuses to start without it. The other lines of `env.example` are optional: `HALVO_IMAGE` (with the digest of the image, see [Updates](updates.md#docker-compose)), `HALVO_HTTPS_PORT` and `HALVO_HTTP_PORT` (host ports, default 443 and 80), `HALVO_ACME_EMAIL`.
- `env.example` documents `HALVO_DATABASE_OWNER_URL=` without a value. Never give it one: the owner URL is `./secrets/database-owner-url`, mounted only into the `migrate` service.
- Keep a copy of `./secrets/master.key` offline. Nothing secret is in `compose.yaml`, `.env` or the environment.
- The image sets `HALVO_DEPLOYMENT=compose`: the panel never updates itself; see [Updates](updates.md#docker-compose).
- If the first start failed (for example `./secrets/` was missing), PostgreSQL initialised its volume without the Halvo logins. On a fresh install only: `docker compose down -v`, `sudo ./init.sh`, `docker compose up -d`.
- On a Docker with `userns-remap`, `init.sh` gives the secret files the shifted host IDs of the containers' users. Run it again after you turned `userns-remap` on or off; Docker then uses another data directory, so move the volumes first ([details](../../deploy/compose/README.md#docker-with-userns-remap)).

Nodes for a Compose panel are installed with `node.sh` as above. The other way is [the daemon in a container](docker-daemon.md).

## Troubleshooting

Both scripts check the package manager before their first `apt-get` and before they change anything.

**`another package manager ... is running; waiting`.** Right after the first boot, `unattended-upgrades` often holds the dpkg lock. The script waits up to 10 minutes for it, and every later `apt-get` waits for the lock as well. If the lock is still held after that, the script stops with `dpkg_locked`: wait until the named process has finished (`ps -p <pid>`) and run the script again.

**`an earlier dpkg run was interrupted (dpkg_interrupted)`.** `/var/lib/dpkg/updates/` holds journal files of an unfinished dpkg run, so `apt-get` cannot install anything. The script stops without changing anything; it never repairs dpkg itself. Fix:

```sh
sudo dpkg --configure -a
```

Then run the install command again. If `dpkg --configure -a` fails with `parsing file /var/lib/dpkg/updates/0091` (or another number) and those files contain only zero bytes, the provider's server image is broken: the script says so when it finds such files. Reinstall the server from a different image, or ask the hosting provider for a fixed one.
