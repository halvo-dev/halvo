# ADR-0047: Runtime and node parity under the isolation rules (2026-12-15)

- **Status:** accepted (2026-12-16: Jonas accepted the security points, the coordinator the rest under ADR-0046)
- **Date:** 2026-12-15
- **Proposed by:** Claude (TASK-0505, with SPEC-0017). Acceptance: Jonas for the points in "What Jonas accepts"; the coordinator for the rest under the delegation of ADR-0046.
- **Amends:** [ADR-0008](0008-daemon-root-with-hardened-docker.md), [ADR-0025](0025-cgroup-v2-only.md), [ADR-0027](0027-isolation-against-other-tenants.md), [ADR-0028](0028-user-namespaces-default-on-new-nodes.md). **Keeps:** [ADR-0019](0019-daemon-opens-control-channel-outbound.md), [ADR-0021](0021-one-command-install-panel-native.md), [ADR-0024](0024-release-signing-own-key-plus-sigstore.md).

## Context

ADR-0046 set the v1 bar at full visible parity with Pelican 1.0 and Pterodactyl 1.x. Thirteen runtime and node features of the reference projects conflict with earlier Halvo decisions: host and custom Docker network modes, mount targets outside `/mnt/`, rootless Docker, a daemon container image, a remote daemon configuration surface, the OOM-killer toggle and smaller items (crash window, 1 s stats, several deploy port ranges, trusted proxies, extra CORS origins, ACME HTTP-01, symlinked data directories). SPEC-0017 decides each one. This record holds the parts that change accepted ADRs.

Measurements behind it were taken on the test VPS on 2026-12-15 (Ubuntu, Docker 29.10.1, kernel 7.0, systemd 259, cgroup v2, userns-remap on):

- `--oom-kill-disable` and `HostConfig.OomKillDisable: true` are discarded by Docker on cgroup v2 ("Your kernel does not support OomKillDisable"); the container is OOM-killed exactly as without the option (exit 137, `OOMKilled=true`), and cgroup v2 has no file that would disable the killer.
- Docker refuses `--network host` while userns-remap is on ("cannot share the host's network namespace when user namespaces are enabled"); it works with `--userns host` per container.
- An nft table that matches the container's cgroup (`socket cgroupv2`) blocks a host-network container from host loopback services and link-local addresses while public egress and DNS keep working, and restricts inbound connections to the allocation port. A systemd transient slice exists as a cgroup before any process joins it, so the rule can be loaded before the server starts.
- What nft cannot filter in host mode: the host's abstract UNIX sockets (systemd, udevd and multipathd sockets were reachable on the VPS), the host's socket tables in `/proc/net`, and binding free host ports.

## Decision

1. **Host network mode is an operator-accepted isolation reduction (amends ADR-0027 and ADR-0028).** A server may run in the host network namespace only when the node runs with the local flag `--allow-host-network`, which the installer never sets, and an admin chooses the mode for that server. Such a server runs with `UsernsMode: host` as the unprivileged host IDs of the userns mapping; ADR-0028 stays the default for every other container. S-15 holds: a per-server cgroup slice and nft table are in place before the server's first instruction, are verified every 10 s and quarantine the server on failure. The residuals listed in the context are accepted per node by that operator and shown in the panel ("Reduzierte Isolation"). ADR-0027's release-blocker rule is unchanged for every other path, and a node that has not opted in has no new path. Host mode is unavailable when the panel runs on the same host.
2. **Custom Docker networks** are allowed from a local allowlist only, behind the in-namespace guard that SPEC-0013 introduced for macvlan; S-15 holds for every driver.
3. **Mount targets** may be any path outside a denylist. Targets inside the server's data directory additionally need a local flag, because the tenant controls that directory.
4. **Rootless Docker is a supported opt-in node configuration (amends ADR-0008).** halvod stays a root service; the Docker daemon may run rootless (`node.sh --docker-mode rootless`). S-15 is enforced inside RootlessKit's network namespace with host loopback disabled; macvlan, outgoing-IP selection and host mode are unavailable there. ADR-0008's root daemon with hardened Docker stays the default.
5. **A daemon container image is a supported second deployment.** `ghcr.io/halvo-dev/halvod` is signed like every release artifact (ADR-0024) and runs privileged with the host's namespaces, which is security-equivalent to the native root daemon. Self-update is off in that mode. The native one-command install (ADR-0021) stays the default. This replaces the parity list's exclusion of "special paths for distroless images" and of "rootless operation of the daemon".
6. **The panel may edit a typed set of daemon settings.** Listener addresses and ports, log level, container log size, installer memory, time zone, CPU burst, trusted proxies, extra CORS origins and the container knobs of the same wave are remote-editable unless the node locks them with `--no-remote-settings` or a local value. Paths, executables, update sources, secrets, trust roots, ID mappings, image policy and bridge subnets stay local, so no remote value can redirect root writes or cut the outbound control channel (ADR-0019); a revision after which the node does not reconnect within 5 minutes is rolled back by the daemon.
7. **The OOM-killer toggle is not applicable (amends ADR-0025's consequences).** The panel stores the value that API clients send, so scripts and billing modules round-trip it, and shows the killer as always active. Nothing is sent to the daemon.

## Rejected alternatives

- **Host mode with user namespaces.** Docker refuses the combination.
- **Host mode without an nft table, relying on the egg.** Leaves the daemon, panel and resolver ports open to every tenant on the node.
- **A seccomp or BPF filter for `bind()` and abstract sockets in host mode.** It would close two residuals but needs a new dependency and kernel features Halvo does not probe yet; it can come after v1 without a contract change.
- **Rootless halvod.** The daemon needs root for quota, nft and mount staging; making only Docker rootless gives the separation without that cost.
- **A free-form remote configuration map like Wings.** A compromised panel could then reach paths and executables; the typed block lists every field.
- **`oom_score_adj = -1000` as the OOM toggle.** The server hangs at its limit instead of exiting, and a host-wide OOM kills other tenants first.

## Consequences

- Threat-model rows for host mode, custom networks, mount targets, rootless Docker, remote daemon settings, forwarded client addresses, extra origins and the HTTP-01 listener are added (TASK-0507). S-15's wording stays unchanged.
- The client-address resolver moves from the panel to `internal/shared` and joins the security-critical path list.
- Every new isolation-reducing option needs both its local flag and a panel choice; the installer must not set any of the local flags, and the one-command path stays as it is.
- The parity list sections C and the ADR index need updates when this record is accepted.

## What Jonas accepts

1. The host-mode residuals (no user namespace for that server, reachable abstract UNIX sockets, visible host socket tables, free host ports occupiable) as acceptable for an operator who opts in on a node.
2. Rootless Docker as a supported configuration with its support cost.
3. The daemon container image as a privileged, self-update-free second deployment.
4. A compromised panel gaining the remote daemon settings of unlocked nodes (listener ports, log level, the container knobs), with paths, secrets, executables and subnets kept local.
5. Mount targets inside a server's data directory behind a local flag.

## Sources

SPEC-0017 (decisions D1–D15 and the measurements), the v1 audit (internal notes, 2026-12-15), ADR-0046. Upstream behaviour: Pelican Wings and Pterodactyl Wings (`environment/settings.go`, `config/config_docker.go`, `server/mounts.go`, `router/router_system.go`, `config/panel.go`), the Pelican and Pterodactyl panels (`app/Models/Server.php`, `app/Models/Mount.php`). Chrome Local Network Access: <https://developer.chrome.com/blog/local-network-access>.
