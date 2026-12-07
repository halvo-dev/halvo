# ADR-0038: JVM flags are generated from a `runtime: jvm` field in the Halvo egg

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-6)
- **Builds on:** ADR-0012 (own egg format), ADR-0036 (CPU model), ADR-0037 (heap from limit)

## Context

Wings knows nothing about the JVM; every egg writes its own flags into the startup command. That way the heap formula (ADR-0037), `ActiveProcessorCount` (ADR-0036) and a sensible GC choice cannot be applied consistently. Halvo has its own egg format (ADR-0012), so it can describe the runtime explicitly.

## Decision

- The Halvo egg format gets an optional field `runtime`, initially with the value `jvm` (other runtimes later).
- For `runtime: jvm`, halvod generates the JVM options and passes them to the startup command via a placeholder (e.g. `{{JVM_OPTS}}`):
  - heap: `-Xms`/`-Xmx` per ADR-0037;
  - `-XX:ActiveProcessorCount` per ADR-0036;
  - GC profile: **G1 with Aikar's flags** (PaperMC recommendation) up to about 12 GB heap; **generational ZGC** from about 16 GB heap and at least 4 cores available to the server; in between G1. Thresholds are set in the spec and checked by the benchmark (ADR-0033);
  - `-XX:+AlwaysPreTouch`, THP flag only if the host supports `madvise`.
- The flag profiles are versioned data in `contracts/egg/` (not hard-coded in daemon logic) and depend on the Java major version of the image.
- Admins can override per server: choose a profile, add flags, or switch generation off completely.
- Imported Pterodactyl/Pelican eggs have no `runtime` field and run unchanged with their own flags; the import can suggest switching.

## Rejected alternatives

- **Only templates in the default eggs:** no automatism, the ZGC switch stays manual.
- **Like Wings, each egg writes its own flags:** ADR-0036/0037 would only take effect via `SERVER_MEMORY`.

## Consequences

- The egg spec (contracts/egg) needs the `runtime` field and the placeholder.
- The default eggs for Paper, Velocity and Vanilla use `runtime: jvm`.
- The panel shows the effective JVM command line per server (without secrets).
