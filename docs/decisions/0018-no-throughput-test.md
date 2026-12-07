# ADR-0018: No throughput test, building starts directly

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Way of working 2")

## Context

In 04, a throughput test was planned as the next step: have the agents deliver three typical features completely (config import, file sandbox in the daemon, one feature from UI to backend) and measure calendar time, own hours and defects after acceptance. Because the config import moved to v2 together with Pro, the egg import had been proposed as a replacement. According to Jonas, there is no time pressure for the project.

## Decision

There is no separate throughput test. Building starts directly.

## Rejected alternatives

- **Throughput test right after the repo setup** (had been recommended; the three features would have been v1 code anyway).
- **Throughput test after the first specs.**

## Consequences

- **Consciously accepted (Jonas was warned):** whether the large v1 scope (ADR-0005) and Jonas's own review load fit together will only show during building. The same goes for whether the agents deliver security-critical code like the file sandbox in usable quality.
- Recommendation for mitigation: choose the first features to build so that they still answer these questions early (e.g. file sandbox in the daemon and egg import first), and simply log time and defects after acceptance.
