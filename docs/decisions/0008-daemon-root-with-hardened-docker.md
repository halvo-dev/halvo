# ADR-0008: Daemon runs as root with normal, hardened Docker; runtime interface from the start

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 6"; runtime interface adopted as a recommendation from the Pelican Wings analysis)

## Context

Wings runs as root and talks to the normal Docker daemon. According to the guardrails (04), rootless is not automatic, because resource limits need cgroups v2 and systemd delegation. Only Ubuntu/Debian LTS are officially supported. Pelican Wings added an interface for other runtimes (Kubernetes) after the fact; the analysis recommends providing such interfaces from the start (`analyses/pelican-wings/w1-server.md` §7, `w4-system.md` §7).

## Decision

- The Halvo Daemon runs as **root** and uses the **normal Docker daemon**.
- The containers are **hardened** at least to Wings level: read-only rootfs, `no-new-privileges`, capabilities largely dropped, non-root container user, PID, memory, CPU and IO limits, `/tmp` as tmpfs.
- Container runtime, installer and scheduler sit behind Go interfaces from the start. In v1 there is only the Docker implementation.
- Rootless Docker may be evaluated later as a second supported configuration.

## Rejected alternatives

- **Own user + Docker group:** looks more secure, hardly is (the Docker group is practically root).
- **Rootless Docker:** real separation from the host, but cgroups v2 required, port and network quirks, more support.

## Consequences

- A bug in the daemon hits the whole host. Security-critical code (file system sandbox, archive extraction, config parsers, SSRF, mounts) therefore needs tests as a quality gate and targeted review.
- Improvements over Wings that Halvo plans: denylist check centralized in one operation layer, check symlink targets on creation, no setuid/setgid/sticky via chmod, signed updates (see parity list, section "Known bugs").
- Officially supporting only cgroups v2 is the obvious choice (Ubuntu/Debian LTS have it by default), but not yet decided.
