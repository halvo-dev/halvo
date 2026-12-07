# ADR-0025: Nodes are officially supported only with cgroup v2

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-06)
- **Resolves:** open item from ADR-0008 ("Officially supporting only cgroups v2 is the obvious choice, but not yet decided")

## Context

cgroups are the kernel feature through which Docker enforces the servers' resource limits (RAM, CPU, IO, PIDs) and through which the daemon reads live values. Docker Engine 29 has deprecated cgroup v1 (support until at least May 2029); Ubuntu 26.04 LTS blocks upgrades of systems that still use v1. All supported LTS distributions use v2 by default. Details: `docs/architecture/03-daemon.md` §2.

## Decision

The Halvo Daemon officially supports only hosts with **cgroup v2** (unified hierarchy). The installation script and the daemon check this at startup and abort on v1 systems with a clear message and a hint on how to fix it.

## Rejected alternatives

- **Support v1 and v2:** old systems run too, but two code paths for limits and stats and double tests.

## Consequences

- One code path; stats can be read directly from cgroup v2 files.
- Operators with systems deliberately switched to v1 have to switch back; `halvo doctor` explains how.
