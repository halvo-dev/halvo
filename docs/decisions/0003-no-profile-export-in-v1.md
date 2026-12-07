# ADR-0003: No export/import of the panel profile in v1

- **Status:** accepted, amended by [ADR-0042](0042-halvo-account-local-first.md) (the profile format is created and written in v1; export/import stays out of v1)
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item 1b)

## Context

Per ADR-0002, there is no cloud sync in v1. As a local substitute, an export/import of the panel profile as a file was proposed (settings, roles, own eggs/templates, schedules, without secrets). That would have solved the problem "starting from zero after a reinstall" locally and fixed the later sync format early.

## Decision

v1 gets no profile export/import. The sync format is only created together with the cloud.

## Rejected alternatives

- **Profile export/import in Free v1** (had been recommended): small extra effort, visible advantage over Pelican.
- **Profile plus server blueprint** (configs, plugin list with versions): considerably more effort.

## Consequences

- v1 gets smaller.
- The problem described in 02, "reinstall = starting from zero", remains in v1, as with Pelican.
- Independently of this, egg export (later, ADR-0012) and backups (ADR-0013) remain the only ways to take data out of an instance.
