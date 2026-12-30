# Release performance gate (ADR-0049, amending ADR-0033)

**Release gate: PASS (absolute smoke).**

Since Jonas's decision of 2026-12-16 (report D C4, [ADR-0049](../decisions/0049-release-gate-simplification.md))
the v1 release bar is an **absolute smoke** on the candidate, not a
head-to-head against Wings. The head-to-head of ADR-0033 moves to v1.x: it
runs once on rented bare metal before Halvo makes any public "as fast as
Wings" claim, and it is no release gate. The missed M3 gate (SPEC-0015 D17)
is history and needs no sign-off; the AC-39 harness validation (SPEC-0004)
is deferred with the head-to-head.

## The v1 bar

One run of `halvod-default` on the release test host (the test VPS is
accepted, Jonas 2026-12-13), with the SPEC-0004 load of 40 bots:

- D70 load validity holds (at least 95 % of the planned bots for at least
  95 % of the measured ticks);
- Paper's and Velocity's Docker memory limits match L within 1 MiB;
- zero OOM kills (Paper cgroup, Velocity cgroup and Docker);
- MSPT p99 over every measured Paper tick is at most **50 ms**, one tick
  budget at 20 TPS.

Every other metric is reported, not gated. The run binds to the candidate
commit like every other release record: only release records may change
after the measured commit (see v1-criteria.md).

## The generated record

`release:check` (criterion 4) reads the block after the results marker
below and re-derives the verdict from the recorded values; it does not
trust the PASS line alone. The block must contain exactly these metadata
lines (values are examples):

    - Measured commit: <full 40-character SHA>
    - Variant: halvod-default
    - Bots: 40
    - D70 load valid: true
    - Memory limit matches L: true
    - OOM kills: 0
    - MSPT p99: 31.4 ms

and the status line at the top records the verdict. Hardware, kernel, Docker,
Paper and Velocity versions, image digest, seed, RAM, CPU allocation, start
and end UTC and background load are recorded with it; the raw batch and full
log stay on the runner and are never committed.

[Prepare the isolated Linux amd64 release host and candidate binaries](../../test/perf/README.md).
With Docker running and the standalone bot dependencies installed, run:

```sh
task perf:absolute CANDIDATE=<full-candidate-sha>
```

Both binaries must report that full commit in their version output. The
default paths are `bin/halvo` and `bin/halvod`. Use
`CONFIG=/absolute/path/run.json` for prebuilt binaries at other paths.
The task writes the record and exits nonzero if the attempt fails.
Criterion 4 accepts evidence for the candidate itself or a descendant
whose only changes are release records. Repeat the command for each new
candidate that changes source.

