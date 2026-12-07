# ADR-0040: Contract freeze after cross-review, approved licenses and image-pull host recommendation

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (interview with the coordinator, 2026-11-23)

## Context

The agents ran three specs (SPEC-0001 to SPEC-0003) end to end. Several points were left open for Jonas: how contracts get frozen, two dependency licenses outside the allowlist, the open S-06 exception for image pulls (SPEC-0002 B2(b)), and the strict startup program rule (SPEC-0002 D57).

## Decision

1. **Contract freeze.** A contract (`contracts/`, `gen/`) is frozen once its cross-review by the other agent passed and the coordinator merged it into the integration branch. Parallel implementation tasks may start from it. Jonas reviews the contracts later in the integration pull request to `main`. A change to a frozen contract needs a new contract task. The rule "contracts change only in a dedicated contract task" in AGENTS.md stays.
2. **Licenses.** Approved in addition to the allowlist in `docs/licenses.md`:
   - SQLite (public domain), inside `modernc.org/sqlite`
   - `argparse` (Python-2.0), dev-only transitive npm dependency of the code generation, never shipped
3. **Image pulls (SPEC-0002 B2(b)).** Halvo recommends a separate filesystem for Docker's data-root, as ADR-0034 does for server data. The node installer recommends it, and `halvo doctor` warns when it is missing. Pulls stay limited to the trusted image set with the manifest size check and reservation (SPEC-0002 D33). The residual risk of an unbounded extraction without a separate data-root is documented in the threat model. A separate data-root is not a hard requirement.
4. **Startup program rule (SPEC-0002 D57)** stays strict. Arguments whose last path component is a shell, `env` or `busybox` are rejected too, for example `-Dfoo=/bin/sh`. Affected eggs get a clear import error and can be edited.
5. **Loop volumes** (SPEC-0002 D20, D35, D51) are removed completely in favor of ADR-0034. There is no opt-in.
6. **Benchmark hardware (ADR-0033).** The harness is built and validated on the test VM. The official gate numbers come from a dedicated machine that Jonas provides before the M3 sign-off.
7. **Repository name.** The local folder becomes `halvo`, and the GitHub repository is renamed to `halvo` (private). Nothing is pushed without Jonas.
8. **Brand files.** The fox logo references move to `docs/brand/` with English names. The logo direction of ADR-0032 is not changed by this.

## Consequences

- AGENTS.md and the task workflow describe the freeze rule.
- SPEC-0002 records B2(b) and D57 as decided. SPEC-0004 implements the replacement of the loop volumes (ADR-0034).
- The spec decisions that are still pending are reviewed through a short review list, not one by one.

## Amendment (2026-11-23, later the same day)

9. **Benchmark fixture licenses (ADR-0033).** Approved as a scoped, test-only exception to the license allowlist: Pelican Panel (AGPL-3.0) and Pelican Wings (MIT) as black-box reference, Paper, Velocity, Chunky and the spark runtime (GPL-3.0), Temurin JDK (GPLv2 with Classpath exception), and the database the Pelican Panel needs. They are downloaded at runtime only inside the benchmark VM under `test/perf/`, pinned by version and hash, never vendored, linked or distributed. Each artifact is listed in `docs/licenses.md` under a separate "test-only fixtures" section.
10. **CPU limit range.** The CPU limit cap is raised from 1600 % to 6400 % (64 cores) in contract and daemon policy, so dedicated cores 1–64 are reachable (SPEC-0004).
11. **Unlimited CPU** keeps `cpu.weight` and `ActiveProcessorCount`, see the amendment in ADR-0036.
