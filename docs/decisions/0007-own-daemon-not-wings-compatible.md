# ADR-0007: Own Halvo Daemon in Go, not Wings-compatible

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 1")

## Context

Wings (MIT, Go) is the daemon of Pterodactyl and, as a fork, of Pelican. Being compatible would mean: remote API, JWT claims, websocket events, error messages and the server configuration format are a fixed contract. So far, an own Halvo Daemon was planned. The analyses show that Wings is advanced in terms of security (openat2/`os.Root`, SSRF protection at the socket level, container hardening), but has structural weaknesses (one node token for auth and JWT signing, denylist bypassable via symlinks, setuid via chmod).

## Decision

Halvo builds its own daemon ("Halvo Daemon") in Go. It is **not** compatible with Wings, neither with Pterodactyl Wings nor with Pelican Wings. Panel and daemon have their own contract that can be designed freely.

## Rejected alternatives

- **Wings-compatible, keep using Wings:** v1 much smaller, users who switch keep their nodes; in exchange, Halvo inherits the weaknesses and the CVE history of Wings and is bound in its security model.
- **Compatible first, own daemon with compatibility mode later:** fast start, double work on the contract.

## Consequences

- **Binding for agents:** recommendations in the Wings analyses to adopt something "1:1 for panel compatibility" (routing table, JSON fields, error messages incl. typos, websocket event names, download JSON keys, config paths `/var/lib/pelican/...`, `.pelicanignore`/`.pteroignore`) **do not apply to Halvo**. The behavior and the security logic are adopted, not the contract.
- Halvo has to build container lifecycle, console, file system sandbox, SFTP, backups, transfers and installer itself. This makes the daemon the most elaborate and most delicate part of v1.
- Users who switch have to set up their nodes again. A migration of Wings nodes is not part of v1 (already stated in 02).
- Wings code is MIT-licensed and may serve as a template with a license notice (see ADR-0015 on the question of what this means for Halvo's own license).
- See ADR-0008 (permissions and runtime interface) and ADR-0011 (trust model).
