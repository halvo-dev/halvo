# ADR-0037: JVM heap is derived from the container memory limit

- **Status:** accepted
- **Date:** 2026-11-23
- **Decided by:** Jonas (decision card P-5)
- **Amends:** mapping in parity item D-DOCK-03 (overhead multiplier)

## Context

Wings treats the panel's memory value as the heap and gives the container 5–15 % more (multiplier 1.15 up to 2 GiB, 1.10 up to 4 GiB, otherwise 1.05). Metaspace, Netty direct buffers, thread stacks, code cache and, with ZGC, additional GC structures live outside `-Xmx`. With large heaps the extra 5 % is too little, and the kernel OOM-kills the container; for the user that looks like a crash. PaperMC requires `Xms` = `Xmx` and free memory outside `Xmx`.

## Decision

- The panel's memory value is the **RAM of the container** (`memory.max`). Admins plan with real RAM per node.
- For JVM eggs, halvod computes the heap: `Xms = Xmx = limit − reserve`, reserve = max(768 MiB, 15 % of the limit); with ZGC the reserve is larger (value set in the spec, initially 25 %). The formula lives in one place in the code and is covered by tests.
- `SERVER_MEMORY` for eggs is the computed heap in MiB, so imported Pterodactyl/Pelican eggs that use `-Xmx{{SERVER_MEMORY}}M` keep working unchanged.
- Additionally for JVM eggs: `-XX:+AlwaysPreTouch`; `-XX:+UseTransparentHugePages` only if the host has THP in `madvise` mode (`halvo doctor` checks it).
- Swap for game servers stays off by default (parity field remains).
- OOM kills are read from `memory.events` and shown in the panel as "out of memory", not as a generic crash.

### Note (2026-11-29, TASK-0227): OOM kills while the daemon is down

`memory.events` only helps while halvod runs, and Docker's `OOMKilled`, the source for an OOM while the daemon is down, misses some OOM kills on cgroup v2: 25 of 100 on the test VPS and 8 of 100 on `halvo-ci` (Docker 29.10.1, containerd 2.x, systemd cgroup driver). The kernel logs each such kill as an `oom-kill:` record that names the killed task's memory cgroup. A SIGKILL exit therefore also counts as an OOM kill **if the runtime finds the kernel's `oom-kill` record for the container's cgroup after `StartedAt`** (SPEC-0004 D19). A missing or unreadable record is "unknown" and leaves Docker's flag as the answer: the kernel ring buffer wraps, and the kernel rate-limits its OOM reports (10 per 5 s).

## Rejected alternatives

- **Wings multiplier (limit = heap × 1.05–1.15):** familiar, but too tight for large heaps.
- **Egg decides freely:** flexible, but inconsistent and error-prone.

## Consequences

- The meaning of the memory field differs from Pelican (container RAM instead of heap). The UI labels it clearly, and the migration/import notes explain it.
- Small servers get a noticeably smaller heap than the number shown (e.g. 2 GiB limit → about 1.25 GiB heap). The UI shows the computed heap next to the limit.
- The benchmark from ADR-0033 checks for zero OOM kills under the same memory budget as Wings.
