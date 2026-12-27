# ADR-0046: v1 scope is full visible parity with Pelican 1.0 and Pterodactyl 1.x (2026-12-15)

- **Status:** accepted
- **Date:** 2026-12-15
- **Decided by:** Jonas (bar, egg shell mode, import module, plugins), Claude (coordinator) for the points Jonas delegated on 2026-12-15 ("Entscheide selbst")
- **Supersedes:** ADR-0005 (baseline). **Amends:** ADR-0002, ADR-0020, SPEC-0002 D34. **Keeps:** ADR-0006, ADR-0007.

## Context

On 2026-12-15 Jonas set the v1 bar: "V1 soll eine 100%-Parität zu Pelikan und Pterodactyl darstellen … kein Feature fehlt … die Leute sollen nahtlos übergehen können." ADR-0005 had pinned the baseline to Pelican 1.0 without plugins, with Pterodactyl as secondary.

Eight audits on `e17e7e03` checked the original upstream inventories line by line against Halvo (internal notes, `v1-audit/SUMMARY.md`). Every core journey works and is covered by E2E tests. The gaps fall into four classes: switching foundations (importers, egg compatibility, API compatibility, Wings nodes), about 90 user- or admin-visible gaps, about 22 daemon internals that no switching user would see, and features that appeared upstream after the inventories (mainly Pterodactyl 2.0, released 2026-12-09). 37 of the gaps contradict earlier ADRs or spec decisions.

## Decision

1. **Bar.** v1 contains every user- or admin-visible feature of Pelican 1.0 and Pterodactyl 1.x: UI, client and application API behaviour, CLI commands, settings and operator knobs with a visible effect. The upstream inventories plus the audits' source sweep are the reference list. A Halvo feature counts as equivalent only if the switching user loses nothing they can see or automate.
2. **Not in the bar.** Daemon internals with no visible effect (for example a startup banner, pprof, an alternative Docker inspect path) are optional. Features that Pterodactyl 2.0 or later upstream releases introduced are v1.x scope.
3. **Eggs run unmodified (Jonas).** Halvo adds a sandboxed shell mode: the startup command runs through the image's entrypoint and shell like Wings, inside the existing container isolation with no additional privileges. This amends SPEC-0002 D34. The amendment needs its own spec change with a threat review that closes the class of bug behind the Wings CVE that led to D34 before any code lands.
4. **Import module after v1 (Jonas).** Panel-data migration from Pterodactyl and Pelican, adoption of existing Wings nodes and their volumes, and import of foreign backups are built as an import module after v1. ADR-0007 stays: halvod does not speak the Wings protocol.
5. **API compatibility in v1.** Halvo serves a Pterodactyl/Pelican-compatible application and client API next to its native OpenAPI contract, so existing billing modules (WHMCS, Paymenter, Blesta), bots and scripts keep working. Compatible paths, ID forms and JSON shapes are mapped onto the native services; nests and locations are exposed there on top of egg and node tags. This amends ADR-0020, which keeps governing the native API. A partial layer was rejected because unknown scripts would break silently.
6. **Plugins after v1 (Jonas).** ADR-0006 stays: v1 has no public plugin API and keeps its built-in registries. This is the one deliberate exception to the bar, although Pelican 1.0 ships a plugin system. The extension API comes after v1, together with the import module, once the native API is stable.
7. **Third-party services opt-in.** Gravatar and UI Avatars, log upload, reCAPTCHA and similar upstream integrations are available but off by default, so the fully local default of ADR-0002 stays.
8. **Languages.** v1 ships the locales Pelican ships. German stays human-reviewed with formal Sie; other locales may start from machine translation and are marked as community-reviewed.

## Consequences

- The release moves out by the effort of the visible gaps, egg shell mode and API compatibility. The audits estimate this in months, not weeks; the work is planned as parallel lanes by area.
- The binding perf gate (TASK-0497) runs once, after the last product commit, because any later product change invalidates it.
- The public parity list, the website's switching pages and FAQ must describe the import module as post-v1 and stop promising anything v1 does not do.

## Amendment 2026-12-27: transfers over shared storage are not in v1 (Jonas)

Pelican can move a server between two nodes that share a storage without copying its files. Halvo v1 does not offer this. Every transfer streams the files, also between such nodes; the result for the user is the same, only slower. This is the second deliberate exception to the bar, next to plugins (item 6).

Reason: Halvo limits the disk space of a server with XFS or ext4 project quotas ([ADR-0034](0034-disk-limits-bind-mount-with-project-quotas.md)), and these file systems must not be mounted read-write on two hosts. NFS, CephFS and OCFS2 do not support the exclusive rename that the handover needs, and GFS2 has no project quotas. The planned switch would have refused every shared storage that is in use today. The feature needs a design for one specific file system first and can follow in v1.x.

The parts of the contract that exist for it stay unused.

## Sources

Internal notes: `v1-audit/` reports A–E4 and `SUMMARY.md` (2026-12-15). [ADR-0005](0005-parity-baseline-pelican-1-0.md), [ADR-0006](0006-no-plugin-api-in-v1.md), [ADR-0007](0007-own-daemon-not-wings-compatible.md), [ADR-0020](0020-panel-api-openapi-first.md), [ADR-0002](0002-v1-fully-local.md).
