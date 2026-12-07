# ADR-0021: Installation with one command and a web wizard; the panel runs natively with PostgreSQL from PGDG

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (requirement in the chat, "extremely important"; decision card E-08)

## Context

With Pterodactyl and Pelican, the operator has to set up PHP, Composer, a web server, MySQL/MariaDB, Redis, cron and a queue service beforehand; on every node, Wings with Docker and a config file comes on top. Jonas: "It is extremely important to me that [Halvo's] installation and configuration process becomes considerably simpler than that of Pterodactyl/Pelican. Ideally, the installation should work via a single Bash command followed by a setup wizard on the web." Details: `docs/architecture/09-installation.md`.

## Decision

- **Panel:** a single command (`curl … | sudo bash`) checks the system, installs missing dependencies itself and starts the panel. After that, a **setup wizard in the browser** guides through the setup (setup code, domain with automatic TLS, admin, mail, recovery key, backup target, optionally "this server is also a node", eggs).
- **Node:** also one command with a one-time token that the panel displays; Docker and the daemon are installed and enrolled automatically.
- The operator has to **preinstall no packages and edit no file**.
- The panel runs **natively** as a systemd service from a signed `.deb`; PostgreSQL 18 comes from the official PostgreSQL APT repository (PGDG). Docker Compose remains a documented second path.

## Rejected alternatives

- **Container with Compose stack as the default:** uniform environment, but Docker also on pure panel hosts and an additional host service for self-update.
- **Both equal, the script asks:** double tests and support.

## Consequences

- Simple installation is an explicit differentiator of v1 (alongside quality and security, ADR-0004).
- Acceptance criterion (proposal): on a fresh Ubuntu LTS VM, a Paper server runs in under 10 minutes without editing a file; checked as an E2E test on a fresh VM.
- Self-update with rollback (P-BASE-07) works on the native path without a Docker socket.
- A signed APT repository and an own download domain for the script are needed (the domain is tied to the trademark question, ADR-0016). *(Amended 2026-11-24 by SPEC-0012 D31, no decision change: v1 publishes no APT repository; the installer and the self-update download minisign-signed release artifacts (`.deb`, binary tarball) and install the verified local file. The own download domain is still needed.)*
- The script supports only the official matrix (Ubuntu 24.04/26.04, Debian 12/13, amd64/arm64) and otherwise aborts with a clear message.
