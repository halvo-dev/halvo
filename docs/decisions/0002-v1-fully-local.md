# ADR-0002: v1 runs fully local, Halvo account and cloud sync only after v1

- **Status:** accepted; the post-v1 account and cloud plan is detailed in [ADR-0042](0042-halvo-account-local-first.md) to [ADR-0044](0044-cloud-backup-key-random-passkey-emergency-kit.md)
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item 1)

## Context

`02-halvo-scope-v1.md` contained the idea of a Halvo account ("Sign in with Halvo") with cloud sync for the panel profile, server blueprints and backups. At the same time, it had been decided that Paid v1 runs locally. An account with sync brings a cloud service from day 1: operations, GDPR obligations, connector security (see guardrails in 04).

## Decision

v1 is fully local. In v1 there is no Halvo account, no cloud sync and no hosted panel. The idea remains for the time after v1.

## Rejected alternatives

- **Halvo account with free panel profile in v1:** strong reason for an account, but cloud operations from day 1.
- **Hosted panel (like Coolify Cloud), users only install the daemon:** greatest security responsibility, does not fit v1.

## Consequences

- In v1, practically no data leaves the operator's instance (exceptions: update check, egg index, log upload only on click).
- The connector guardrails in 04 only become relevant with the cloud.
- The Halvo account as a replacement for the license key is dropped for v1; see ADR-0017.
- See also ADR-0003 (no profile export in v1).