Spark comparison metrics are median/p95/max; **Spark p99 is unavailable** in
the pinned public API and is never filled with p95. This is the
coordinator-approved SPEC-0004 D90 clarification of D33; see the
[Spark API implementation](https://github.com/lucko/spark/blob/master/spark-common/src/main/java/me/lucko/spark/common/util/ImmutableDoubleAverageInfo.java).
The bar uses the p99 of **every measured Paper tick** from the probe.

## Head-to-head against Wings (v1.x)

Read [the harness safety and prerequisites](../../test/perf/README.md) first:
the harness refuses any existing container and restarts/reconfigures Docker.
Use an idle, disposable native Linux amd64 machine with no other E2E or
benchmark running; for the public comparison, rented bare metal.

```sh
task build
pnpm --dir test/perf/bots install --frozen-lockfile --ignore-workspace
# Optional: CONFIG=/absolute/path/run.json; default paths target this checkout.
task perf:gate PREFLIGHT=true
task perf:gate DEDICATED=true
```

Preflight only reads the host's production state, Docker context, containers,
bridges and firewall and checks local input files. It downloads nothing,
restarts nothing and produces no performance verdict. `DEDICATED=true` is the
operator's explicit acknowledgement of the measurement machine.

The comparison runs `wings-default`, `halvod-default`, `halvod-dedicated` in
A B C × 3 order with the SPEC-0004 D31–D33/D43 budgets (radius 2000; 40 bots;
120 s warm-up; 1200 s measurement; three repetitions per variant). Its D32
criterion, median `halvod-default` MSPT p99 ≤ `max(1.05 × Wings median, Wings
median + 1 ms)` with zero OOM kills, decides the public claim, not the
release.

<!-- gate-results -->

- Measured commit: 183dab1926ea484458dddd6ef80d20926b2cfe98
- Variant: halvod-default
- Bots: 40
- D70 load valid: true
- Memory limit matches L: true
- OOM kills: 0
- MSPT p99: 27.973104 ms
- Healthy / measured ticks: 24017 / 24017
- Container limits: Paper 4294967296 bytes (L 4096 MiB, CPU 200%), Velocity 1073741824 bytes (L 1024 MiB, CPU 100%)
- Seed: 731993
- Builds: paper 1.21.8-60, velocity 3.4.0-SNAPSHOT-563
- Image digests: postgres@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a, eclipse-temurin@sha256:7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511, ghcr.io/pterodactyl/yolks@sha256:b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038
- Harness commit: 183dab1926ea484458dddd6ef80d20926b2cfe98
- Hardware: 4 CPUs, QEMU Virtual CPU version 2.5+; 13977 MiB RAM
- Virtualization: kvm
- Kernel: 6.8.0-117-generic
- Docker: 29.10.2
- Start UTC: 2026-12-30T19:16:30Z
- End UTC: 2026-12-30T21:13:51Z
- Host load at start (1 / 5 / 15 min): 0.66, 0.96, 0.59

## Measured benchmark

| Run | Valid | MSPT p50 / p99 / max (ms) | GC count / total / max (ms) | Paper throttle periods / us | Velocity throttle periods / us | OOM Paper / Velocity / Docker | Keep-alive p50 / p99 (ms) | Status ping p50 / p99 (ms) | Chunks/s |
|---|---|---|---|---|---|---|---|---|---|
| halvod-default #1 | true | 12.060696 / 27.973104 / 1353.791195 | 57 / 603.927000 / 18.722000 | 7 / 469976 | 0 / 0 | 0 / 0 / 0 | 93.661786 / 854.873709 | 0.256484 / 12.578556 | 11.831631 |

halvod-default #1: 24017/24017 healthy ticks; disconnected bots: []; pregen 5324.794326 s, 63001 chunks, MSPT 0.239477 / 1.837846 / 381.583687 ms.

spark 1m @ 60002 ms: 12.766869 / 23.118957 / 96.423152 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 120002 ms: 12.221744 / 22.107581 / 47.785311 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 180005 ms: 12.161341 / 21.558892 / 30.966486 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 240002 ms: 11.803996 / 20.395419 / 32.620230 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 300008 ms: 12.035396 / 21.597968 / 40.490501 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 360011 ms: 12.301124 / 22.086474 / 35.722016 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 420054 ms: 13.736964 / 26.838525 / 79.381358 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 480001 ms: 12.145099 / 22.339636 / 37.592027 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 540001 ms: 11.923558 / 21.323395 / 37.446660 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 600000 ms: 11.912508 / 21.791856 / 36.019260 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 660057 ms: 11.727716 / 21.618848 / 420.208197 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 720049 ms: 11.564697 / 20.926033 / 49.021170 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 780047 ms: 11.960419 / 21.280187 / 38.129851 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 840002 ms: 11.413071 / 19.530943 / 33.569582 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 900047 ms: 11.869312 / 21.786732 / 1353.791195 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 960001 ms: 11.940747 / 22.629628 / 35.452522 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1020046 ms: 11.613711 / 20.479411 / 43.869824 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1080001 ms: 12.390792 / 23.126157 / 37.109623 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1140009 ms: 12.207220 / 21.455588 / 43.281007 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1200007 ms: 12.707703 / 23.228715 / 48.478570 ms (median / p95 / max); p99 unavailable in the public API (D90).
