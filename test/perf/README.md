# Halvo resource benchmark

This opt-in, native Linux harness measures the ADR-0049 release smoke on an
isolated host. It also runs the SPEC-0004 §15 / ADR-0033 comparison of
`wings-default`, `halvod-default`, and `halvod-dedicated`.

## Safety and prerequisites

Use a disposable **Linux amd64** host with Docker ≥29, cgroup v2, Python ≥3.12,
Node ≥24.11, pnpm 12.21.0, `xfsprogs`, `mount`, `nftables`, OpenSSL, and systemd.
Build Halvo/halvod from the same merged checkout; TASK-0032/0033 must be present
for the Halvo variants. The JSON filenames in `run.example.json` are examples:
point them to TASK-0033's embedded default egg documents. No password belongs
in the configuration file.

The driver refuses without `--i-own-this-host` or if
`/var/lib/halvod/node.json` exists or cannot be checked. A run also refuses any
existing Docker container, **running or stopped** (a stopped container with a
restart policy would be started by the Docker restart), an existing Halvo/Pelican
bridge, or the Halvo nftables table. It **does not stop unrelated workloads**.
Every Docker client call is pinned to `unix:///var/run/docker.sock`, the daemon
that is reconfigured and restarted; a `DOCKER_HOST` other than that socket, a
non-default `DOCKER_CONTEXT` or a non-default current context refuses before any
host change, and children never inherit those variables. An exclusive lock
(`/run/lock/halvo-bench.lock`) is held from preflight until after cleanup, so a
parallel second run is refused without touching the host. A host that runs other
Docker services needs isolation before the full validation.

The run changes Docker's `userland-proxy` and `userns-remap`, restarts Docker,
creates an XFS loop filesystem with `prjquota` for the Halvo data directories
on a direct-I/O loop device (`losetup --direct-io=on`, checked as `DIO=1`;
setup refuses a buffered loop because it charges a second page-cache copy of
world writes to Paper's memory cgroup),
and restores the original Docker configuration in `finally`. Nothing disables
seccomp, AppArmor, capabilities, no-new-privileges, limits, or quota enforcement.
Allow disk space for downloaded images and the sparse XFS filesystem
(`2 × disk_mib + 4096 MiB`). Run the benchmark as root; keep the checkout and
its private `work/` / `results/` directories on the benchmark host only.

Only labelled fixture Docker objects or exact container/network IDs created
through this run's APIs enter cleanup. The bridge and nftables table that halvod
(`halvo`, `table inet halvo`) or Wings (`pelican_nw`) create are proven absent in
preflight and recorded as owned before that daemon starts, so a failure at any
bootstrap stage still removes them; halvod's server containers (any
`halvo.server_id` label) are swept for the same reason. Directory removal requires an exclusive
workspace and matching ownership marker; symlinks are not followed outside it.
Anonymous volumes belonging to those containers are removed with the containers.
No global prune, creation-time heuristic, wildcard server removal, or host shell
is used. External processes receive argv lists. Enrollment commands returned by
the panel are never executed; only the typed enrollment fields are used.

## Run

From the repository root, build the binaries and install the existing tooling
from its frozen manifests:

```sh
task build
pnpm --dir test/perf/bots install --frozen-lockfile
go build -o test/perf/bin/halvo-bench ./test/perf/cmd/halvo-bench
go run ./tools/binaries fetch -dir test/perf/bin/backup
sudo test/perf/bin/halvo-bench prepare --i-own-this-host
```

Copy `run.example.json` into the ignored `work/` directory and set its four
absolute input paths. These are local operator choices, never panel responses.
Then run all variants in the required `A B C A B C A B C` order:

```sh
sudo test/perf/bin/halvo-bench run --i-own-this-host --profile validation --variant all --config test/perf/work/run.json
```

