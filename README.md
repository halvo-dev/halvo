<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/halvo-icon-on-dark-256.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/brand/halvo-icon-on-light-256.png">
  <img alt="Halvo fox logo" src="docs/brand/halvo-icon-on-light-256.png" width="112">
</picture>

# Halvo

**Self-hosted game servers without the weekend of setup.**<br>
A web panel and a node daemon for Minecraft networks and other Docker-based game servers.<br>
One command to install, a setup wizard in the browser, signed updates with one click.

[Install](#install) · [Features](#features) · [Docs](docs/README.md) · [Operator guide](docs/operator/README.md) · [Security](SECURITY.md)

[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)
![Status: pre-1.0](https://img.shields.io/badge/status-pre--1.0-orange)
![Go](https://img.shields.io/badge/backend-Go-00ADD8)
![React](https://img.shields.io/badge/frontend-React-61DAFB)

</div>

> [!WARNING]
> Halvo is in public beta and working towards v1; there is no stable release yet. Please do not run it in production. [What v1 covers](#what-v1-covers) says what is planned and what is still missing.

## Why Halvo

Panels like Pterodactyl and Pelican made game server hosting accessible. Halvo keeps that model, a panel plus a daemon on every node, and changes the parts that hurt in practice:

- **Setup.** One script installs the panel with PostgreSQL. Domain, TLS, the first admin, backups and the first node are steps in a wizard in your browser.
- **Shared hosts.** Every server runs in its own container. On a fresh node, root inside a container is an unprivileged user on the host, and the kernel enforces disk quotas. Where a limit is only measured, the panel says so.
- **Updates.** Releases are reproducible and signed with a key that CI never holds. Panel and nodes check every download against keys built into the binary, and you can roll an update back.
- **Backups.** Each server gets an encrypted, deduplicated restic repository, optionally on an append-only target. 24 recovery words open your backups even when the panel and its database are gone.

## Features

<table>
<tr>
<td width="50%" valign="top">

**For players and server owners**

- Live console with command history, power controls and a clear crash summary
- File manager and SFTP with host key fingerprints
- Backups and restores, with a comparison and a safety backup before you restore
- Subusers with fine-grained permissions
- Schedules, databases and an activity log
- UI and mails in 32 languages (English and German are reviewed, the others are machine translations and say so), light and dark mode, and a high-contrast theme

</td>
<td width="50%" valign="top">

**For admins and hosters**

- Paper, Vanilla and Velocity eggs included; import Pterodactyl and Pelican eggs (PTDL and PLCN), [with limits in the beta](#importing-eggs-in-the-beta)
- Velocity networks with private bridge addresses between servers on a node
- Nodes with quota modes, resource limits and transfers between nodes
- Two-factor authentication with TOTP, email codes or passkeys
- Mail notifications and webhooks
- `halvo doctor` and `halvod doctor` for diagnostics, error codes with fixes

</td>
</tr>
</table>

## What v1 covers

The goal for v1 is every feature that a user or an admin can see in Pelican 1.0 and Pterodactyl 1.x ([ADR-0046](docs/decisions/0046-v1-scope-full-visible-parity.md)). The [parity list](docs/parity/v1-parity-list.md) names each feature and [the parts that are still being built](docs/parity/v1-parity-list.md#still-being-built). The largest of those is an API that existing Pterodactyl and Pelican clients can use; today Halvo has only its [own REST API](docs/operator/api.md).

These are not part of v1:

- **Plugins and themes.** Halvo has no plugin system.
- **Moving an existing installation.** Halvo cannot take over the panel data, nodes or backups of a Pterodactyl or Pelican installation. You set up your servers in Halvo anew. Of the old installation, you can import only the eggs.
- **Wings nodes.** Halvo has its own daemon and does not work with Wings.
- **Transfers over shared storage.** A transfer always copies the files, also between nodes that share a storage.

The [roadmap](docs/roadmap-after-v1.md) says which of these are planned for later.

### Importing eggs in the beta

The beta starts every server without a shell. An egg whose startup command needs one, for example for `&&`, pipes or `$(...)`, cannot run in it, and neither can an install script that installs packages. A sandboxed shell mode for these eggs is still being worked on and cannot be used yet. The same goes for eggs that inherit from another egg. The import preview lists what it could not translate, so read it before you confirm.

## Install

On a fresh Ubuntu or Debian server, install the public beta:

```bash
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta
```

Then open the address the installer prints and follow the setup wizard. Add game server hosts with `node.sh`; the panel shows the exact command for each node. The short address `https://get.halvo.dev/install.sh` always points to the latest stable release and works once there is one.

<details>
<summary><b>Verify the installer before you run it</b></summary>

<br>

The installer is signed with the Halvo release key (minisign). The public keys are listed in [docs/release/release-keys.md](docs/release/release-keys.md).

```bash
curl -fsSLO https://get.halvo.dev/channels/install.sh &&
curl -fsSLO https://get.halvo.dev/channels/install.sh.minisig &&
minisign -Vm install.sh -P '<Halvo release public key>' &&
sudo bash install.sh --channel beta
```

</details>

Docker Compose, TLS options and node setup are covered in the [installation guide](docs/operator/install.md).

## How it fits together

```text
   Browser ──────────────► halvo  (panel + CLI, PostgreSQL)
      │                       ▲
      │ console, files, SFTP  │ outbound connection from each node
      ▼                       │
   halvod  (node daemon) ─────┘
      │
      ▼
   Docker containers: one per game server
```

- **`halvo`** is the panel and the admin CLI. It runs on one host next to PostgreSQL.
- **`halvod`** runs on every host with game servers. It connects out to the panel, so nodes need no inbound port for the panel. Browsers talk to the node directly for the console, files and SFTP.
- One machine can run both.

## Documentation

| I want to… | Read |
|---|---|
| install and run Halvo | [Operator guide](docs/operator/README.md) |
| set up a Velocity network | [Velocity networks](docs/operator/velocity-network.md) |
| understand backups and recovery | [Backups and recovery](docs/operator/backups.md) |
| harden a production host | [Security hardening](docs/operator/security.md) |
| look up an error code | [Troubleshooting](docs/operator/troubleshooting.md) |
| read the design and threat model | [docs/](docs/README.md) |

## Development

You need Go (version in `go.mod`), Node.js (version in `.nvmrc`) with pnpm, [Task](https://taskfile.dev) and Docker.

```bash
task web:install   # frontend dependencies from the lockfile
task build         # web app, panel (halvo) and daemon (halvod) into bin/
task lint          # linters and repository checks
task test          # unit and integration tests (needs Docker)
```

Read [CONTRIBUTING.md](CONTRIBUTING.md) before your first pull request. The rules for contributors and coding agents are in [AGENTS.md](AGENTS.md).

## Security

Halvo runs code from many tenants on shared hosts, so security reports get priority. Please report vulnerabilities privately as described in [SECURITY.md](SECURITY.md), not in a public issue.

## License

Halvo is free software under the [GNU Affero General Public License v3.0](LICENSE). Contributions are accepted under a Contributor License Agreement (ADR-0015).
