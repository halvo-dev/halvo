# 03 – Halvo Daemon

As of: 2026-11-22 · Part of [Architecture v1](README.md)

**Fixed:** own daemon in Go, runs as root with normal, hardened Docker, runtime interface from the start ([ADR-0007](../decisions/0007-own-daemon-not-wings-compatible.md), [ADR-0008](../decisions/0008-daemon-root-with-hardened-docker.md)). The security bar is today's Wings, not the old CVEs (04, guardrails).

## 1. Layout

**Recommendation.** One binary `halvod`, systemd unit, packages under `internal/daemon/`:

| Package | Task | Parity IDs |
|---|---|---|
| `link` | Control channel to the panel, commands, events, reconciliation | D-API-07, D-LIFE-01/03 |
| `server` | One **actor per server**: own goroutine with an ordered event loop and an explicit state machine; all actions pass through it as messages | D-LIFE-05/06/07 |
| `runtime` | Interface `Runtime` (Create, Start, Stop, Kill, Attach, Stats, Remove, Pull) + Docker implementation | D-SYS-13, D-DOCK-* |
| `install` | Installer containers, logs with redaction | D-INST-* |
| `fs` | File sandbox and **the only** operation layer for files (API, SFTP, archives, backups, parsers) | D-FS-* |
| `archive` | Compress and extract with limits; reads and writes only through `fs` | D-FS-09 |
| `egg/template` | Egg templating: allowlist of server values, single-pass substitution (S-05) | P-EGG-05, D-PARS-04 |
| `parser` | Patch egg config files | D-PARS-* |
| `sftp` | SSH/SFTP server, uses `fs` | D-SFTP-* |
| `console` | Output pipeline, ring buffer, throttle, detection | D-CONS-* |
| `api` | HTTPS + WebSocket for the data path | D-API-01/06 |
| `backup` | restic wrapper (see 04) | D-BACKUP-* |
| `transfer` | Transfer servers between nodes | D-TRANS-* |
| `store` | Local state: SQLite (pure Go, `modernc.org/sqlite`) for the activity buffer, revocation list, completed command IDs, crash locks; atomic writes | D-SYS-04, D-ACT-01 |

Outbound HTTP (pull from URL, restore downloads, egg update via URL) uses the shared SSRF-safe client `internal/shared/safehttp` (D-NET-02); tokens are verified in `internal/shared/tokens`.

**Security-critical paths** (S-16, AGENTS.md §6): `internal/daemon/fs`, `internal/daemon/sftp`, `internal/daemon/archive`, `internal/daemon/egg/template`, `internal/panel/auth`, `internal/panel/authz`, `internal/shared/tokens`, `internal/shared/safehttp`, `internal/shared/clientip`, `internal/shared/release`, `internal/daemon/selfupdate`, `internal/panel/platform/updates`, `deploy/install`, `tools/gen`, `gen/`, `contracts/`. In the daemon these are `fs`, `sftp`, `archive`, `egg/template` and `selfupdate`.

The **actor per server** replaces the Wings patterns "one goroutine per event" and "three bools for install/restore/transfer" (D2, D-LIFE-06). It makes ordering and exclusivity a property of the structure instead of a matter of discipline.

When the daemon restarts, containers keep running; the daemon reattaches (D-SYS-04). This also makes a daemon update possible without interrupting players.

## 2. Docker and runtime interface

**Recommendation.**

