# ADR-0013: Backups with restic already in v1 (local and S3)

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 7")

## Context

Pelican and Wings pack a tar.gz per backup and store it locally or upload it via S3 multipart; for this, the panel issues presigned part URLs, and the node holds no S3 credentials. The guardrail in 04 says: integrate existing tools like restic, do not build an own format. Parity requires local and S3, retention, locking, restore and download.

## Decision

The Halvo Daemon makes backups with **restic**, already in v1, with the targets **local** and **S3-compatible**.

## Rejected alternatives

- **tar.gz like Wings:** simple, every backup is one file; no deduplication, large worlds cost a lot of storage.
- **tar.gz in v1, restic only in v2** with cloud backups (had been recommended because it fits pure parity better).

## Consequences

- Backups are incremental, deduplicated and encrypted. Key management see ADR-0014.
- **Download as a file needs an export step** (snapshot → archive) instead of delivering a ready-made file.
- The parity features have to be mapped onto restic: locking (lock), rotation/retention (`forget`/`prune`), backup limit per server, throttle, ignore list, restore with "empty directory first", create server from backup, carrying backups along on transfer.
- **To be clarified in the spec, tension with the guardrail "protection against deletion by compromised nodes":** with restic, the node needs write access to the repository and the repository key. The presigned URL model of Wings (node does not see S3 credentials) cannot be adopted directly. Options: append-only access (e.g. restic REST server in append-only mode or S3 bucket with Object Lock), short-lived, per-server restricted credentials from the panel, `prune` triggered only by the panel.
- Consistency before the backup (e.g. `save-off`/`save-all` for Minecraft) and regular restore tests remain a guardrail; the MC-specific consistency, however, belongs to the v2 extras.
