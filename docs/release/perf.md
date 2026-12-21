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

- Measured commit: 120056c0db953508337eff297dbd6d1d12750991
- Variant: halvod-default
- Bots: 40
- D70 load valid: true
- Memory limit matches L: true
- OOM kills: 0
- MSPT p99: 32.270733 ms
- Healthy / measured ticks: 24018 / 24018
- Container limits: Paper 4294967296 bytes (L 4096 MiB, CPU 200%), Velocity 1073741824 bytes (L 1024 MiB, CPU 100%)
- Seed: 731993
- Builds: paper 1.21.8-60, velocity 3.4.0-SNAPSHOT-563
- Image digests: postgres@sha256:eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a, eclipse-temurin@sha256:7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511, ghcr.io/pterodactyl/yolks@sha256:b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038
- Harness commit: f33007025a133c530c484bf26e2b0fb5930b0814
- Hardware: 4 CPUs, QEMU Virtual CPU version 2.5+; 13977 MiB RAM
- Virtualization: kvm
- Kernel: 6.8.0-117-generic
- Docker: 29.10.2
- Start UTC: 2026-12-21T17:27:34Z
- End UTC: 2026-12-21T19:32:50Z
- Host load at start (1 / 5 / 15 min): 0.93, 0.33, 0.11
- Nested KVM available: false
- Host Go processes: GOMAXPROCS=2

## Measured benchmark

| Run | Valid | MSPT p50 / p99 / max (ms) | GC count / total / max (ms) | Paper throttle periods / us | Velocity throttle periods / us | OOM Paper / Velocity / Docker | Keep-alive p50 / p99 (ms) | Status ping p50 / p99 (ms) | Chunks/s |
|---|---|---|---|---|---|---|---|---|---|
| halvod-default #1 | true | 13.441255 / 32.270733 / 78.996638 | 53 / 579.617000 / 20.833000 | 4 / 50107 | 0 / 0 | 0 / 0 / 0 | 117.647189 / 923.116884 | 0.378659 / 12.874962 | 10.905724 |

halvod-default #1: 24018/24018 healthy ticks; disconnected bots: [hb038]; pregen 5776.874694 s, 63001 chunks, MSPT 0.276567 / 2.475549 / 1134.546808 ms.

spark 1m @ 60042 ms: 13.147718 / 26.385999 / 47.204933 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 120041 ms: 13.487836 / 23.968871 / 45.364598 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 180042 ms: 13.648761 / 25.082948 / 35.497860 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 240041 ms: 13.799764 / 25.708443 / 74.668210 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 300037 ms: 13.980989 / 24.239468 / 50.752212 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 360048 ms: 13.701773 / 25.812947 / 40.847772 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 420041 ms: 13.152480 / 24.335351 / 48.074206 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 480040 ms: 12.958994 / 24.302909 / 39.380085 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 540046 ms: 13.551478 / 24.640987 / 58.334666 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 600039 ms: 13.172949 / 24.008393 / 40.471172 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 660042 ms: 12.801110 / 24.946255 / 78.996638 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 720037 ms: 13.352474 / 23.822388 / 37.526891 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 780039 ms: 13.200690 / 24.477085 / 56.885282 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 840039 ms: 13.106068 / 24.304740 / 70.277127 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 900039 ms: 13.988450 / 26.487914 / 49.423290 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 960048 ms: 13.430356 / 26.992736 / 56.526473 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1020038 ms: 13.509148 / 25.109170 / 43.464336 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1080048 ms: 13.856557 / 25.958510 / 48.140630 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1140038 ms: 13.532299 / 25.791066 / 64.415086 ms (median / p95 / max); p99 unavailable in the public API (D90).

spark 1m @ 1200038 ms: 13.665051 / 25.318876 / 37.890391 ms (median / p95 / max); p99 unavailable in the public API (D90).
