# ADR-0033: Performance benchmark against Wings as a gate in M3

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-1)

## Context

Halvo wants game servers to run at least as fast as under Wings, ideally faster. The hardening from ADR-0008, ADR-0027 and ADR-0028 (seccomp, AppArmor, userns-remap, read-only rootfs) has no measurable runtime cost. Real differences come from defaults: CPU quota and throttling, memory limit versus JVM heap, JVM flags, port publishing and the storage path. Without a measurement, "faster than Wings" is only a claim, and regressions in these defaults go unnoticed.

ADR-0018 ("no throughput test") is about the development throughput of the agents, not about runtime performance. This ADR does not contradict it.

## Decision

- A reproducible performance benchmark is a gate of milestone **M3 (core operations, complete server lifecycle)**.
- Setup: same hardware, kernel, Docker version and Paper version for all variants; fixed world seed.
- Load: chunk pre-generation (Chunky) plus bot players on a fixed route; for networks additionally Velocity with one backend on the same node.
- Metrics: MSPT p50/p99/max (spark), GC pauses (`-Xlog:gc`), throttled time from `cpu.stat`, OOM kills, latency Velocity → backend.
- Variants: Wings with default settings, halvod with default settings, halvod with dedicated cores (if that option exists).
- Pass criterion: halvod with default settings is not worse than Wings on MSPT p99 and has no OOM kills under the same memory budget. Exact tolerances are set in the spec.
- The benchmark is scripted in the repo (under `test/perf/`) so it can be rerun before every release (M7).

## Rejected alternatives

- **Only before the release:** problems in CPU and memory defaults would show up late and be expensive to fix.
- **No measurement, only best practices:** the claim would stay unproven.

## Consequences

- A spec for the benchmark harness is needed before M3 starts.
- Requires a dedicated test machine (not shared cloud vCPUs) for stable numbers.
- Wings is only used as a measurement reference; no Wings code is taken over (ADR-0015 rules unchanged).
