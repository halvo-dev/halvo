# Halvo operator guide

This guide is for the person who installs and runs a Halvo panel and its nodes: installation, the first setup, TLS, nodes, backups, updates, diagnostics, removal and hardening. It describes Halvo v1 as built from this repository (SPEC-0015 D7). Commands that need root are shown with `sudo`.

Halvo has two programs:

- **`halvo`**, the panel and the administration CLI. It runs on one host with PostgreSQL (`halvo.service`).
- **`halvod`**, the node daemon. It runs on every host that runs game servers, next to Docker (`halvod.service`). One host can run both.

The daemon connects outbound to the panel (ADR-0019); browsers talk to the node directly for the console, the file manager and SFTP.

## Pages

| Topic | Page |
|---|---|
| Install the panel, a node, or the panel with Docker Compose | [Installation](install.md) |
| The setup wizard in the browser | [Setup wizard](setup-wizard.md) |
| Panel certificates, domains and the node's data-path certificate | [TLS and domains](tls-and-domains.md) |
| Every setting of the panel: name, mail, sign-in, limits, banners | [Instance settings](settings.md) |
| Users, roles, sign-in providers, captcha | [Users, roles and sign-in](accounts.md) |
| Creating servers, limits, transfers, database hosts | [Managing servers](servers.md) |
| Health checks, monitoring, logs, audit log, webhooks, maintenance commands | [Running the panel](operations.md) |
| Nodes and their settings, ports, quota modes, userns-remap, node maintenance | [Nodes and quota modes](nodes.md) |
| Run `halvod` in a Docker container instead of as a service: recipe, updates, removal | [The node daemon in a container](docker-daemon.md) |
| Docker as an unprivileged user: installation, conditions, differences, removal | [Rootless Docker](rootless.md) |
| Admin mounts and the network modes macvlan, host and custom, with the S-15 notes | [Mounts and macvlan](mounts-and-macvlan.md) |
| Importing and updating eggs, image names, start and stop times | [Eggs](eggs.md) |
| A Velocity proxy with Paper backends from the default eggs | [Velocity networks](velocity-network.md) |
| Backup targets, recovery words, the master key and restore drills | [Backups and recovery](backups.md) |
| Rebuild a lost panel host from the database dump, the master key and the configuration | [Panel disaster recovery](disaster-recovery.md) |
| API keys, externally managed accounts and console commands for billing systems and scripts | [API automation](api.md) |
| Billing modules, bots and scripts made for Pterodactyl or Pelican: keys, differences and limits | [Tools made for Pterodactyl or Pelican](api-compat.md) |
| Panel and node updates, maintenance mode and rollback | [Updates and rollback](updates.md) |
| Game servers after a restart of the host | [Cold boot](cold-boot.md) |
| `halvo doctor` and `halvod doctor` output | [Doctor output reference](doctor.md) |
| Removing Halvo | [Uninstall](uninstall.md) |
| What an error code means and what to do | [Troubleshooting by error code](troubleshooting.md) |
| The shared-host disk check, firewall ports, admin 2FA, trusted proxies and other hardening | [Security hardening](security.md) |
| Uploads of logs and diagnostics to a paste service, and telemetry: both opt-in | [Uploads and telemetry](integrations.md) |
| Env files, credentials, modes, precedence, daemon flags and logs | [Configuration](configuration.md) |

## Generated references

These pages are generated from the code by `task docs:ref` (`go run ./tools/docsref gen`); do not edit them by hand. Any task may regenerate them, also when its own change (a new variable, flag, command or error code) is what changed them. `task docs:check` (`go run ./tools/docsref check`) reports a page that no longer matches the code, a variable, flag or error code missing from it, a broken link or anchor, and a real host name or secret in an example:

- [CLI reference](reference/cli.md): every `halvo` and `halvod` command with its help output.
- [Configuration key reference](reference/config.md): every `HALVO_*` and `HALVOD_*` variable, every instance setting that can be set from the environment, and every `halvod` flag's environment form.
- [Error code reference](reference/errors.md): every API problem code with its HTTP status.

## Conventions

- Host names and addresses in examples are placeholders: `panel.example.com`, `node1.example.com`, and addresses from the documentation ranges such as `203.0.113.7`. The one real host the guide names is the Halvo download host `https://get.halvo.dev` (ADR-0041); `--release-url` and `update.base_url` can point elsewhere.
- No example contains a real token, password or key. Commands that print a secret (setup code, enrollment token, recovery words, master key) print it to the terminal or a file only, never to a log.
- CLI output, logs and API `detail` texts are English; the web interface comes in 32 languages, of which all but English and German are machine translations.
