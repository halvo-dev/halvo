# ADR-0043: Pro cloud storage is three parking slots plus a small backup quota

- **Status:** accepted
- **Date:** 2026-12-02
- **Decided by:** Jonas (storage model, decision card 2026-12-02); provider chosen by Claude, delegated by Jonas

## Context

Jonas proposed "three backup slots" for Pro. There are two different needs: continuous offsite backups, which grow over time, and parking a server that is not used for months (for example a friends' server) so it can be woken up on any new installation. Minecraft hosts sell backups in slots (BisectHosting 2 slots, Modrinth Hosting 15 slots); Nodecraft keeps saves for at least 45 days after a subscription ends; Home Assistant Cloud allows one backup of at most 5 GB and users with larger backups are stuck.

Storage itself is cheap. About 60 GB per customer costs roughly 0.40 EUR (Hetzner) to 0.90 USD (Cloudflare R2) per month at 2026 list prices. Operations, support, abuse and liability are the real costs.

## Decision

1. Pro includes **3 parking slots of about 25 GB each** and **about 50 GB for continuous backups with 7 days of retention**. More slots and more quota are sold as add-ons. Exact numbers are set at pricing time.
2. Game server data (worlds, plugin data) is **never stored in the Free tier**. Panel profiles and server blueprints (KB range) are Free.
3. Exceeding a limit never fails silently: Halvo warns and offers an upgrade or the user's own S3 target.
4. After cancellation, stored data stays **readable and downloadable for at least 90 days**. The data is a normal restic repository and can be opened without Halvo with `restic` and the recovery material (no lock-in).
5. **Provider:** Hetzner Object Storage (EU, 1 TB egress included) as the default. Object Lock support is checked at implementation time; deletion protection follows ADR-0022 (append-only gateway, deletes only by snapshot ID, soft delete for 30 days).

## Rejected alternatives

- **Slots only:** continuous backups grow in ways a slot does not describe.
- **GB quota only:** flexible, but less clear to the target group than "3 parked servers".
- **Cloudflare R2:** zero egress, but about twice the storage price; restores are rare, so egress matters less.
- **Wasabi:** 1 TB and 90-day minimum billing.

## Consequences

- Storage limits are enforced at the Halvo-hosted gateway.
- The pricing page explains parking slots and backup quota separately.
