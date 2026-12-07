# ADR-0026: In v1 the panel officially runs as a single instance, but is built stateless

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-07)

## Context

The target audience is small Minecraft networks; Pelican offers no high availability. With ADR-0019, the panel holds persistent connections to all daemons. Details: `docs/architecture/01-panel-backend.md` §1.

## Decision

- v1 officially supports **one** panel instance (one process, roles `serve` + `worker`).
- The panel is nevertheless built **stateless**: sessions, jobs (River), rate limits, locks and schedules live in PostgreSQL, not in process memory.
- The only deliberately process-local structure is the registry of daemon connections (which node is attached to which process). It is encapsulated behind an interface so that it can later work across instances via PostgreSQL `LISTEN/NOTIFY`.

## Rejected alternatives

- **Highly available from v1:** routing of commands between instances, tests for it; considerably more effort without a parity need.
- **One instance with state in memory:** simplest now, restructuring later.

## Consequences

- No extra effort in v1; high availability remains possible without restructuring (PostgreSQL 19 improved the scalability of `LISTEN/NOTIFY`).
- Agents must not keep domain state in Go variables that would have to survive a restart; this belongs in `AGENTS.md`.
- A panel restart briefly disconnects all daemons; they reconnect automatically and reconcile the state (ADR-0019).
