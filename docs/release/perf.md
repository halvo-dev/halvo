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

- Measured commit: bf14a8d2d3f5ed36fba5cdb37acfb1e24dccafd8
- Variant: halvod-default
- Bots: 40
- D70 load valid: true
- Memory limit matches L: true
- OOM kills: 0
- MSPT p99: 33.742712 ms
- Healthy / measured ticks: 24011 / 24011
- Container limits: Paper 4294967296 bytes (L 4096 MiB, CPU 200%), Velocity 1073741824 bytes (L 1024 MiB, CPU 100%)
- Seed: 731993
- Builds: paper 1.21.8-60, velocity 3.4.0-SNAPSHOT-563
- Image digests: postgres@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a, eclipse-temurin@sha256:7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511, ghcr.io/pterodactyl/yolks@sha256:b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038
- Harness commit: bf14a8d2d3f5ed36fba5cdb37acfb1e24dccafd8
- Hardware: 4 CPUs, QEMU Virtual CPU version 2.5+; 13977 MiB RAM
- Virtualization: kvm
- Kernel: 6.8.0-117-generic
- Docker: 29.10.2
- Start UTC: 2026-12-22T18:20:31Z
- End UTC: 2026-12-22T20:39:25Z
- Host load at start (1 / 5 / 15 min): 2.38, 1.53, 0.65

## Measured benchmark

| Run | Valid | MSPT p50 / p99 / max (ms) | GC count / total / max (ms) | Paper throttle periods / us | Velocity throttle periods / us | OOM Paper / Velocity / Docker | Keep-alive p50 / p99 (ms) | Status ping p50 / p99 (ms) | Chunks/s |
|---|---|---|---|---|---|---|---|---|---|
| halvod-default #1 | true | 13.952201 / 33.742712 / 63.316495 | 51 / 625.253000 / 20.005000 | 0 / 0 | 0 / 0 | 0 / 0 / 0 | 127.848232 / 948.158678 | 0.501552 / 13.621790 | 9.828153 |

halvod-default #1: 24011/24011 healthy ticks; disconnected bots: []; pregen 6410.258621 s, 63001 chunks, MSPT 0.312947 / 3.865101 / 925.573810 ms.

spark 1m @ 60040 ms: 14.047711 / 25.882740 / 43.141179 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 120003 ms: 14.234186 / 25.274835 / 52.637481 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 180046 ms: 13.818026 / 25.580283 / 52.458919 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 240000 ms: 13.138429 / 23.420820 / 48.907832 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 300055 ms: 13.447708 / 25.093092 / 43.221114 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 360057 ms: 14.210977 / 25.430600 / 45.573282 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 420001 ms: 13.741315 / 25.066151 / 48.616166 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 480041 ms: 13.522889 / 25.433830 / 63.316495 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 540002 ms: 14.103294 / 26.494957 / 58.411147 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 600050 ms: 14.131725 / 25.202415 / 50.936294 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 660048 ms: 13.420857 / 25.310688 / 49.627652 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 720051 ms: 14.135805 / 25.619679 / 51.705806 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 780041 ms: 14.890316 / 28.141774 / 46.535723 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 840045 ms: 14.412943 / 26.401794 / 51.627330 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 900044 ms: 14.282124 / 26.751458 / 45.834493 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 960047 ms: 13.937563 / 25.302034 / 53.645864 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1020048 ms: 13.972287 / 24.725637 / 54.500199 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1080006 ms: 13.344088 / 26.541917 / 47.106706 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1140044 ms: 13.173519 / 23.731030 / 45.470463 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1200003 ms: 16.061785 / 30.199307 / 58.108407 ms (median / p95 / max); p99 unavailable in the public API (D90).
