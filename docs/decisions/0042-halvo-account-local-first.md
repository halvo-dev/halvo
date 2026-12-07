# ADR-0042: Halvo account comes with Pro, local restore comes first

- **Status:** accepted
- **Date:** 2026-12-02
- **Decided by:** Jonas (decision card, 2026-12-02)

## Context

After a long break, a Pterodactyl or Pelican user starts from zero: reinstall, reconfigure the panel, upload the old world by hand. Jonas wants a Halvo account that restores earlier panel settings (with a preview of what and from when) and brings back game servers from cloud backups.

The [roadmap after v1](../roadmap-after-v1.md) (2026-12-02) placed "account and cloud" at position 8. At the same time, Pro features start at position 2 (config doctor) and need a license check, and the earlier idea note already said that the account can replace the license key. Most of the restore flow does not need a cloud at all: each server has its own restic repository with a server description file, and every repository password can be derived offline from the recovery secret (ADR-0023).

## Decision

1. **v1 (no feature beyond parity, only formats):** only the data formats are fixed. Each snapshot carries the server description file (`.halvo/server.json`, architecture 04 §1), now with a format version. The panel additionally writes an encrypted panel profile (settings, roles, eggs, schedules, no secrets) to the backup target. Both formats carry a version number and get migrations.
2. **Directly after v1, Free:** panel profile export and import as a file, and a setup wizard step "restore from an existing backup target": the user enters the old target and the recovery words, sees all earlier servers and profiles with source instance, Halvo version and date, and picks what to restore, section by section.
3. **With Pro (roadmap position 2):** a lean Halvo account for login, license and panel profile sync. No world storage.
4. **Later:** Halvo-hosted storage for game server data (ADR-0043), server parking, moving between machines and shareable server blueprints.

The panel stays fully usable without an account. A local admin login always exists.

## Rejected alternatives

- **Whole cloud package early** (directly after live values): a 24/7 service with billing, GDPR duties and support before v1 has users.
- **Keep everything at position 8:** Pro would need a separate license key mechanism that the account replaces later.
- **Local restore inside v1:** breaks the pure parity rule for v1 and delays v1.

## Consequences

- The roadmap gets a step 0 after v1: profile export/import and wizard restore (Free).
- Amends ADR-0003: the panel profile format is created in v1 and written to the backup target, but v1 still has no export, import or restore of it. ADR-0004 stays: no user-visible feature beyond parity.
- A v1 task implements point 1 (versioned `server.json`, encrypted panel profile in the backup target).
- The backup architecture (docs/architecture, backups) documents the panel profile and the versioned formats.
- The idea note "Keel account and cloud sync" in the old scope document is superseded by ADR-0042 to ADR-0044.