`validation`: radius 250, 5 bots, 120 s warm-up, 180 s measurement, 3 repetitions.
`gate`: radius 2000, 40 bots, 120 s warm-up, 1200 s measurement, 3 repetitions.
`smoke`: radius 32, 2 bots, 10 s warm-up, 60 s measurement, 1 repetition,
`halvod-default` only. Preparation, re-verification and the fixture exclude
Wings, Pelican Panel/PHP/MariaDB and stock Pelican eggs entirely. Smoke has no
D32 verdict, even if someone supplies multiple smoke results to the evaluator.
`absolute`: radius 2000, 40 bots, 120 s warm-up, 1200 s measurement,
one `halvod-default` repetition. This profile uses the same Halvo-only
artifact set as the short smoke.
A single `--variant` is useful for diagnosis and produces no evaluable gate.
The driver prints the raw batch directory. Each run first captures the pristine
generated Paper/Velocity configs, stops the bootstrap servers, deletes only that
fixture's bootstrap world, then starts the fixed seed with the benchmark patches.
Before the first Wings start, the fixture seeds Velocity's stock
`default-velocity.toml` from the SHA-256-verified Velocity JAR so the stock egg can
apply its bind setting to a complete configuration.
Pelican installs a disposable Panel + MariaDB and Wings; Halvo installs a
disposable PostgreSQL + panel and enrolls a separate daemon state directory.
The benchmark panel and daemon ignore the host's Halvo environment files,
discard inherited Halvo settings and use a private, empty credentials directory.
The fixture polls for PostgreSQL TCP readiness, then runs the panel migration
once with the time remaining in the same 120-second startup budget.
For the bot phase, the Halvo variants set Paper's `ONLINE_MODE=false` and
Velocity's `FORWARDING_MODE=none` through the client startup API so the next start
preserves the same modes used by Wings. Every variant checks the effective
settings after restart and records them in `effective-network-config.json`.
`eggs/benchmark.json` raises Paper's `max-players` from its stock 20 to 50, and
the check refuses a run whose effective limit is below the profile's bot count.
The Halvo panel uses a temporary loopback TLS certificate, explicitly trusted
by the API client and daemon via `SSL_CERT_FILE`; Secure session cookies and
normal certificate/hostname verification remain enabled.
Both are driven through their own REST APIs. For Pelican, the documented
`p:user:make` artisan command creates a disposable admin; the driver then
logs in through the public admin web form, creates one read/write application
key on the admin "API Keys" form, and uses the application API for the node,
allocations, egg import (raw egg document as the body) and servers. Power
actions use the client API with that admin's web session (session cookie plus
`X-XSRF-TOKEN`), as Pelican's own frontend does, because Pelican refuses
application keys on client routes. Before starting Paper and Velocity, the
fixture polls their client API status until both report `null` (installed), with
a 120-second limit per server. The server directory can appear while Wings is
still completing installation, even with `skip_scripts`. No PHP is injected into
the Panel; keys, cookies and passwords stay in memory. Wings creates its `pelican` system user
on boot; the cleanup removes it only if it did not exist before. Default eggs, upstream versions,
image digests, world seed, route and container RAM are recorded for audit.

After a run (replace `BATCH` with the printed directory name):

```sh
test/perf/bin/halvo-bench report --input test/perf/results/BATCH --output first
test/perf/bin/halvo-bench report --input test/perf/results/BATCH --output second
cmp test/perf/results/first.json test/perf/results/second.json
cmp test/perf/results/first.md test/perf/results/second.md
python3 test/perf/check-fixtures.py
```

The report **re-parses the raw data**, not the previously generated result.
Output goes under `test/perf/results/`; `--output` accepts a basename only.
Batches, artifact pins, JVM/kernel/Docker versions, memory, CPU, seed, route and
bot lock hashes must agree. Reports reject duplicate runs and mixed batches.
Every run retains raw ticks, spark windows, bot events, GC logs, cgroup snapshots,
status pings, and its reproducibility manifest. Invalid runs are marked and never
evaluated. No measurement happens in `task test` or an ordinary `go test`.

## Release tasks (SPEC-0015 AC-05)

`task perf:absolute CANDIDATE=<full-candidate-sha>` runs the release smoke
and writes the criterion 4 record in
[`docs/release/perf.md`](../../docs/release/perf.md). Run from a committed
harness checkout as root on the isolated Linux amd64 release test host.
Start Docker and install the standalone bot dependencies first:

```sh
pnpm --dir test/perf/bots install --frozen-lockfile --ignore-workspace
```

