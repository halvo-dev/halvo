# ADR-0006: No public plugin API in v1

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item 2a, confirmed after a follow-up question about the contradiction with "parity")

## Context

Pelican has a plugin system (manifest, hub, load order, safe mode) and Pterodactyl 2.0 has extensions. A public API is a promise to third parties and hard to change later. The closed Pro module (v2) needs an interface in any case. True parity with Pelican would require a plugin API.

## Decision

v1 has no public plugin/extension API. Plugins are deliberately excluded from parity (ADR-0005). The API is created in v2 together with its first real user, the Pro module.

What Pelican makes extensible via plugin registries is **built in** in Halvo v1:

- OAuth providers
- backup adapters (in Halvo: restic backends local and S3, ADR-0013)
- captcha providers
- webhook types
- also avatar sources, task types for schedules and egg features (e.g. EULA dialog)

## Rejected alternatives

- **Public plugin API in v1:** true parity, Pro could use the same API in v2; but an early stability commitment and more security surface.
- **Internal interface, public later** (originally recommended).
- **Pro as a separate service via the normal panel API** (proposed in the follow-up question, made moot by ADR-0004 because Pro only comes in v2).

## Consequences

- Deliberate gap compared to Pelican: anyone who uses Pelican plugins, themes or language packs as plugins today loses them when switching.
- The built-in extension points should still sit behind Go interfaces internally (registry pattern without loading third-party code). That way the v2 API can be built on top without restructuring the core.
- How the closed Pro module docks onto an AGPL panel in v2 is open and is tied to ADR-0015 (CLA).
