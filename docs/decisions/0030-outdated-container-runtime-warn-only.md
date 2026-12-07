# ADR-0030: For Docker, runc or kernel with a known escape vulnerability, the daemon only warns

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card T-E4)

## Context

Container escapes via runc (CVE-2025-31133, CVE-2025-52565, CVE-2025-52881) and kernel vulnerabilities like CVE-2026-31431 ("Copy Fail") can only be closed by updates on the host. Halvo can detect them, but cannot fix them itself. Details: `docs/architecture/threat-model.md` T-C01, T-C02, S-14.

## Decision

- At startup and regularly, the daemon checks the versions of Docker, runc and kernel. It compares them with a list of known vulnerabilities that ships signed with every release (ADR-0024).
- On a match, it only **warns**:
  - as a notice on the node in the panel, with vulnerability, severity and fix;
  - via notification to the admins;
  - in `halvo doctor`.
- Servers start and keep running normally.

## Rejected alternatives

- **Block new server starts, overridable for 7 days:** more effective, but with a risk of outages and operational effort for operators.
- **Daemon does not start:** takes down the whole node.

## Consequences

- The residual risk of a container escape on unpatched hosts is borne by the operator. ADR-0027 (release blocker) refers to vulnerabilities in Halvo's own code and configuration, not to outdated host software.
- So that warnings are not overlooked:
  - They stay visible until the vulnerability is fixed.
  - They appear on the dashboard.
  - They appear in the activity log.
- The list of vulnerabilities is part of the release process and must be updated when new advisories appear.