Use the candidate binaries in `bin/` or specify their paths and the source
egg paths in `CONFIG=/absolute/path/run.json`. To build the candidate yourself,
run `task build COMMIT="$(git rev-parse HEAD)"` from its checkout after
installing the web workspace dependencies. Both binaries must report the
specified full SHA. `PREFLIGHT=true` checks the host and fixture paths
without running the fixtures. When staging the harness separately, use
the candidate checkout's default eggs and record both commits. Stop Docker
afterward if you started it for the run.

`task perf:gate PREFLIGHT=true` exercises the read-only host checks without
downloading artifacts, restarting Docker or measuring. `task perf:gate
DEDICATED=true` prepares and runs the ADR-0033 comparison on the dedicated
machine. It re-parses the raw batch into `test/perf/results/gate-release.md`
and exits nonzero for an incomplete or failed D32 decision.
`CONFIG=/absolute/path/run.json` overrides the tasks' default configuration.
Defaults use `bin/halvo`, `bin/halvod` and the
embedded default eggs in this checkout. Smoke defaults to 2048 MiB for Paper,
1024 MiB for Velocity, 200% Paper CPU and 4096 MiB disk per server.
The tasks also fetch the existing pinned backup runtime into the private
benchmark binary directory: current halvod verifies restic on every startup.
Backup and legacy-volume directories are fixture-local and never adopt the
host's default state directories.

`task perf:smoke` runs the short SPEC-0015 AC-05 check on an isolated Linux test VM. Commit the source first;
the task rejects a dirty tree so D24 evidence names the measured commit. Build
the candidate binaries, install bots with their frozen lockfile and ensure
Go, Node, pnpm and Task are on PATH. Do not install tooling during a run.
Write a local script with the following contents (adjust only the checkout):

```sh
set -eu
exec 9</var/lock/halvo-vm.lock
flock 9
export PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
export GOFLAGS=-p=1
unset DOCKER_HOST DOCKER_CONTEXT
cd /path/to/checkout
task perf:gate PREFLIGHT=true
task perf:smoke
```

Then run the script inside the test VM, for example
`ssh <vm-host> 'bash -s' < /tmp/perf-smoke.sh`.

Run local builds and tests under the host's heavy-test lock. Hold the VM lock
throughout. Measure with no other E2E running and record any competing
host load. The smoke task stores the retained full log under ignored
`test/perf/results/`, and commits are reviewed with its generated D24 Markdown
and `.results.tsv` in the release evidence (`perf-smoke/`: under the internal
notes when present, else a printed temporary directory). The TSV derives from
go test JSON and node:test TAP checks of the freshly collected report (bounded profile,
valid population, metrics, zero OOM, excluded Wings artifacts, no gate verdict).
Evidence includes commit, host, command, UTC bounds, exit code, summary, log
SHA-256 and at most 2,000 log lines. A failed run also writes evidence; it is
never a smoke pass. Raw workspaces may contain ephemeral credentials: never
copy or commit them. Preserve them only for local recovery.

`TestSmokeBoundsAndNoGateVerdict` uses an offline report during ordinary Go
tests; the smoke task runs it again with `HALVO_PERF_REPORT` pointing to the
fresh raw-data report. This provides a canonical Go test identity in D24
results for class P without skipping its CI run or measuring during CI.
`check-fixtures.py --profile smoke` verifies only the selected, downloaded
artifacts and rejects copied upstream content without requiring Wings downloads.

## Metrics and validity

- Every bot-phase Paper tick comes from `ServerTickEndEvent`; missing ticks and
  unknown probe protocol versions abort parsing. p50/p99 use nearest rank.
  The ticks must cover the whole bot phase: its start/end markers must span the
  profile's measurement time and agree with the driver's monotonic clock (≤ 15 s
  skew), and the first/last tick must lie within 2 s of the phase edges; a stream
  that lost a prefix or suffix aborts collection.
- Spark's 1-minute comparison statistics are sampled every 60 s using its public API;
  exactly one window per elapsed minute, unique and monotonic, is required.
  SPEC-0004 D90 clarifies the available public statistics to median/p95/max:
  Spark p99 is explicitly `null` and printed as unavailable, never as p95.
  These Spark records use probe version 2; the reader retains version-1 p99
  compatibility. D32 still gates on every tick's measured p99.
- Completed GC pauses are counted once, within the JVM-uptime measurement window.
- Both containers use the same cgroup v2 reader (`cpu.stat`, `memory.events`).
  Counter resets fail collection. Docker's OOM flag is reported separately.
