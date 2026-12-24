# Upgrade gate (SPEC-0015 D16, D24, D29; ADR-0049)

`task test:upgrade WORK=/var/tmp/halvo-upgrade-UNIQUE` runs as root on
a disposable Linux runner with KVM, with the caller holding `/var/lock/halvo-vm.lock`. It refuses
an existing work directory, an unlocked runner and uncommitted tracked
changes. Never run it against an operator installation. Docker containers,
PostgreSQL, source archives and the nested fresh VM are isolated test data.
WORK defaults to `/var/tmp/halvo-upgrade`; compiler and test scratch use
`WORK/tmp`. Select a filesystem with enough disk space for the
published-version builds and nested VM. In particular, the maintainers' test VM's `/tmp` is only a 4.9 GiB
tmpfs and is too small for the full gate.

Start points are **published versions only** (ADR-0049, report D C7,
Jonas 2026-12-16). `start-points.txt` lists each as `vX.Y.Z[-pre]` and the
full commit of its release tag; the release step adds a version once it is
published. The gate refuses a listed version whose local release tag is
missing or points elsewhere (fetch the tags first). The 14 pre-1.0
`integration/*` merge commits of the private history, confirmed on
2026-11-27, are no longer start points: they are absent from the public
history, and test-build users reinstall (the operator guide says so).

**Before the first published version** the list was empty; v1.0.0-beta.1 is
its first entry. With an empty list the gate records `NoPublishedStartPoint` and the
evidence row "no published start point": the upgrade path still runs
between two locally built candidates, the test-key candidate → candidate+1
self-update and the panel and daemon rollback below. `releasecheck`
accepts that for a pre-release (for example `v1.0.0-beta.1`) with a note;
a stable release needs at least one published start point, the rc.1 →
rc.2 path its users take.

For every published start point the gate:

1. Checks its release tag, ancestry and records the full `git diff
   --diff-filter=MD START..CANDIDATE -- internal/panel/migrations
   internal/daemon/migrate`. Go code/tests may change; published SQL files
   must not be modified or deleted, and persisted daemon migration journal
   phases must not change or disappear. Both rules are enforced separately.
2. Extracts the published source and runs its own `pnpm install
   --frozen-lockfile` and `task build VERSION=<version>`. No published
   source or dependency lockfile is repaired. PostgreSQL 18.6 runs in a
   loopback-only container.
3. Runs the old `halvo migrate --dev`, creates a user through that binary,
   and inserts a node/server fixture. The published daemon store writes
   a persisted server spec and a server file; a restorable archive is
   captured. Starts with a backup schema also get backup catalog metadata.
4. Runs the candidate's normal `halvo migrate` twice, then opens the old
   daemon database twice with the candidate's startup store initialization.
   User/node/server data, the panel signing public key, daemon spec and
   file contents, backup metadata and archive contents must survive.

Published-version checks keep the existing storage paths explicit. SPEC-0012 D53
deliberately provides no automatic relocation from `/var/lib/halvo` to
`/var/lib/halvod`. A development node using the old defaults must retain
its existing state, servers and backup paths explicitly when starting the
new daemon (the corresponding `HALVOD_*` settings in `halvod.env`), or move
that data as an operator step first. The table's "upgraded" verdict proves
preservation at the same configured paths; it does not claim a default-path
move. The fresh-VM package flow separately verifies the new D53 defaults.

The candidate NodeLink test first refuses a node older than the previous
contract minor, then accepts the same identity after its daemon is upgraded.
Versions come from the candidate constants (currently v1.10 / v1.9), rather
than the older v1.9 / v1.8 examples in SPEC-0012 D41. The existing root
daemon migration suite also exercises actual legacy-volume layout migration,
its crash phases and restart recovery.

Finally `test/install/fresh-vm.sh build` builds three throwaway **test-key**
versions of this candidate (0.90.0, 0.90.1, broken 0.90.2). Its existing
SPEC-0012 scenario uses the real panel and daemon self-update helpers and
automatic rollback with Paper running; Docker's container start time must
remain unchanged. This is candidate → candidate+1, not a second source
revision: the next release version is a repack of the candidate, and the
broken release deliberately fails health checks. `fresh-vm.sh run` uses
`flow_adapter.py` around its generated driver: the existing `flow -budget`
option gives the setup prerequisite a bounded one-hour deadline, while all
existing update, rollback, downgrade and running-container assertions remain
unchanged. The report is explicitly relabelled as an **upgrade-only**
composition, preserves the actual install-to-Paper duration and does **not**
claim SPEC-0012 AC-09. A failed child flow still fails the upgrade gate.

The coordinator approved this scope on 2026-11-27: the dedicated
`task test:fresh-vm` command remains separate. Since TASK-0201 (SPEC-0012
D60) it asserts the 120 s panel budget and a 900 s regression ceiling for the
first Paper server; the 120 s / 300 s targets are recorded on the fresh rc.1
VPS with their measurement conditions (RC-INSTALL-BUDGET in the maintainers'
release checklist; only more than twice a target blocks, ADR-0049). The coordinator
reported an earlier 7–11.5 minute spread under VM load; that is context,
not a measurement made by this task. No production release,
signature, tag or upload is made. The existing test-key build seam is used
only in ignored build output and is cleaned by the existing builder.

A published version that cannot be upgraded in place (its own build or
initial migration fails) is recorded as **reinstall required** only when its
commit and expected diagnostic are a reviewed entry of `REINSTALL_REQUIRED`
in `run.py`; that is a release decision, named in the release notes, and no
entry exists. An unknown failure fails the gate for inspection, including
network and runner errors. Candidate build, migration, fixture preservation,
layout, compatibility, self-update or rollback failures fail the gate. The
compatibility table for the operator guide is the start-point table in the
committed evidence report.

D24 evidence is written to `upgrade/` of the release evidence (at the
repository root, else under the internal notes in `$HALVO_INTERNAL_DIR`,
default `internal-notes`; without them to a printed temporary directory): commit,
host, command, UTC times, exit code, classification per start point, full-log
SHA-256, at most 2,000 log lines and `results.tsv`. Full logs and intermediate
artifacts remain in WORK on the runner. For the hosted workflow and artifact
import, see [candidate release evidence](../../docs/release/beta.md#candidate-release-evidence).

Cheap harness checks: `python3 -m unittest discover -s test/upgrade -p
'test_*.py'`. The Go compatibility test needs Docker for its PostgreSQL:
`go test -race -p 2 ./test/upgrade/...`.
