# CI test selection, caches and quarantine

Pull requests, drafts and ready ones, run what their change can affect. Pushes
to `main`, release candidate tags, the weekly schedule and manual runs execute
everything. [CI in two stages](ci.md) describes the events and the gates.

## The table

`tools/ci/testselect/rules.go` maps changed paths to jobs. It is the only place
that decides; `ci.yml` and `release-gates.yml` ask it with `testselect plan`, and
`go lint` always runs. A path can match several rows and then needs the jobs of
all of them.

| Source | Decides | Kept complete by |
|---|---|---|
| `fullRunRules` | paths that need every job | `TestFullRunCoversSecurityCriticalPaths` compares them with `AGENTS.md` §6 |
| `pathRules` | paths outside the Go import graph: SPA, E2E specs, images, install scripts, documents | every tracked file must match a rule or a package |
| Go import graph with `goJobs` | jobs that test a package the change can reach through imports | `TestGoJobsMatchTheWorkflow` compares the packages with `ci.yml` and the Taskfile |
| `buildJobs` | jobs that build a program and run it, such as the E2E jobs | the same graph, non-test code only |
| `outsideReads` | Go tests that read files outside their package or build a program | `TestOutsideReadsAreComplete` |
| `harnessReads` | files the harness unit tests read; they run in the job `e2e` | `TestHarnessReadsAreComplete` |

What derives from what:

- A change in `internal/shared` selects every package that imports it, in the
  panel, the daemon and the tools, and with them the jobs of those packages.
- A contract, a generated file or a migration needs everything, because the
  import graph does not connect it to the SPA and to the other program.
- Test files, embedded files and `testdata` count as inputs of their package.
  Files behind build tags count too: the graph is read with every tag CI uses.
- A renamed file counts with both names. A deleted Go package has no importers
  left to ask, so it needs everything.

When it is not sure, the plan runs everything or fails:

- A path that no rule names, a Go file without a package and an empty change
  select every job.
- An unreadable event, a missing base commit or a failed `git diff` or `go list`
  fails the plan. Then no planned job starts and the required checks are red.

One gap is known: a Go test that walks the tree from a variable is invisible to
`TestOutsideReadsAreComplete`, so its row must be added by hand. The full run on
`main` notices a wrong plan there. The search for minisign secret keys is such a
test (`internal/shared/release`); it runs for every change, and
`TestPlanInvariants` checks that.

Print the plan of the checked-out branch, or of a list of paths:

```sh
go run ./tools/ci/testselect plan -base origin/main
go run ./tools/ci/testselect plan -files changed.txt
```

### What a change costs

Runner minutes from the recorded job times in `times.json`, December 2026.
`TestSampleChanges` keeps the job lists, and the limits for documents (40) and
the SPA (200).

| Change | Jobs besides `go lint` | Minutes |
|---|---|---|
| documents | shards 1 and 3 | 23 |
| one SPA component | shards 1 and 3, web tests, all E2E jobs, the browser suite (job `a11y`) | 197 |
| one SPA unit test | shards 1 and 3, web tests, release evidence | 36 |
| one E2E spec | shards 1 and 3, all E2E jobs (the changed spec and the smoke flow), the browser suite, release evidence | 194 |
| one daemon package | the shards, release tool, attack, database host, daemon root, all E2E jobs | 201 |
| one test file of it | the shards, attack, database host, daemon root, release evidence | 76 |
| one panel package | as for the daemon, and restic panel, release gates | 220 |
| the release tool | shards 1 and 3, release tool, attack | 53 |
| security-critical path, migration, contract, installer, workflow, lockfile, unknown path | every job | 317 |

E2E jobs count with their full time here, so an E2E spec costs less than shown.
Shard 3 holds the repository's own checks, which read documents and all sources,
and shard 1 the search for secret keys, so both run for every change.

## Go tests