- The bots' `halvobench:keepalive` echo reaches the Paper probe through Velocity.
  This measures client→Velocity→backend RTT even when the proxy terminates vanilla
  protocol keep-alives. Velocity→backend **Minecraft status ping** is a separate
  sampler inside Velocity's network namespace. Neither metric substitutes for the other.
  For the Halvo variants Velocity gets the D12 `bridge_address` alias
  (`srv-…:port`) unchanged; because the sampler enters only Velocity's network
  namespace (not Docker's DNS), it connects to the address Docker registered for
  that alias on the `halvo` bridge and names the alias in its handshake.
- `route.json` fixes seed, spawn spacing and waypoints. The original probe builds
  a fixed walking pad at y=99 and teleports each `hbNNN` bot to its prescribed
  spawn at y=100; the remaining pre-generation area uses ordinary seeded terrain.
  Each identity attempts one connection. Disconnections are reported, never replaced.
- D70 requires ≥95% of planned bots for ≥95% of measured ticks. With five bots,
  all five must be present during a healthy tick. Invalid load aborts the batch.
- D32 compares the three `halvod-default` MSPT-p99 values' median against
  `max(1.05 × Wings median, Wings median + 1 ms)` and requires no OOM in any default
  Halvo run. Dedicated-core results and all other metrics are reported.
- D43 selects the closest Wings memory setting across its discontinuous overhead
  bands, then checks **actual `docker inspect` memory bytes**, within 1 MiB of L.

Bot connections are scheduled five seconds apart in every variant. Bukkit's
existing shared-IP connection throttle remains enabled; the preparation budget
grows with the bot count, and warm-up starts only after the planned population
has joined. Cancelling the runner also cancels pending joins. The measurement
duration and the D70 population threshold are unchanged.

Every Paper variant selects the pinned standalone spark plugin with
`-Dpaper.preferSparkPlugin=true`, so the probe's Bukkit dependency and API
resolve to that version. This property is present in the pinned
[Paper 1.21.8 build 60 source](https://github.com/PaperMC/Paper/blob/29c8822/paper-server/src/main/java/io/papermc/paper/SparksFly.java)
and documented in [Paper's profiling guide](https://docs.papermc.io/paper/profiling/).

## Recovery and retained state

On a normal error or SIGINT/SIGTERM, cleanup stops its services, removes its
objects, unmounts its nested bind mounts and XFS test filesystem, detaches its
loop device, and restores
Docker. A hard kill or power loss can interrupt cleanup: the private workspace
retains `docker-original.json`, the ownership marker and service logs. Inspect
the retained workspace and `cleanup-errors.json` before recovery; never remove
foreign objects or blindly delete a mounted directory. Raw results are retained
after both success and failure. `work/` can contain ephemeral credentials and is
never copied into the report or committed.

## Checks

```sh
go vet ./test/perf/...
gofmt -l test/perf
go test -race ./test/perf/...
python3 -m unittest discover -s test/perf -p 'test_*.py'
cd test/perf/bots
../../../web/app/node_modules/.bin/biome check .
../../../web/app/node_modules/.bin/tsc -p tsconfig.json
node --test route.test.ts runner.test.ts
```

The bot checks reuse the already pinned Biome/TypeScript from the root workspace;
the standalone bot manifests and lockfile stay unchanged (TASK-0030 ownership).
Mineflayer **4.39.0**, Paper API **1.21.8 build 55**, and spark API
**0.1-20240720.200737-2** are the interfaces checked during implementation.

## Test-only fixtures (not distributed)

Pelican Panel (AGPL-3.0, third-party authors) and Pelican Wings (MIT) are black-box,
test-only fixtures. No code from either is copied, adapted, vendored, linked or
shipped with Halvo. The same applies to the other upstream fixtures. Downloads,
compiled jars, images, worlds and results are ignored. The probe source is original
Halvo code, AGPL-3.0. Its jar contains only Halvo classes and `plugin.yml`; compile
APIs are not bundled. The check script compares tracked source hashes against
downloaded files and archive-member hashes, including renamed copies.

`artifacts.lock` is the canonical URL/version/SHA-256/license list. Image references
include their content digest and are pulled by digest. Cached downloads are
reverified before use; mismatches abort before publication or execution.
spark has no versioned release on GitHub, Modrinth or Hangar for Bukkit. The lock
uses the build-numbered artifact of spark's CI (`ci.lucko.me/job/spark/548`), the
URL that spark's own download service resolves for 1.10.196; its SHA-256 equals the
pinned hash. CI retention can prune it, so keep the verified host cache; a missing
or changed artifact fails closed. The driver records the Temurin image's OS
package names, versions and copyright-derived license metadata in
`downloads/jdk-packages.tsv` and embeds it in each manifest.


| Artifact | Version | SHA-256 / image digest | License |
|---|---|---|---|
| postgres | `18.7 (existing Halvo dev fixture)` | `eb63372c1e05c755f55fa30cbd07aecc443676fc6c0fa90b9002d01537841e1a` | `PostgreSQL` |
| adventure-api | `4.24.0 (paper-api compile closure)` | `d8c1d66db0fbaf084e8179b3f2541d9ff64402a7881070a71e8b3c26c26d384e` | `MIT` |
| adventure-key | `4.24.0 (paper-api compile closure)` | `d4f21f4281e89dab345a9004567668794819f9cc483eaff8bfd64c57494a9150` | `MIT` |
| examination-api | `1.3.0 (paper-api compile closure)` | `c9237ffecb05428f6eff86216246ac70ce0b47b04c08ea7ca35020fde57f8492` | `MIT` |
| wings | `1.0.0-rc.1-linux-amd64` | `19dda386e02041da1f1fbcc73f34e4bb01c1fbc2d499aac79a6be3a51ba7f0e8` | `MIT` |
| panel | `1.0.0-rc.2` | `d87f24c19b2511dd4a686cee0a9ad8e99e227792101f651ec7a8102d8a20ae0e` | `AGPL-3.0-only` |
| php | `pelican-panel-1.0.0-rc.2-bundled-php` | `cb717c15da9bcdc93f22a22a02d5460a1ce51fd03f2975b4ce53d745f4cc9ac8` | `PHP-3.01 AND AGPL-3.0-only` |
| mariadb | `11.8.3` | `ae6119716edac6998ae85508431b3d2e666530ddf4e94c61a10710caec9b0f71` | `GPL-2.0-only` |
| jdk | `21.0.8+9-jdk` | `7d1d666ddafac14da0ded6b4b076becf76cf88b31f9d7953a76555cc82f86511` | `GPL-2.0-only WITH Classpath-exception-2.0` |
| yolks | `java-21-index-2026-11-23` | `b92a85667603ad37ae8e762e97942c8542f2b772360e0cb4bf7e527562e9d038` | `MIT AND GPL-2.0-only WITH Classpath-exception-2.0` |
| paper | `1.21.8-60` | `8de7c52c3b02403503d16fac58003f1efef7dd7a0256786843927fa92ee57f1e` | `GPL-3.0-only` |
| velocity | `3.4.0-SNAPSHOT-563` | `fe53021f3168322cb6cb68f78699866fd098df3c306e4359847a10b0d02689ef` | `GPL-3.0-only` |
| chunky | `1.4.40-bukkit` | `2a5477fc80f71012e15ade1ce34dbeb836e17623b28db112492c0f1443c09721` | `GPL-3.0-only` |
| spark | `1.10.196-bukkit` | `30354aecb7bce5d3d59f7b7ae67cbfb52b3a3371622f8330a1b34f1fa472d6ae` | `GPL-3.0-only` |
| paper-api | `1.21.8-R0.1-20250906.215025-55` | `aab18363ca5a1aaadd4e2716ee0de50bc26f352901af962177d86484baff7478` | `GPL-3.0-only` |
| spark-api | `0.1-20240720.200737-2` | `f99a3ba0cd3df1aee7b8f285fe7967a28d9c0cea37fa6621b643da919dcfb819` | `MIT` |
| paper-egg | `fcfd5a3549769ade15127a7577d6d3c397e83b05` | `e3402a31a059e86d6d30ffe4007c94cdbb009117cbb207fa682e04d6e6defa3c` | `MIT` |
| velocity-egg | `fcfd5a3549769ade15127a7577d6d3c397e83b05` | `9bcfe7b61b5a5497d6718b7de5f4612bdd17229bb00f73f14deb71137c875d98` | `MIT` |
