# ADR-0036: CPU model: weight and burst by default, quota only as a ceiling

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-4)
- **Amends:** mapping in parity items D-DOCK-03/D-DOCK-04 (the panel fields stay, the mapping to cgroup v2 changes)

## Context

With `cpu.max`, a container gets a fixed budget per period (default 100 ms). Once it is used up, **all** threads are throttled until the next period (kernel docs, CFS bandwidth control). A JVM with many parallel GC threads can burn through the budget in a few milliseconds; the Minecraft main thread then stands still and a 50 ms tick becomes > 100 ms. Wings maps the panel's CPU limit directly to quota/period and offers CFS burst behind a feature flag; it does not align the JVM's thread count with the quota.

## Decision

- **Fair share via `cpu.weight`**, derived from the server's CPU limit, so servers can use idle CPU as long as the node is not saturated.
- **`cpu.max` only as a ceiling** = the panel's CPU limit (parity: same field, same meaning as a maximum). No CPU fields when the limit is "unlimited" (Java detection issue, as in Wings).
- **`cpu.max.burst` on by default** (up to one full quota), so short spikes such as chunk generation are not throttled immediately.
- For JVM eggs, halvod sets **`-XX:ActiveProcessorCount`** to the quota rounded up, so GC and worker threads match the budget. The egg can override it.
- **Dedicated cores** as an option per server: `cpuset` on whole physical cores, without sharing SMT siblings with another server. The panel shows which cores are taken.
- The daemon reads `nr_throttled` and `throttled_usec` from `cpu.stat` and shows throttling per server in the panel.

## Rejected alternatives

- **Fixed quota like Wings:** simple, but GC threads can throttle ticks.
- **Always dedicated cores:** best latency, but fewer servers per node and rigid planning.

## Consequences

- With weight-based sharing, performance depends on node load; the panel must make throttling and node saturation visible so it is not mistaken for a Halvo problem.
- The benchmark from ADR-0033 measures both the default and the dedicated-core variant.
- Core allocation for the dedicated-core option needs a small scheduler on the panel side (conflict check per node).

## Amendment (2026-11-23, Jonas, interview; ADR-0040)

"No CPU fields when the limit is unlimited" is narrowed: an unlimited-CPU server gets **no `cpu.max`** (no ceiling), but `cpu.weight` still applies (fair share) and JVM eggs still get `-XX:ActiveProcessorCount`, derived from the cpuset or the node's cores instead of a quota. SPEC-0004 D40.
