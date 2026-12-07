# ADR-0015: Panel and daemon under AGPL-3.0, contributions with CLA

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Legal 1")

## Context

Pelican Panel is AGPL-3.0, Pterodactyl and Wings are MIT. From v2 on, a closed Pro module is supposed to dock on. AGPL does not prevent commercial competition, but it enforces disclosure of changes, even for hosted copies. A closed module on an AGPL panel needs a CLA or an explicit plugin exception for third-party contributions (04, licenses). In 04 this was listed as an open decision "before the first public release".

## Decision

Halvo Panel and Halvo Daemon are licensed under **AGPL-3.0**. External contributions are only accepted with a signed **CLA**.

## Rejected alternatives

- **AGPL-3.0 with plugin exception, without CLA:** explicitly allows closed modules; the exception must be worded cleanly, later license changes are hardly possible without a CLA.
- **MIT:** maximally open and contribution-friendly, but anyone may resell Halvo closed-source.
- **Apache-2.0:** like MIT with a patent clause, likewise no protection against closed forks.

## Consequences

- The CLA keeps the closed Pro module in v2 and later license changes possible, but deters some contributors.
- Before the first external contribution, the following is needed: CLA text (legally reviewed), a tool for signing (e.g. a CLA bot in the repo), `LICENSE`, a note in `CONTRIBUTING.md`.
- **Important for agents:** code from the **Pelican Panel (AGPL, third-party authors)** must not be copied. It would be AGPL-compatible, but there is no CLA for it, and it would block a later closed Pro module or a license change. Code from **Pterodactyl and Wings (MIT)** may be used while preserving the license notice. The analyses describe behavior; reimplementing from them is unproblematic.
- SDKs, plugin interfaces and connector can later be under MIT (candidates from 04), Pro module and cloud proprietary.
- The public commitments from 04 (what is open, what works without the cloud, what remains after cancellation) remain open until v2.
