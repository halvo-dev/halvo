# 02 – Panel ↔ Daemon Contract

As of: 2026-11-22 · Part of [Architecture v1](README.md)

**Fixed:** own contract, not Wings-compatible ([ADR-0007](../decisions/0007-own-daemon-not-wings-compatible.md)); the panel signs tokens with Ed25519, the daemon only verifies, node auth is separate ([ADR-0011](../decisions/0011-trust-model-ed25519.md)).

There are two paths:

- **Control path** panel ↔ daemon: configuration, commands, state reports, events, SFTP login check, activity.
- **Data path** browser ↔ daemon: console, live stats, upload/download, backup download. Goes directly to the node, so that gigabyte-sized worlds do not have to pass through the panel.

## 1. Connection direction

With Wings, the panel calls the daemon's HTTP API, and the daemon calls a second API on the panel. Both sides must be able to reach each other, there are two auth paths and two sets of failure cases (analyses `PW w3 §7`, `TW 03`).

### E-01 – Who opens the control connection? (**decided 2026-11-22: option A, [ADR-0019](../decisions/0019-daemon-opens-control-channel-outbound.md)**)

| Option | For | Against |
|---|---|---|
| **A: The daemon connects outbound** and holds a persistent connection (HTTP/2, one bidirectional stream for commands and events, plus normal RPCs) (recommendation) | The panel does not need to be able to reach any node (the panel can sit behind NAT). Online/offline is known immediately. One auth path instead of two. After every reconnect the same reconciliation runs (§5), there are no "lost callbacks" (bugs E3: transfer stays `transferring`, backup report gets lost). Same pattern as the guardrail for the later cloud ("outbound connections only", 04), so reusable. | Connection management in the panel (registry, heartbeats, backpressure). For multiple panel instances later, a command must be routed to the right instance (E-07). |
| B: Like Wings, both sides call each other via HTTP | Familiar, easy to debug, lots of reference code. | Two directions, two kinds of auth, the panel must reach nodes; callback failures need their own recovery paths (P-API-03). |
| C: Everything through the panel, including console and files | Nodes need no public port for browsers. | The panel becomes a bottleneck for uploads, downloads, backups; more load and latency; deviates strongly from parity. |

Independent of E-01, the **data path stays direct** to the node. For that, the node still needs a public HTTPS port and an SFTP port.

## 2. Protocol

**Recommendation for the control path: ConnectRPC with Protobuf.**

