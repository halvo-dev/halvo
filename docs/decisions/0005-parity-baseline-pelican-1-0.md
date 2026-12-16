# ADR-0005: The parity baseline is Pelican 1.0 without plugins

- **Status:** superseded by [ADR-0046](0046-v1-scope-full-visible-parity.md) (2026-12-15)
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item 2b)

## Context

"Pure parity" (ADR-0004) needs a fixed baseline. Pterodactyl 1.15 is stable and smaller, 2.0 is in beta. Pelican 1.0 (release candidate) has considerably more: passkeys, OAuth, admin roles with node binding, health page, webhooks per server, self-update with rollback. Pelican is the target audience's most likely candidate to switch from.

## Decision

The baseline for v1 is **Pelican 1.0 without the plugin system**, for panel and daemon (Pelican Wings). Pterodactyl serves as a secondary source for details and pitfalls.

The reference state is the state of the code analyses of the reference projects (maintainer notes; Pelican Panel `main` @ `7ea10a843`, 2026-11-22). Later Pelican releases do not change the baseline automatically, only via a new ADR.

## Rejected alternatives

- **Pterodactyl 1.15:** smallest v1, but compared to Pelican it lacks passkeys, OAuth, admin roles, health page.
- **Pterodactyl plus a selection of individual Pelican features** (had been recommended).
- **Own list** (decide each feature individually).

## Consequences

- v1 gets big. Parity includes, among other things, passkeys, OAuth, email MFA, captcha, admin roles (optionally restricted to nodes), health page, webhooks, panel logs, self-update, server transfers, mounts, database hosts.
- Excluded are the plugin system and everything that only comes through it (plugin hub, themes and language packs as plugins). See ADR-0006.
- Architecture decisions that deliberately deviate from the reference project (own daemon, PostgreSQL only, restic, own egg format) count as parity if the feature is equivalent for the user.
- The consolidated list is in `docs/parity/v1-parity-list.md`.
