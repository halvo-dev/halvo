# ADR-0022: Backup deletion protection via an append-only gateway; only the panel deletes, by known snapshot ID

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-03; a previous misclick on "node directly on S3" was discarded at his request)
- **Resolves:** open item "backup deletion protection" from ADR-0013

## Context

With restic, the node needs write access to the repository and the key (ADR-0013, ADR-0014). A compromised node must still not be able to delete backups (guardrail in 04). Research and options: `docs/architecture/04-backups-restic.md` §3.

## Decision

- Nodes **never write directly** to the backup target, but via a **gateway in append-only mode** (restic `rest-server --append-only --private-repos` for disk targets, `rclone serve restic --append-only` in front of S3-compatible targets).
- Each node has its own gateway credentials and sees only the repositories of its servers. S3 credentials are held only by the gateway and the panel.
- **`forget`/`prune` is run only by the panel**, and **explicitly by snapshot ID** from its own database, never by policy over the repository contents. Snapshots that the panel does not know are not deleted but reported as suspicious. This closes the known gap with backdated snapshots.
- By default, the gateway runs as a separate systemd service next to the panel and is set up by the installer (ADR-0021).

## Rejected alternatives

- **Node directly on S3, protection via bucket versioning/Object Lock:** no additional component, but the node holds S3 keys, restic handles keys without delete permission poorly, behavior differs per provider. Still recommended as an **additional** layer on the bucket.
- **Only document the risk in v1.**

## Consequences

- One additional component; backup data flows through the gateway host (bandwidth, space). For large installations, the gateway can move to its own host.
- The target "local on the node" is kept for parity, but is labeled in the UI as "no protection if the node is compromised".
- Transfers: the target node gets gateway access to the server's repository, nothing is copied.
- The panel needs read and delete access to all repositories (for `forget`, `prune`, `check`, restore tests); this makes the panel even more security-critical.