- **Docker Engine ≥ 29.4.3** as the minimum version (29.4.3 since the G3 threat-model walk-through, CVE-2026-31431). Docker 29 (November 2025) requires API ≥ 1.44, makes the containerd image store the default for new installations and marks cgroup v1 as deprecated (support until at least May 2029) ([Docker 29 Release Notes](https://docs.docker.com/engine/release-notes/29/)).
- **Go SDK `github.com/moby/moby/client` + `…/api`.** The old module `github.com/docker/docker` has been deprecated since Docker 29 ([ibid.](https://docs.docker.com/engine/release-notes/29/)). New projects should use the new module directly.
- The `Runtime` interface describes Halvo concepts (server container, installer container, limits, ports), not Docker concepts. Docker types do not leave the `runtime/docker` package. This leaves room for a later second runtime (e.g. gVisor as a harder variant, see §3).
- **Stats:** read values directly from cgroup v2 (`memory.current`, `memory.stat` without `inactive_file`, `cpu.stat`, `io.stat`) instead of keeping a Docker stats stream open per container. Cheaper with many servers. Measure before committing; Docker stats remains the fallback (D-CONS-06).

### E-06 – Officially support cgroup v2 only? (**decided 2026-11-22: yes, [ADR-0025](../decisions/0025-cgroup-v2-only.md)**)

ADR-0008 leaves this open. **Recommendation: yes.** Ubuntu 26.04 LTS (April 2026) blocks upgrades of systems that still use cgroup v1 ([Ubuntu 26.04 Release Notes](https://documentation.ubuntu.com/release-notes/26.04/summary-for-lts-users/), [report](https://news.lavx.hu/article/ubuntu-26-04-to-block-upgrades-for-systems-still-using-cgroup-v1-containers)), Docker has deprecated v1. One code path less, and PID/IO limits behave uniformly.

**Supported matrix (recommendation):** Ubuntu 24.04 and 26.04 LTS, Debian 12 and 13; amd64 and arm64; Docker ≥ 29.4.3 from the official Docker packages (reject Snap Docker, D-SYS-14).

## 3. Container hardening

**Recommendation, going beyond Wings** (basis: D-DOCK-02, ADR-0008):

| Measure | Server | Installer |
|---|---|---|
| `--cap-drop ALL`, no capabilities added back (ports ≥ 1024 need none) | ✓ | only `CHOWN`, `FOWNER`, `DAC_OVERRIDE` if the script needs it |
| `no-new-privileges` | ✓ | ✓ |
| read-only rootfs, `/tmp` as tmpfs with `noexec,nosuid` | ✓ | rootfs writable, throwaway container |
| Non-root user (fixed UID/GID per node, optionally per server) | ✓ | root in the container only if needed |
| **Never** disable Docker's default **seccomp** profile, AppArmor `docker-default` | ✓ | ✓ |
| PID, memory, swap, CPU, IO limits | ✓ | max of server and installer |
| No `--privileged`, no host network, no Docker socket in the container | ✓ | ✓ |
| Mounts only from an allowlist after symlink resolution, parents not writable by the container user | ✓ | ✓ |

Why seccomp is non-negotiable: in 2026, for the kernel vulnerability CVE-2026-31431 ("Copy Fail", AF_ALG), Docker described how seccomp, AppArmor and SELinux protect containers on unpatched kernels ([Docker Blog, tag AF_ALG](https://www.docker.com/blog/tag/af_alg/)). Containers share the kernel; disabling defaults is the most common mistake.

**Later, not v1:**

- **Superseded by [ADR-0028](../decisions/0028-user-namespaces-default-on-new-nodes.md) (2026-11-22): userns-remap is the default on freshly installed nodes.** Original assessment: `userns-remap` only applies to the whole Docker daemon, does not work with the host network and requires prepared ownership on bind mounts ([Docker Docs: userns-remap](https://docs.docker.com/engine/security/userns-remap/)). Evaluate as a second supported node configuration, not as the default.
- gVisor (`runsc`) as a harder runtime per node behind the runtime interface; measure the cost for JVM workloads first.

**Network:** one dedicated bridge per node with IPv4 and IPv6 (P-INFRA-04, D-DOCK-05), report deviations instead of silently adopting them. Separate networks per owner would be safer, but break Velocity→backend setups on the same node; that is a v2 topic (network groups).

## 4. File sandbox

**Recommendation.** Everything that touches a server's files goes through **one** package `fs` with a single operation layer. Foundation:

- **`os.Root`** from the Go standard library (Go 1.24, extended in Go 1.25 with `Chmod`, `Chown`, `Chtimes`, `Lchown`, `Link`, `MkdirAll`, `ReadFile`, `Readlink`, `RemoveAll`, `Rename`, `Symlink`, `WriteFile`) ([Go 1.25 Release Notes](https://go.dev/doc/go1.25)). `os.Root` prevents paths or symlinks from leading out of the root directory.
- Where `os.Root` is not enough, `openat2` directly with `RESOLVE_BENEATH | RESOLVE_NO_MAGICLINKS` (and `RESOLVE_NO_XDEV` for mount boundaries) via `golang.org/x/sys/unix`.
- On top of that an **operation layer** in which every operation declares whether it follows symlinks, which denylist check applies and which permissions it needs. The egg's denylist applies there centrally for all paths: API, SFTP, archive source, rename, rmdir, chmod (D-FS-12, D1).
- Open only regular files (`O_NONBLOCK`, type check on the handle), `Stat` from the open handle (D-FS-02).
- **One atomic write path** (temp file in the same directory + `fsync` + `rename`) with space reservation (D-FS-04).
- `chmod` filters setuid/setgid/sticky (D-FS-08). Symlink targets must lie within the server root when created (D-FS-07).
- Archives: limits for total size, file count, name length, compression ratio (zip bombs); extraction writes through the same layer (D-FS-09).

**Quality gate:** an attack corpus (symlink races, `..`, absolute links, hard links, FIFOs, device files, rename over symlink, archives with malicious paths) plus Go fuzzing on path and archive functions. This package is built first (07 §5).

## 5. SFTP

**Recommendation.** `golang.org/x/crypto/ssh` + `github.com/pkg/sftp` in request server mode; the handlers call `fs` exclusively. Modern algorithms (Ed25519 host key, `curve25519`, `chacha20-poly1305`/AES-GCM), DoS limits as in D-SFTP-05. Write respects offset/append, remove on a folder is not recursive, unsupported setstat fields are rejected instead of silently acknowledged (bugs E3).

## 6. Console and logs

**Recommendation.** Pipeline per server: container stream → line scanner (64 KiB per line) → detection (started, egg features) → **token bucket** throttle → ring buffer (last N lines) → fan-out to WebSocket clients via their own bounded buffers. Slow clients lose messages with a notice, the container is never blocked (D-CONS-01/02). Commands to stdin without control characters, with a write timeout (D-CONS-04).

## 7. Transfers

**Recommendation.** A transfer is an operation with a state machine on the panel and both nodes. Flow: panel reserves the target → target node gets a claim → source stops the server → stream (tar, zstd) with end-to-end SHA-256 via a short-lived, Ed25519-signed transfer token directly between the nodes → target verifies and takes over atomically → only the target reports success (D-TRANS-01/02). Cancelling is its own transition and works in every state (bugs E1/E3). Backups do not move along if the backup target is not node-local; the panel gives the target node access to the repository (D-TRANS-04, see 04).

## 8. Operating the daemon

- Configuration `/etc/halvo/halvod.env` (systemd `EnvironmentFile=`, `HALVOD_<FLAG>` keys; precedence flag > environment > default; `halvod doctor` and `halvod maintenance` read it with `--env-file`) belongs to the operator and is never overwritten; there is no `daemon.toml` (SPEC-0014 D52). Runtime data under halvod's own state root `/var/lib/halvod/` (D-SYS-01; 0700 root, servers in `/var/lib/halvod/servers` by default; the panel's `/var/lib/halvo` is separate so both can share a host, SPEC-0012 D53). halvod never changes the mode or owner of a directory it did not create; it refuses a group- or world-writable state or servers directory instead. Paths defined in one place (ADR-0016).
- Secrets via systemd credentials or file, never in plain text in the config.
- TLS: ACME (e.g. `golang.org/x/crypto/acme/autocert`) or own certificate file (D-SYS-08).
- Go runtime: since Go 1.25, `GOMAXPROCS` respects cgroup CPU limits automatically ([Go 1.25 Release Notes](https://go.dev/doc/go1.25)); relevant if the daemon itself runs in a slice.
