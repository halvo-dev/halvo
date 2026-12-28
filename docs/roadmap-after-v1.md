# Roadmap after v1

- **Status:** accepted (order delegated to the coordinator by Jonas, 2026-12-02)
- **As of:** 2026-12-27
- **Sources:** the internal scope and positioning notes, [ADR-0004](decisions/0004-v1-pure-parity.md), [ADR-0006](decisions/0006-no-plugin-api-in-v1.md), [ADR-0042](decisions/0042-halvo-account-local-first.md) to [ADR-0044](decisions/0044-cloud-backup-key-random-passkey-emergency-kit.md), [ADR-0045](decisions/0045-residual-risks-and-threat-narrowing-v1.md) (security follow-ups), [ADR-0046](decisions/0046-v1-scope-full-visible-parity.md) (scope of v1, import module)

This is the order of work after v1. The scope of v1 is every feature of Pelican 1.0 and Pterodactyl 1.x that a user or an admin can see ([ADR-0046](decisions/0046-v1-scope-full-visible-parity.md)); what is still missing for it is in the [parity list](parity/v1-parity-list.md#still-being-built). Positions are an order, not dates. Each step ships on its own; a later step may start before an earlier one ends when they do not depend on each other.

| Pos. | Release | Step | Tier | Depends on |
|---|---|---|---|---|
| 0 | v1.1 | **Local restore**: panel profile export/import as a file, setup wizard step "restore from an existing backup target" with a preview by instance, Halvo version and date | Free | v1 formats (ADR-0042 point 1) |
| 1 | v1.x | **Free extras**: Minecraft live values (TPS/MSPT, chunks, entities), two-stage reboot, local smart alerts (crash loop, TPS trend, disk filling up) | Free | – |
| 2 | v2 | **Plugin API and Halvo Pro start**: public [plugin API](#plugin-api), config doctor (rule-based), lean Halvo account (login, license, panel profile sync) | API Free, rest Pro | 1 |
| 2 | open | **[Import module](#import-module)**: move an existing Pterodactyl or Pelican installation to Halvo. Together with the plugin API (ADR-0046) | open | stable native API |
| 3 | v2.x | **AI assistant**: explains config doctor findings and logs, proposes changes as a diff; only approved excerpts leave the instance | Pro | 2 |
| 4 | v2.x | **Performance history and network check**: TPS/MSPT, RAM, chunks and entities over time; Velocity forwarding, Geyser/Floodgate across a network | Pro | 1, 2 |
| 5 | v2.x | **External monitoring**: uptime checks from outside and a status page | Pro | 2 |
| 6 | v3 | **Halvo cloud storage**: 3 parking slots and a small backup quota, moving between machines | Pro | 2, 5 |
| 7 | v3.x | **Change timeline and upgrade advisor**: local history of config, plugin and version changes; plugin compatibility before a Minecraft update | timeline Free, advisor Pro | 2, 4 |

## Why this order

- **0 first:** small, Free and answers the problem behind ADR-0042 (starting from zero after a reinstall). It only reads formats that v1 already writes.
- **Free extras before Pro:** live values and local alerts are cheap, run fully local and give v1 users visible progress while the plugin API is built. Performance history (4) needs the live values.
- **Plugin API with the first Pro step:** the closed Pro module attaches through it (ADR-0006), and the account replaces a separate license key (ADR-0042). Doing all three together avoids a throwaway license mechanism.
- **AI assistant right after the config doctor:** it explains the doctor's findings, which makes Pro worth paying for early. It is the strongest marketing point.
- **External monitoring before cloud storage:** it is the first small Halvo-run service after the account and builds the operations practice (on-call, status, incident handling) that storing customers' worlds needs.
- **Cloud storage late:** largest operating cost and duty (storage, billing, GDPR, support). By then the account, license and a hosted service already run.
- **Timeline and advisor last:** the timeline is most useful once doctor, history and live values produce events to correlate.

## Import module

v1 cannot take over an existing installation. The import module is planned for that ([ADR-0046](decisions/0046-v1-scope-full-visible-parity.md) §4) and has three parts:

- **Panel data:** users, nodes, allocations, eggs, servers with their variables, subusers, database hosts and databases, and schedules of a Pterodactyl or Pelican panel.
- **Wings nodes:** taking over a node that runs Wings with the server files on it. Halvo's daemon then replaces Wings.
- **Backups:** importing the backups that Pterodactyl or Pelican made.

Running nodes with an unmodified Wings (F1-10b) is not planned, also not after v1. Halvo's daemon does not speak the Wings protocol ([ADR-0007](decisions/0007-own-daemon-not-wings-compatible.md)).

Rows of the v1 audit: F1-01, F1-09, F1-10a, F1-10b, B-01, B-04, B-05, B-16, B-17, E1-G15, E1-G45, E3-038, E3-043, E2-D13.

## Plugin API

v1 has no public plugin API; its extension points are built in ([ADR-0006](decisions/0006-no-plugin-api-in-v1.md)). The API comes once the native API is stable. It is the place for what Pelican offers as plugins, including themes and language packs, and for add-ons that extend Pterodactyl.

Rows of the v1 audit: F2-AO-22, B-06, E2-G12, F4-01, F4-02.

## Parity work for v1.x

These have no position in the order above.

- Features that Pterodactyl 2.0 or later upstream releases introduced (ADR-0046 §2).
- Transfers between nodes that share a storage without copying the files. This needs a design for one specific file system first (ADR-0046, amendment 2026-12-27).

## Later, unordered

- Shareable server blueprints (configs and plugin list, re-downloaded instead of stored)
- Moderation and platform plugins for Minecraft (web bans, player record, reports), then Rust
- Fleet management for hosters
- Elevation-profile console view (planned as TASK-0446, moved after v1 on 2026-12-12)
- Players as a first-class fact (planned as TASK-0447, moved after v1 on 2026-12-12)
- Crash card without the browser clock: an optional `exit {reason, exit_code, occurred_at}` on the console's offline status frame, so the card names the exit of exactly this stop even after two quick crashes or a fast restart; old nodes keep the current 60 s rule (TASK-0476, moved after v1 on 2026-12-12)

## Security follow-ups

Residuals accepted for v1 by [ADR-0045](decisions/0045-residual-risks-and-threat-narrowing-v1.md). They have no position in the order above; each can ship in any v1.x release.

- **Digest-drift notice for egg images (T-L05):** check periodically whether the digest behind an egg image's tag has changed and show a notice that the image is outdated. v1 pulls only by the checked digest and never re-pulls a tag that is already present on a node.
- **Let's Encrypt IP address certificates (T-I04):** for publicly reachable IP-only installs, get a certificate for the IP address through the existing ACME code (`internal/panel/tlsacme`) with the `shortlived` profile (160 hours; [generally available since 2026-01-15](https://letsencrypt.org/2026/01/15/6day-and-ip-general-availability)). NAT and home installs cannot pass the challenge and keep the self-signed certificate with its warning.
