# ADR-0028: User namespaces (userns-remap) are the default on nodes that Halvo installs fresh

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card T-E2)
- **Amends:** recommendation in `docs/architecture/03-daemon.md` §3 ("userns-remap later, not v1")

## Context

In November 2025, three runc vulnerabilities (CVE-2025-31133, CVE-2025-52565, CVE-2025-52881) allowed full container escapes. The CNCF names user namespaces as the most important additional protection layer. With userns-remap, root in the container is only an unprivileged user on the host. Per ADR-0027, isolation must hold against other tenants. Details: `docs/architecture/threat-model.md` T-C01 and §7.

The earlier objections were:

- userns-remap applies to the whole Docker daemon.
- Ownership of bind mounts has to be prepared.

Both go away on nodes where Halvo installs Docker itself (ADR-0021) and creates the server directories itself.

## Decision

- The node installation script sets up `userns-remap` on **freshly installed Docker**. The operator can switch it off.
- The daemon creates server directories with the remapped UIDs and GIDs. The mapping is defined in one place in the code.
- On **existing Docker installations**, Halvo does not change the Docker configuration. `halvo doctor` recommends userns-remap there and explains how.
- The daemon reports to the panel whether user namespaces are active. The panel shows this per node.

## Caveat

M2 (sandbox and egg import) tests the default eggs Paper, Velocity and Vanilla as well as the installers with userns-remap. If the test fails without a reasonable solution, **option B** applies: optional, default off. This will then be recorded as a new ADR.

## Rejected alternatives

- **Optional, default off:** weaker against container escapes; most operators would never switch it on.
- **Only in v2:** a later switch requires changing the owner of all server files.

## Consequences

- A "userns on/off" migration for existing nodes is needed, at least via `halvo doctor` with a `chown` step.
- Images that need real host root do not run on such nodes. For normal game servers there is no need for that.
- Other containers on the same Docker daemon are affected as well. The script points this out when it finds third-party containers.
