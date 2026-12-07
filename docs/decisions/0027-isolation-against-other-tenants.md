# ADR-0027: Isolation between servers must hold against other, paying tenants

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card T-E1)

## Context

Pterodactyl and Pelican are also used by hosters who rent out servers to strangers. Almost all severe vulnerabilities of the reference projects in 2025/2026 originate from a server owner or subuser who runs arbitrary code in their own container. Details: `docs/architecture/threat-model.md` §3 and §7.

## Decision

- The main attacker in the threat model is **K2, the malicious tenant** (server owner or subuser with code execution in their own container).
- Halvo v1 must isolate servers on the same node so that even **other, paying tenants** can run safely side by side.
- The security rules S-01 to S-16 from the threat model are binding for v1.
- A known path from the container to the host or into other servers is a **release blocker**.

## Rejected alternatives

- **Own team and trusted subusers only:** saves little, because malicious plugins or mods (K3) require similar protective measures, and Halvo cannot control how operators deploy it.

## Consequences

- Security-critical packages are built first and tested twice (attack corpus, fuzzing).
- Before the v1 release, an external review of the packages from S-16 follows.
- The rules S-01 to S-16 go into `AGENTS.md`.
