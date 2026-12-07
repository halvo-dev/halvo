# Release performance gate (ADR-0033)

**Release gate: NOT RUN. No passing performance gate is claimed.**

**M3 gate status (SPEC-0015 D17): never passed in the available repository
evidence.** TASK-0035 records only the harness's pre-gate part and explicitly
leaves its full validation pending; no dedicated-machine gate report is present.
This is a release finding. The release run must pass, and Jonas must record in
`docs/release/v1-criteria.md` that it also stands in for the missed M3 gate.
That sign-off stays empty until Jonas makes it (D23).

Smoke evidence is kept with the release evidence (`perf-smoke/`, internal notes).
It proves the bounded measurement path on an isolated VM; it supplies no M3 or
release gate verdict. VM measurements are never dedicated-host gate numbers.

Spark comparison metrics are median/p95/max; **Spark p99 is unavailable** in
the pinned public API and is never filled with p95. This is the
coordinator-approved SPEC-0004 D90 clarification of D33; see the
[Spark API implementation](https://github.com/lucko/spark/blob/master/spark-common/src/main/java/me/lucko/spark/common/util/ImmutableDoubleAverageInfo.java).
The binding gate still uses the p99 of **every measured Paper tick**, plus
zero OOM kills; that gate is unchanged.

## Binding run (Jonas or an operator)

Use an idle, disposable, **dedicated native Linux amd64 machine**, with no other
E2E or benchmark running. Never run the benchmark on a developer machine or on a
VM host shared with other work. Read [the harness safety and prerequisites](../../test/perf/README.md): the
harness refuses any existing container and restarts/reconfigures Docker. Keep
the full raw batch and private recovery state on the runner; never commit it.

Build the candidate and install the existing pinned bot dependencies, then:

```sh
task build
pnpm --dir test/perf/bots install --frozen-lockfile --ignore-workspace
# Optional: CONFIG=/absolute/path/run.json; default paths target this checkout.
task perf:gate PREFLIGHT=true
task perf:gate DEDICATED=true
```

Preflight only reads the host's production-state, Docker context, containers,
bridges and firewall and checks local input files. It downloads nothing,
restarts nothing and produces no performance verdict. `DEDICATED=true` is the
operator's explicit acknowledgement of the binding machine; agents exercise
only preflight and smoke on an isolated test VM under its lock.

The binding task prepares the pinned reference binaries, runs `gate` with
`wings-default`, `halvod-default`, `halvod-dedicated` in A B C × 3 order, re-parses
the raw batch and replaces only the generated section below. An incomplete or
failing D32 verdict exits non-zero. Record CPU/hardware, kernel, Docker, Paper,
Velocity, image digest, seed, RAM, CPU allocation, raw batch, start/end UTC and
background-load conditions with the full log on the runner.

SPEC-0004 D31–D33/D43 budgets: radius 2000; 40 bots; 120 s warm-up; 1200 s
measurement; three repetitions per variant. Median `halvod-default` MSPT p99
must be ≤ `max(1.05 × Wings median, Wings median + 1 ms)`, with zero OOM kills
in every default Halvo run. Every tick is measured by the probe. Both platforms'
actual Docker memory limits must match L within 1 MiB. D70 load validity remains
mandatory. Dedicated-core and all other metrics are reported, not gated.

<!-- gate-results -->

No binding run yet. Hardware, kernel, Docker, Paper version, seed, full results,
and pass/fail will be written here by `task perf:gate DEDICATED=true`.
