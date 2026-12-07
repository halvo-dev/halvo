# ADR-0029: Two-factor for admins stays configurable as in Pelican

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card T-E3)

## Context

An admin account controls eggs, images, mounts and all nodes. In the threat model, "attacker → panel admin → all nodes" is the chain with the greatest damage (`docs/architecture/threat-model.md` §5). Pelican does not make two-factor mandatory for admins but lets the operator choose.

## Decision

- Two-factor (passkey or TOTP) is **not mandatory** for admin accounts.
- The operator can require two-factor for admins and/or all users via a setting, as in Pelican (parity, ADR-0005).
- Default: off.

## Rejected alternatives

- **Mandatory for admins:** stronger against account takeover, but without a parity need and with more friction when getting started.

## Consequences

- Chain 3 has one protection layer less. What remains:
  - the local daemon policy for mounts and images (T-P04),
  - the rate limit per account and IP (S-09),
  - the activity log,
  - the session overview.
- **Recommendation without enforcement:** the setup wizard prominently offers the passkey for the admin account (09-installation, step 3). The panel shows admins without a second factor a persistent notice.