`go run ./tools/ci/testselect go` diffs the tested merge commit with its first
parent, the state of the base branch it was built on; the base SHA of the event
can be older. A checkout that is not that merge commit is compared with the
merge base of the event's base SHA. The selector preserves NUL-separated Git filenames and
fails on unreadable events, missing commits or a failed package listing.

The selector reads `go list -deps -test -json ./...`, including test variants,
and walks reverse dependencies from changed package directories. Test-only
imports, embedded files and `testdata` changes count. Tagged integration jobs
build their own graph with the same tags and retain their existing race settings
and timeouts. Each job intersects the result with its package scope;
the selector does not broaden a root or restic job into unrelated packages.

The packages follow the same table as the jobs. Any Go or SQL change selects
`internal/panel/auth`, because its writer test scans the repository.

Inspect a plan without running tests:

```sh
go run ./tools/ci/testselect go -dry-run -base origin/main
go run ./tools/ci/testselect go -dry-run -full
go run ./tools/ci/testselect go -dry-run -tags halvo_restic -- ./internal/panel/backups
```

Pure packages run with `-race` and can reuse successful Go test results. Their
commands omit both `-count=1` and `-shuffle=on`: Go 1.27's cacheable test flags
exclude `-shuffle`. Packages with direct or transitive network, database,
subprocess, syscall or testcontainers imports run with `-count=1 -shuffle=on`.
Unknown dependencies and tagged suites are uncached. This deliberately classifies
some pure tests as external when they share an integration helper. Each group
still records AC evidence through `tools/accheck run`.

Wiring checks use `go run ./tools/ci/testselect wiring`. This read-only command
emits the parsed Taskfile/workflow configuration and argv from the execution
builders. It lets checks follow AC instrumentation and tagged-suite cache policy
through the selector, including sudo and per-task working directories.

### Shards

Three jobs split the packages by measured time, and `tools/release`, a module of
its own, runs in the job `go tests (release tool)`. `times.json` holds the seconds
of every package. `TestShardsAreBalanced` fails when a shard has more than 125 %
or less than 75 % of an even share, and a full shard that takes 40 % more or less
than expected prints a warning. To renew the times, take at least three full
runs of `main`. The command prints the file with the median per package, so one
slow runner does not count: the same shard took 8 to 14 minutes in four runs.

```sh
gh run view <run id> --log > run-1.log   # and the others
go run ./tools/ci/testselect times -source '<run ids>, <date>' run-*.log
```

On 2026-12-26 the split was:

| Shard | Packages | Package seconds | Of an even share |
|---|---|---|---|
| 1 | `cmd`, `deploy`, `internal/daemon`, `internal/panel/auth`, `internal/shared`, `test` | 1158 | 97 % |
| 2 | the rest of `internal/panel` | 1161 | 97 % |
| 3 | `gen`, `tools`, `internal/panel/httpapi` | 1266 | 106 % |

The shards test three packages at a time (`-p=3`). Seconds of the test step on
the hosted runner (4 cores, 16 GiB), two runs each, without a build cache except
for shard 3, and with `internal/panel/auth` still in shard 3:

| Shard | `-p=2` | `-p=3` | `-p=4` | Least free memory with `-p=3` |
|---|---|---|---|---|
| 1 | 770, 715 | 470, 483 | 492, 691 | 11.1 GiB |
| 2 | 697, 897 | 509, 440 | 412, 729 | 10.7 GiB |
| 3 | 1062, 888 | 811, 594 | 769, 978 | 11.2 GiB |

`-p=3` was faster than `-p=2` in every pair, by 28 to 40 % on average, and never
used swap. `-p=4` varied more and was slower than `-p=3` on average.

### Restic jobs

The three restic jobs run only the packages that have `halvo_restic` files:
`internal/shared/restic`, `internal/panel/backups` and
`internal/daemon/{archive,backup,transfer}`. The Go shards and `daemon-root` run
every other test of these trees. A new package with such a file must be added to
the job and to its `task test:restic:*`; `TestResticJobsCoverTaggedPackages`
fails until it is.

