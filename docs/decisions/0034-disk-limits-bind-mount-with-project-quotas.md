# ADR-0034: Disk limits via bind mount with kernel project quotas, no loop volumes

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-2)
- **Amends:** parity item D-FS-11 (project quotas are no longer "optional" but the default where supported); threat model T-D04 / S-06

## Context

The quota in the `fs` layer (S-06) only covers writes that go through the daemon (API, SFTP, archive extraction). The game process inside the container writes directly to its bind mount. A plugin can therefore fill the entire node disk without any daemon check (T-D04, Wings CVE-2026-61617).

Loop volumes (one ext4 image per server) would give a hard limit on any host file system, but add a second file system layer: double page cache unless direct I/O is used (`LO_FLAGS_DIRECT_IO`, Linux ≥ 4.10), fsync goes through two journals, and resizing is cumbersome. That is a measurable cost for world saves and chunk I/O, which conflicts with ADR-0033.

Kernel project quotas (XFS `prjquota`, ext4 `project` feature) enforce a hard limit per directory tree in the kernel, for every writer, with practically no overhead in the data path.

## Decision

- Server data lives in a bind mount on the host file system (ext4 or XFS). No loop volumes.
- Every server directory gets its own project ID; the disk limit is a kernel project quota. Project ID management is done by the daemon in one place (no overwriting of `/etc/projid`, see the Wings bugs in parity list §"Quotas").
- The S-06 check in the `fs` layer stays in place as a second layer and for clear error messages (`SSH_FX_QUOTA_EXCEEDED`, HTTP 507).
- "Unlimited disk" means no quota, and the start check must pass in that case.
- **Fallback** where the file system cannot do project quotas: `fs`-layer quota plus periodic usage measurement with a stop/warning (Wings behavior). The panel shows per node whether hard quotas are active, and `halvo doctor` explains how to enable them.
- The node installer (ADR-0021) checks support and recommends a dedicated data volume (XFS with `prjquota`) where the root file system cannot be switched.

## Rejected alternatives

- **ext4 loop volume per server:** hard limit everywhere, but measurable I/O overhead and complex resizing.
- **Only `fs` layer plus measuring afterwards:** the disk can still fill up (T-D04).

## Consequences

- On many VPS images the root file system is ext4 without the `project` feature; it can only be enabled on an unmounted file system, and XFS `prjquota` must be set at mount time. On such nodes the fallback applies until the operator adds a data volume.
- M2/M3 need tests for quota enforcement from inside the container (plugin writes until full) on XFS and ext4.
- The threat model entry T-D04 must be updated (mitigation: project quota, residual risk only in the fallback).
