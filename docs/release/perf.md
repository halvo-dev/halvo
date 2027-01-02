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

- Measured commit: ec6acf73c60a0cb71adcc57a10502e66c77b8b4e
- Variant: halvod-default
- Bots: 40
- D70 load valid: true
- Memory limit matches L: true
- OOM kills: 0
- MSPT p99: 24.618967 ms
- Healthy / measured ticks: 24014 / 24014
- Container limits: Paper 4294967296 bytes (L 4096 MiB, CPU 200%), Velocity 1073741824 bytes (L 1024 MiB, CPU 100%)
- Seed: 731993
- Builds: paper 1.21.8-60, velocity 3.4.0-SNAPSHOT-563
- Image digests: postgres@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a, eclipse-temurin@sha256:7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511, ghcr.io/pterodactyl/yolks@sha256:b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038
- Harness commit: ec6acf73c60a0cb71adcc57a10502e66c77b8b4e
- Hardware: 4 CPUs, QEMU Virtual CPU version 2.5+; 13977 MiB RAM
- Virtualization: kvm
- Kernel: 6.8.0-163-generic
- Docker: 29.10.2
- Start UTC: 2027-01-02T07:38:15Z
- End UTC: 2027-01-02T09:24:32Z
- Host load at start (1 / 5 / 15 min): 0.15, 0.27, 0.14

## Measured benchmark

| Run | Valid | MSPT p50 / p99 / max (ms) | GC count / total / max (ms) | Paper throttle periods / us | Velocity throttle periods / us | OOM Paper / Velocity / Docker | Keep-alive p50 / p99 (ms) | Status ping p50 / p99 (ms) | Chunks/s |
|---|---|---|---|---|---|---|---|---|---|
| halvod-default #1 | true | 10.179204 / 24.618967 / 1669.062223 | 59 / 544.162000 / 14.458000 | 2 / 43335 | 0 / 0 | 0 / 0 / 0 | 32.844748 / 285.534944 | 0.158313 / 8.831110 | 13.284753 |

halvod-default #1: 24014/24014 healthy ticks; disconnected bots: []; pregen 4742.353936 s, 63001 chunks, MSPT 0.217645 / 1.727668 / 84.203605 ms.

spark 1m @ 60050 ms: 10.951902 / 20.767438 / 37.479862 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 120000 ms: 10.507051 / 18.940554 / 31.101963 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 180001 ms: 10.624343 / 19.068876 / 52.508643 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 240002 ms: 10.283115 / 19.807343 / 31.958651 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 300061 ms: 10.221264 / 19.923215 / 36.827712 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 360005 ms: 10.709105 / 19.912124 / 40.831252 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 420000 ms: 10.020358 / 18.437050 / 36.320048 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 480048 ms: 10.155671 / 19.824431 / 52.323271 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 540002 ms: 9.964817 / 18.945071 / 1669.062223 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 600047 ms: 10.259773 / 18.010209 / 28.602650 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 660052 ms: 9.797883 / 18.908669 / 38.485814 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 720051 ms: 9.782841 / 18.685984 / 34.584303 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 780007 ms: 9.768869 / 18.689268 / 26.319286 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 840049 ms: 9.854050 / 17.682400 / 31.544569 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 900048 ms: 10.164926 / 19.820558 / 47.625643 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 960002 ms: 9.912338 / 19.615160 / 45.125053 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1020005 ms: 10.221205 / 18.771388 / 60.836216 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1080001 ms: 10.112860 / 18.946451 / 27.487615 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1140063 ms: 9.950126 / 18.400447 / 34.905748 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1200002 ms: 10.479627 / 19.053020 / 35.944719 ms (median / p95 / max); p99 unavailable in the public API (D90).