### Tests with the tag `halvo_e2e`

The programs of the end-to-end tests have code that no release has: they reach
test origins and a node without TLS. A step of the job `go lint` runs the tests
of this code, because the job runs for every change, has built the same packages
without the race detector, and the tests need no Docker. The selector still
leaves out the packages that a pull request cannot affect.

The step names its packages and filters the tests by name, so that it does not
repeat the ordinary tests of these packages. `TestE2ETagStepRunsEveryTest`
fails for a test behind the tag that the step does not run. A test file that
needs a file with `!halvo_e2e` needs that line too. `task lint` notices a
missing one with `go vet -tags halvo_e2e ./...`.

### Attack proof mapping

`attackcheck check` follows the selector invocations in `ci.yml`, including
commands reached through Taskfile targets. It maps the `go`, Restic, daemon-root
and database-host jobs to their package scopes and `-run` filters. E2E jobs map
through their Taskfile target to `testselect playwright`. Echoed commands,
dry runs and steps or jobs with `continue-on-error` cannot supply proof.
Conditions must match the reviewed fork guard, the job's own entry in the CI
plan, the existing matrix guard or `!cancelled()`. Event/ref restrictions and
failure-only gates are rejected; an unsupported expression needs a mapping
review before its results count.

The effective working directory follows workflow defaults, job defaults and
step overrides in that order. Only an unset directory or literal `.` is
accepted, and Taskfile targets must also use the repository root. Package
scopes use root-relative string matching, without module discovery or
`go list` resolution. Other directories, module import-path arguments and
shell directory changes are unsupported and cannot supply mapped proof.

Go proofs in the S-rule table and priority-high threat proofs must have a
blocking execution path. Quarantined Go tests cannot supply that proof. Static
mapping checks eligibility in a full run; they do not claim that a reduced run
executed a test.

`attackcheck -release -results DIR` still requires actual passing results for
the clean candidate commit, identified by `DIR/commit.txt`, and the verdict of a
green full run on it in `DIR/ci-verdict/`. Artifacts named
`ac-results-JOB` or `ac-results-JOB--LEG` count only for that mapped job and
package/test scope. Missing results fail even when the full matrix could run
the proof. A failed or skipped test, or a failed package in a mapped job,
overrides a pass. Local and manual evidence cannot replace these CI results.
Go proofs must still be executable in the checker's default build; this mapping
does not add support for proofs available only behind build tags.

## Playwright

Every E2E Taskfile target invokes `testselect playwright`. A pull request that changes
individual specs runs those specs plus `m1-flow.spec.ts` as a smoke flow. Existing
Playwright project dependencies still run, so a selected flow receives its setup.
Shared harness, application, backend, fixture and configuration changes run all
specs in that target's suite. A documentation-only change selects the smoke flow if
the plan starts an E2E job. Unknown application dependencies are
handled conservatively; the selector does not infer a feature from a filename.

```sh
go run ./tools/ci/testselect playwright -dry-run -base origin/main
```

## Persistent Go caches

Both self-hosted runner profiles receive `GOCACHE` and `GOMODCACHE` through the
runner service's environment file. They live under `/var/lib/halvo-ci/cache`,
outside disposable job directories. Root test commands use separate root-owned
`root-go-build` and `root-go-mod` directories, so they cannot make the runner's
caches unwritable after a sudo step. Self-hosted jobs disable setup-go's remote
cache restoration; hosted runners retain it.

The locked cleanup hook calls `go-cache-trim.sh` between jobs. It retains caches
until they exceed 12 GiB in total or seven days have elapsed since the last trim,
then empties all four caches. The limit is checked after every job, so a single active
job can temporarily exceed it. The disk guard remains responsible for low-space
recovery. Provisioning and the reviewed-hook update both install the trim script;
updating the checkout alone does not update a running runner's service settings.

## Hosted Go caches

