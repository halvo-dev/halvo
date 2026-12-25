# CI test selection, caches and quarantine

Draft pull requests use affected-test selection. Ready pull requests, pushes to
`main`, release-candidate tags, the weekly schedule and manual workflow runs use
the full set. This follows the draft/full matrix policy of TASK-0349; the matrix
planner remains `tools/release/ci-plan.sh`.

## Go tests

`go run ./tools/ci/testselect go` reads the PR base SHA from the event payload and
diffs its merge base with `HEAD`. It preserves NUL-separated Git filenames and
fails on unreadable events, missing commits or a failed package listing.

The selector reads `go list -deps -test -json ./...`, including test variants,
and walks reverse dependencies from changed package directories. Test-only
imports, embedded files and `testdata` changes count. Tagged integration jobs
build their own graph with the same tags and retain their existing race settings
and timeouts. Each job intersects the result with its package scope;
the selector does not broaden a root or restic job into unrelated packages.

Changes to Go module files, Taskfiles, workflows, CI/release tools, contracts and
known generated-code paths select everything. Deleted or unknown Go package
directories also select everything because the current graph cannot reconstruct
their former importers. Installer and generator changes select everything too.
Any Go/SQL change selects `internal/panel/auth` and its importers because its
writer tests scan the repository. Unmatched non-Go files outside known
documentation paths select everything.

Inspect a plan without running tests:

```sh
go run ./tools/ci/testselect go -dry-run -base integration/m5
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

### Restic jobs

The three restic jobs run only the packages that have `halvo_restic` files:
`internal/shared/restic`, `internal/panel/backups` and
`internal/daemon/{archive,backup,transfer}`. The Go shards and `daemon-root` run
every other test of these trees. A new package with such a file must be added to
the job and to its `task test:restic:*`; `TestResticJobsCoverTaggedPackages`
fails until it is.

### Attack proof mapping

`attackcheck check` follows the selector invocations in `ci.yml`, including
commands reached through Taskfile targets. It maps the `go`, Restic, daemon-root
and database-host jobs to their package scopes and `-run` filters. E2E jobs map
through their Taskfile target to `testselect playwright`. Echoed commands,
dry runs and steps or jobs with `continue-on-error` cannot supply proof.
Conditions must match the reviewed fork guard, its planner-output guards,
the existing matrix guard or `!cancelled()`. Event/ref restrictions and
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
mapping checks eligibility in the full matrix; they do not claim that a draft's
affected selection executed a test.

`attackcheck -release -results DIR` still requires actual passing results for
the clean candidate commit, identified by `DIR/commit.txt`. Artifacts named
`ac-results-JOB` or `ac-results-JOB--LEG` count only for that mapped job and
package/test scope. Missing results fail even when the full matrix could run
the proof. A failed or skipped test, or a failed package in a mapped job,
overrides a pass. Local and manual evidence cannot replace these CI results.
Go proofs must still be executable in the checker's default build; this mapping
does not add support for proofs available only behind build tags.

## Playwright

Every E2E Taskfile target invokes `testselect playwright`. A draft that changes
individual specs runs those specs plus `m1-flow.spec.ts` as a smoke flow. Existing
Playwright project dependencies still run, so a selected flow receives its setup.
Shared harness, application, backend, fixture and configuration changes run all
specs in that target's suite. Documentation-only drafts select the smoke flow if
the matrix planner schedules an E2E job. Unknown application dependencies are
handled conservatively; the selector does not infer a feature from a filename.

```sh
go run ./tools/ci/testselect playwright -dry-run -base integration/m5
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

- Pull requests read the entries `main` wrote. One that changes `go.sum` or a
  key file misses, and saves entries only its own branch can read.
- The content ages as the code changes. To refill a cache from `main`, raise the
  number in its key file. A `go.sum` change refills every cache with a key file.
  The default key follows `go.mod` instead.
- Root test commands keep their own uncached directories below `/root`.
- `task lint` keeps golangci-lint's results in the same directory. The jobs that
  fuzz drop the generated corpus before the cache is saved.
- GitHub evicts the least recently used entries above 10 GB per repository. In
  December 2026 the entries of `main` took 0.8 GB, before the key files existed.
  With them about 5 GB are expected, estimated from the entries of the pull
  request that added them; a pull request that changes `go.sum` adds as much
  until it is merged. Check the total with
  `gh cache list` before you add a key.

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

Mark a draft PR ready for review, or use the manual workflow run. Locally, set
`HALVO_CI_FULL=1` on any Taskfile command to bypass selection:

```sh
HALVO_CI_FULL=1 task test
HALVO_CI_FULL=1 task e2e
```

Full selection still runs quarantined tests in their separate reporting step.
Use `task test:quarantine` as well when reproducing all CI test attempts locally.