- Contract as `.proto` in `contracts/proto/halvo/daemon/v1/`, managed with `buf` (lint, `buf breaking` in CI).
- ConnectRPC supports unary, server, client and bidirectional streaming over HTTP/2, also speaks gRPC and is compatible with gRPC clients; handlers are normal `net/http` handlers ([connectrpc.com: Streaming](https://connectrpc.com/docs/go/streaming/), [gRPC compatibility](https://connectrpc.com/docs/go/grpc-compatibility/)).
- Why not JSON REST: the control path is internal, long-lived and streams. Protobuf gives us versioned, generated types on both sides and a machine check for breaking changes.

Rough services:

| Service | Direction | Content |
|---|---|---|
| `NodeLink.Connect` (bidi stream) | Daemon opens | Panel → daemon: commands (with command ID). Daemon → panel: acknowledgements, state changes, events, progress. Heartbeat every 15 s. |
| `NodeLink.Hello` | Daemon → panel | Version, capabilities, system info, list of known servers with `observedGeneration`, running operations. |
| `Config.GetServers` (paginated) | Daemon → panel | Desired configuration of this node's servers (D-LIFE-01). |
| `Auth.CheckSftp` | Daemon → panel | Check SFTP login (D-SFTP-02); the response contains permissions and validity, the daemon caches briefly. |
| `Activity.Push` | Daemon → panel | Batched activity with cursor (D-ACT-01). |

**Recommendation for the data path:** WebSocket for console/events (bidirectional, proven in both reference projects, xterm.js integration available), plain HTTPS for upload/download (Range, HEAD). Message format JSON with a schema in `contracts/ws/` (TS types and Go structs generated from it). Event names are free to choose (ADR-0007).

## 3. Node enrollment

**Recommendation** (implements P-INFRA-02, D-SYS-03 and ADR-0011):

1. An admin creates a node. The panel generates a **one-time token** (random, valid for 1 h, usable only once, stored in the DB only as a hash, format `halvo_enroll_<random>_<checksum>` like API keys in 01 §6) and shows a command:
   `halvod enroll --panel https://panel.example --token halvo_enroll_…`
2. The daemon generates an **Ed25519 key pair for the node identity** locally. The private key never leaves the node (file 0600 or systemd credential).
3. The daemon sends the one-time token + public key + system info. The panel checks the token, stores the public key on the node and responds with the node ID, the **panel's public token signing keys** (list with `kid`) and optionally a pin for the panel certificate.
4. After that, the daemon authenticates on every connection setup with a short-lived assertion signed with the node key (`iss` = node ID, `aud` = panel, `exp` ≤ 60 s, `jti` against replay). The panel authenticates via its TLS certificate.

This cleanly separates node auth (node key) from token signing (panel key). A leaked node can neither forge browser tokens nor impersonate another node. There is no permanent auto-deploy key (D1).

**mTLS** remains a later option (ADR-0011). The scheme is chosen so that the node key can later get a client certificate from a small panel CA without a new enrollment.

## 4. Tokens and key rotation

**Recommendation:**

- Browser tokens for the data path as **JWT with `alg: EdDSA`**, strictly verified (only this algorithm, `kid` must be known), fields `iss`, `aud` (= node ID), `sub` (user), `srv` (server ID), `scope` (`console`, `file.upload`, `file.download`, `backup.download`, `transfer`), `nbf`, `exp` (≤ 15 min), `jti` (P-API-06, D-API-03). An alternative with fewer pitfalls would be PASETO v4.public; JWT wins because of libraries and agent knowledge, as long as verification lives centrally in one package.
- One-time tokens (upload): the scope is checked **before** consumption (bug E3).
- **Rotation of the panel signing keys:** the panel holds up to three keys (`next`, `current`, `previous`). New keys are first distributed to all nodes via the control channel and only then used for signing; old ones stay valid until all tokens have expired. No mass invalidation.
- **Revocation:** on a permission change, subuser removal, password change or suspension, the panel sends a revocation event `(user, server, notBefore)`. The daemon stores it **persistently** (local DB) and immediately ends running WebSocket and SFTP sessions (P-PERM-05, D-API-04). This removes the Wings crutch "everything before boot time is invalid".
- **Rotation of the node key:** RPC `RotateNodeKey` (new key signed with the old one), plus the admin action "re-enroll node" on suspicion of compromise.

## 5. State reconciliation

**Recommendation: desired/actual with generations** (proven pattern from Kubernetes controllers):

- Every server has a **`generation`** in the panel that increases with every daemon-relevant change (build, startup, egg config, mounts, denylist, suspension).
- The daemon reports back `observedGeneration` and the runtime state (`offline/starting/running/stopping`). A generation mismatch does not trigger a live configuration reload: before each start or restart the daemon pulls the desired spec and recreates the container (SPEC-0005 D7). While a server is starting or running with `observedGeneration < generation`, the panel exposes `config_pending_restart`. Allocation, image, startup, variable, egg, mount and file-denylist changes therefore take effect at the next start/restart. In particular, an egg's new file denylist does not replace the running server's cached denylist until then.
- Explicit control operations converge independently of a full spec reload: resource updates use their typed command and report the applied generation; suspension immediately blocks panel access and revokes data-path sessions, while a durable stop command is reconciled on Hello and periodic sweeps until the runtime is stopped. Unsuspension permits access again and does not start the server. Metadata such as name, description, external ID and owner does not bump the daemon generation.
- **Commands** (power, install, backup, restore, transfer, delete) are created in the panel as a River job in the same DB transaction as the domain change. The job sends the command with a **command ID** over the control channel. The daemon remembers completed IDs (persistently, e.g. 7 days) and on a repeat responds with the stored result. **Deliver at least once, take effect exactly once.**
- **Long operations** (install, backup, restore, transfer) are separate resources with a state machine on both sides. After a reconnect, the daemon reports all running and recently finished operations in `Hello`. This way the panel **always** gets a final result, even if a report got lost on the way (fixes E3: "transfer stays `transferring` forever", "backup report lost, archive deleted").
- **Events from the daemon** carry a sequence number per node; the panel stores the cursor and processes idempotently. No state push without a change (D2).
- A failed or expired create leaves the existing server with `provisioning = failed`. An administrator retries it through the existing reinstall operation (`admin.servers.reinstall`): under the server row lock it queues a fresh idempotent `CreateServer` command and clears the provisioning error. Pending provisioning still answers `server_not_ready`; client reinstall remains limited to provisioned servers. A successful create queues the first install in the same transaction (SPEC-0002 D11); a superseded create's late result cannot settle the new attempt.

## 6. Security rules for the contract

- The daemon accepts **only typed, validated fields** from the panel; paths, images, mounts and env are checked again in the daemon against its local policy (e.g. allowed mount sources, D-DOCK-08, D-SYS-02). A compromised panel is a serious case, but should not immediately open every host path.
- Body limits and rate limits on all daemon endpoints; Slowloris protection (D-API-01).
- Errors as typed codes from `contracts/` (own catalog, D-FS-13), no free-form texts as contract.
- Versioning: `v1` in the proto package; the daemon reports its contract version, the panel supports at least the current and the previous minor version of the daemons (for staggered updates).