On hosted runners `setup-go` restores one cache per key and saves it only if
the key is new and the job succeeded. It never overwrites one, so with a shared
key the first job to finish decides the content, and that was a short job with
few packages. Each job that builds much therefore has a key of its own:
`go.sum` plus one file in `tools/ci/go-cache/`. All E2E jobs build the same
programs and share the key `e2e`. The other jobs keep the default key: the short
ones, and Go shards 1 and 2, whose time goes into a few long test packages. A
cache of their own did not make those two faster.

- Only `main` saves entries, and pull requests read them. A pull request that
  changes `go.mod`, `go.sum` or a key file would find none and save a set of its
  own, so the CI plan turns the Go cache off for it (`go_cache`), and also for a
  tag and a manual run of another branch. Measured once, the jobs without a
  cache took about 19 runner minutes more in total. In the month before, 4 of 89
  commits were of this kind.
- The content ages as the code changes. To refill a cache from `main`, raise the
  number in its key file. A `go.sum` change refills every cache with a key file.
  The default key follows `go.mod` instead.
- Root test commands keep their own uncached directories below `/root`.
- `task lint` keeps golangci-lint's results in the same directory. The jobs that
  fuzz drop the generated corpus before the cache is saved.
- GitHub evicts the least recently used entries above 10 GB per repository. On
  2026-12-25 the 9 entries of `main` took 5.74 GB, and those of the pull request
  that added the key files 6.07 GB. Three exceptions still save outside `main`:
  `e2e-eggs.yml` on a pull request that changes `go.sum` (one entry, about
  1 GB), the job `release-gates` on a pull request that changes `go.mod`, and a
  pull request that runs after a new key was merged and before the run of `main`
  has saved it. Check the total with `gh cache list` before you add
  a key.

## Quarantine

`tools/ci/quarantine.json` records exact test IDs, a reason, an owner task,
`approved_by: coordinator`, a date and `follow_up_task`. Missing approval or
follow-up metadata is refused. `testselect check` also rejects protected security
packages, `TestAttack*` and fuzz targets, build-tagged Go files, and Go files or
packages carrying `T-<category><two digits>`, `G1-GAP`, `S-NN` or Security comments. Threat markers
include their category letters, for example `T-D05`.

The Go validator makes one package-level exception for `TestHelloLargePayload`
in the protected servers package. It still rejects security markers on that
function. Node entries are limited to the approved runner-clock timing test.
Mark new security tests with a Security comment so the package scan can identify
them.

Blocking Go and harness commands exclude only these exact IDs. The CI quarantine
step runs each entry once, reports PASS/FAIL in the job summary and remains
non-blocking. A Go attempt reporting no matching tests fails. The step preserves
a failing exit code; no automatic retry converts a failure into a pass.
Quarantine results are separate from blocking AC evidence.

`TestHelloLargePayload` is back in the blocking Go suite (TASK-0428). It uses
protobuf padding to send a near-1-MiB HTTP/2 request with one real command.
`TestHelloBudgetSecurity` checks acceptance of exactly 4,000 bindings,
rejection of 4,001 bindings and hold/startup preservation after truncated Hello
messages. The runner-clock follow-up (TASK-0351) tracks replacing subprocess
deadlines that depend on host load with deterministic fixture completion.

```sh
go run ./tools/ci/testselect check
task test:quarantine
```

Remove an entry after its fix passes the focused test under the conditions that
caused the flake. Keep the security assertions in the blocking suite.

## Force a full run

Start `ci`, `release gates` and `e2e-eggs` by hand for the branch
([CI in two stages](ci.md)). Locally, set
`HALVO_CI_FULL=1` on any Taskfile command to bypass selection:

```sh
HALVO_CI_FULL=1 task test
HALVO_CI_FULL=1 task e2e
```

Full selection still runs quarantined tests in their separate reporting step.
Use `task test:quarantine` as well when reproducing all CI test attempts locally.
