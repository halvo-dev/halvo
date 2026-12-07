# ADR-0035: Docker userland proxy is switched off on nodes that Halvo installs fresh

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-3)

## Context

With Docker's default `userland-proxy: true`, every published port gets its own `docker-proxy` process. It sits in the data path for traffic over loopback and from other Docker networks; external traffic is handled by kernel DNAT. The CIS Docker Benchmark (2.16) requires the userland proxy to be disabled. Wings does not touch the Docker configuration, so nodes run with the default.

For Halvo, switching it off is both a hardening and a performance measure (fewer processes, no user-space copy for hairpin and loopback traffic).

## Decision

- The node installation script sets `"userland-proxy": false` in `/etc/docker/daemon.json` on **freshly installed Docker**, in the same step as userns-remap (ADR-0028). The operator can switch it back on.
- On **existing Docker installations**, Halvo does not change the configuration. `halvo doctor` reports the setting and explains how to change it.
- The daemon reports the setting to the panel; the panel shows it per node.
- For Velocity → backend on the same node, halvod provides the backend's address on the Halvo bridge (for example as an egg variable), so this traffic needs neither docker-proxy nor hairpin NAT.

## Rejected alternatives

- **Enforce on all nodes:** would change the behavior of third-party containers on existing hosts.
- **Keep the Docker default:** one process per port, CIS 2.16 stays open, same behavior as Wings.

## Consequences

- Access to published ports via `127.0.0.1` on the host then relies on Docker's iptables rules (`route_localnet`); tests in M1/M3 cover loopback allocations (D-DOCK-06) with the proxy off.
- Part of the benchmark from ADR-0033 (Velocity → backend latency).
