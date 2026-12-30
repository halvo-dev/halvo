# CI in two stages

A pull request runs the jobs its change can affect. The full run happens on
`main`, and a release needs a green one on exactly its commit (TASK-0627,
SPEC-0015 D47).

| Event | What runs in `ci` and `release gates` |
|---|---|
| Pull request, ready | the jobs and Go packages of the plan, full matrices |
| Pull request, draft | the same plan, one matrix leg per job, no AC coverage |
| Pull request that needs everything | every job; this counts as a full run |
| Push to `main` | every job |
| Release candidate tag, weekly schedule | every job of `ci` |
| `workflow_dispatch` | every job, for any branch |

The job `CI plan` maps the changed paths to jobs and prints the decision for
each path in its summary. [CI test selection](ci-selection.md) explains the
table behind it. These changes always run everything: the security-critical
paths of `AGENTS.md` §6, migrations, `deploy/install`, `packaging`, workflows
and CI tools, Taskfiles, lockfiles and version pins, and every path the table
does not know.

Start a full run of a branch by hand, for example before you merge a change the
plan may underestimate:

```sh
gh workflow run ci.yml --ref <branch>
gh workflow run release-gates.yml --ref <branch>
gh workflow run e2e-eggs.yml --ref <branch>
```

`e2e-eggs` has a path filter of its own: it starts only for files the suite
builds or runs. The `fresh-VM` job runs only by hand and for release candidate
tags, `rootless Docker install and update` in every run except pull requests.

## `main`

- A running full run always finishes. GitHub keeps one waiting run per
  concurrency group and replaces it with the newest, so every merge is covered
  by a full run of its commit or of a later one.
- A re-run has a concurrency group of its own. It runs beside the others, and
  the re-run of an old commit never replaces the waiting run of a newer one. A
  re-run on a pull request stays in the group of that pull request.
- **A red `main` comes first.** Fix it at once or revert the pull request. The
  reduced run did not see everything, so the next merges build on the error.
- A commit whose own run was replaced has no full run. To release it, start
  `ci`, `release gates` and `e2e-eggs` by hand for a branch that points to it.

## Drafts

| Job | Draft pull request | Ready pull request and full run |
|---|---|---|
| Install scripts | Ubuntu 24.04 | Ubuntu 24.04/26.04, Debian 12/13 |
| Rootless Docker | Ubuntu 24.04 | Ubuntu 24.04/26.04, Debian 12/13 |
| Daemon root | userns off, userland proxy on | also userns on, userland proxy off |
| Filesystem E2E | XFS with project quota, userns on | also ext4 without project quota, userns off |
| Online eggs | userns off | userns off and on |
| AC coverage | skipped | runs, checks full runs only |

The draft leg of the filesystem suite keeps quota and user namespace coverage;
the daemon root leg also runs the systemd update suites.
`tools/release/ci-plan.sh` prints the matrices for `ci` and `e2e-eggs`. Marking
a pull request ready, or converting it back, starts a new run. Until that run
ends, GitHub still shows the `lint and test` result of the draft run on the same
commit. Do not merge before the new one is there.

## What the required checks report

GitHub accepts success, skipped and neutral for a required check, never
cancelled. A skipped job must therefore not hide a missing test.

- `lint and test` (job `go`) covers every job of `ci.yml` that the plan can
  start, except the web tests: Go lint, the three shards, the release tool,
  attack, the Restic, database host and daemon root tests, all end-to-end
  jobs, [the browser suite of the web app](#the-browser-suite-of-the-web-app),
  the install scripts, the [rootless Docker](#rootless-docker) tests and
  `release evidence`.
- `web checks` (job `web-gate`) covers the web tests.
- Both always run, read the plan of their own run and compare their jobs with
  it. A job passes if it succeeded, or if it was skipped and the plan left it
  out. A matrix job succeeds only if all its legs did.
- `task scope` is the only job of `pull-request.yml`.
- `in-repo branch` fails for pull requests from forks.

No required check covers these jobs. Look at them before you merge:

| Job | Why it is outside |
|---|---|
| license checks and gate tests of `release gates`, online eggs | they belong to the workflows `release gates` and `e2e-eggs`; a required check sees only the jobs of its own workflow |
| `acceptance-criteria coverage` | waits for `lint and test` and every test job, has no entry in the plan, and drafts skip it |
| `bot license audit` | never runs on a pull request; `release gates` audits the same licenses there |
| `fresh-VM` | never runs on a pull request, and waits for `lint and test` |
| `rootless Docker install and update` | the same. `acceptance-criteria coverage` waits for it, and a full run on `main` in which it failed has no verdict |

In this table "a job" is one that the check covers:

| Case | `lint and test`, `web checks` | `task scope` |
|---|---|---|
| Every planned job succeeded | success | own result |
| A planned job, or one leg of its matrix, failed or hit its time limit | failure | own result |
| A job was skipped and the plan left it out | success | own result |
| A planned job was skipped or cancelled, or a job ran against the plan | failure | own result |
| A planned job is missing in the check's `needs` | failure | own result |
| The plan failed or is empty | failure; no planned job starts | own result |
| Run cancelled by a newer push | cancelled; the newer run reports on the new commit | the same, in its own workflow |
| Run cancelled by hand | cancelled, blocks the merge until a re-run | own result |
| Run re-run by hand | the result of the new attempt | own result |
| Title or description edited | keep their result, nothing runs again | runs again, about a minute |
| Base branch changed | keep the result for the old base | **failure** until `ci` ran for the new base |
| Pull request from a fork | skipped, but `in-repo branch` fails | skipped |
| Push to `main`, tag, schedule or manual run | as above, against a plan with every job | does not run |

`TestRequiredGatesFollowThePlan` runs the scripts of both gates with every
result of every job, and fails for a new job of `ci.yml` that neither gate
covers. For `integration/` branches `task scope` checks only the base branch.

GitHub keeps check results per commit, not per pull request: two pull requests
with the same head commit and different base branches would share them, so do
not open a second one for a commit. The plan runs with the code of the pull
request, which can therefore change its own plan; review changes to
`tools/ci/testselect` and `.github/workflows` with that in mind.

### The browser suite of the web app

The job `a11y` of `ci.yml` is shown as `accessibility (part 1/3)` to
`(part 3/3)`, but it runs **every** browser test of `web/app/e2e`, not only the
accessibility checks (`task a11y`, [its README](../../test/e2e/a11y/README.md)):

| Tests | Number (2026-12-26) | Browser |
|---|---|---|
| `*.mock.spec.ts`, against the app with mocked data | 1903 | Chromium |
| `*.prod.spec.ts`, against the production build | 17 | Chromium |
| `test/e2e/a11y/routes.spec.ts`, every release route | 21 | Chromium |
| `editor.mock.spec.ts` again | 7 + 7 | WebKit and Firefox |

- It runs for every change of the web app except its documents and unit tests,
  for changes of the end-to-end tests, and in every full run. It is behind
  `lint and test`, so a red test blocks the merge. There are no retries.
- Playwright splits one list of tests into the parts. `HALVO_A11Y_ENGINES=all`
  adds the WebKit and Firefox tests at its beginning, so part 1 runs them and
  installs these browsers. The variable must be the same in every part. A test
  without its browser fails.
- After a failure the artifact `browser-report-0` (part 1), `browser-report-1`
  (part 2) or `browser-report-2` (part 3) holds Playwright's report with the traces of the failed tests for
  seven days. Unpack it and run `pnpm exec playwright show-report <directory>`
  in `web/app`. It holds mock data and public data of the commit (author with
  e-mail address, message), the pull request and the run, which Playwright adds.
- The project `mock-en-XA` runs in no job yet.
- `lint and test` waits for this job. The speed of the hosted runners differs:
  the same tests of one part took 1.5 times as long in one run as in another.
  With two parts the slower one took 17 to 32 minutes. Three parts keep a slow
  runner below about 20 minutes, which the slowest end-to-end job takes too.

### Rootless Docker

A node can run a rootless Docker ([operator guide](../operator/rootless.md)).
Two jobs of `ci.yml` test that with `test/install/rootless.sh`
([its README](../../test/install/README.md#rootless-docker-task-0585)):

| Job | Runs | When |
|---|---|---|
| `rootless Docker (<system>)` (`rootless`) | `node.sh` sets up the rootless Docker, then every test with the build tag `halvo_rootless` runs against it | changes of `internal/daemon/platform`, `network`, `runtime`, `mounts` and `idmap` and of `test/install`, and every full run |
| `rootless Docker install and update` (`rootless-install`) | the install commands, Paper, updates with Paper running, and the rollback of a broken release, on Ubuntu 24.04 | every run except pull requests, after `lint and test` and `web checks` |

- Unit tests of these packages do not start `rootless`, except for those in
  `rootless_*_test.go`. Changes of other packages that the daemon imports do not
  start it either; the full run on `main` does.
- The systems do not share a build job. They share a Go cache
  (`tools/ci/go-cache/rootless`), which `main` fills.
- The system under test is a privileged container, so both jobs run on machines
  of GitHub only. It uses the kernel of the runner and loads its modules: a boot
  and the AppArmor profile that lets RootlessKit create user namespaces are the
  runner's and not tested.

### Edited pull requests

An edit starts only `pull-request.yml`. GitHub sends the same event for a new
base branch, and then the results on the commit belong to the old one. So
`task scope` looks for a `ci` run of this commit into the present base branch
(`tools/ci/peerrun -into`). After you change the base, push a commit, or close
and reopen the pull request. Both start `ci` and `task scope` again. The base
branch is part of the run's title, because GitHub's API shows only the
present one. A run without that title counts for no base branch.

### Cancelled runs

A newer push to a pull request cancels its older run. The cancelled run must end
at once, because its successor waits for the concurrency group. So no job in a
workflow with a concurrency group uses `always()`, which would keep the run
alive until that job got a runner. `!cancelled()` also runs after a failed or
skipped job, and only the cancellation of the whole run stops it.
`TestCancelledRunsLeaveTheirConcurrencyGroup` refuses `always()`.

A push to `main` cancels the `release-candidate` build of the commit it
replaces; that build proves nothing about the tests. Only the first attempt of a
push run can be superseded: dispatched runs and re-runs have a concurrency group
of their own. To release a commit whose build shows `cancelled`, run
`gh run rerun <run id>`.

## Time limits and retries

Every job has a `timeout-minutes`, and so has every step that downloads tools
or packages. `release.yml` and `release-candidate.yml` have limits per job only;
the release checks allow no other step fields in the candidate build.
`TestJobsAndNetworkStepsHaveTimeLimits` refuses a download without a limit or a
retry. Syft (`task release:sbom`) has no retry, and
`go run ./tools/binaries fetch` needs no step limit, because the program limits
each download itself.

Use these scripts for new steps. Each makes three attempts:

| Script | Downloads | Limits per attempt |
|---|---|---|
| `tools/ci/apt-install.sh` | Ubuntu packages | lists 90 s, packages 450 s |
| `tools/ci/install-chromium.sh` | Playwright's Chromium, and the browsers named as arguments (`webkit firefox`) | their packages through `apt-install.sh`, each browser 180 s |
| `tools/ci/prepare-host.sh` | Docker, if the image's is too old | lists 90 s, packages 240 s |

- The limits let a slow mirror finish. In 137 green runs of December 2026 the
  browser's 22.7 MB of packages took more than 150 s in 23 of 1506 steps, and
  19 minutes once. apt continues partial files, so the attempts add up.
- After a failed first attempt `apt-install.sh` leaves the first mirror of the
  hosted image's `/etc/apt/apt-mirrors.txt` out. With a first mirror that never
  answers, the installation took 102 s instead of failing.
- If no mirror answers, the script fails after about five minutes (3 x 90 s),
  and if they send lists but no packages, after 23 minutes at most.
- `sudo timeout ... apt-get`, never `timeout ... sudo apt-get`: a normal user's
  `timeout` cannot stop the root process, which then keeps apt's lock. For the
  same reason do not use `playwright install --with-deps` in CI.
- The scripts download first and install without the network, so no limit
  interrupts dpkg.

`prepare-host.sh` deletes the preinstalled SDKs of a hosted runner only when
less than `min_free_gib` (40 GiB) is free. It prints `df` before and after. In
December 2026 a runner had 85 GiB free or more and a suite kept at most 7 GiB.

## Checks that run once

| Check | Runs in | Not repeated in |
|---|---|---|
| `task vuln` | `go lint` (part of the required `lint and test`) | release gates |
| `testselect vet`, every [build tag](#build-tags) | `go lint` | `task lint`, which knows few of the tags |
| `task i18n:check` | `web checks` (required) and `task lint` | release gates |
| bot licenses | release gates (`task license:audit`) on pull requests | `bot license audit`, which covers `main`, tags and the weekly run |
| harness unit tests | the `e2e` job (`HALVO_CI_HARNESS_JOB`) | every other E2E job of the run |

The harness unit tests run whenever one of the E2E jobs runs: the plan then
always includes `e2e`.

### Build tags

Some tests and builds are behind a build tag, and the job that uses the tag may
not run for a change that breaks its code. So `go lint` compiles everything,
tests included, with every list of tags in use, and for macOS:

```sh
go run ./tools/ci/testselect vet
```

The lists are in `tools/ci/testselect/vet.go`. `TestEveryGoFileIsCompiled` fails
for a file that no list compiles, and `TestTagsInUseAreVetted` for a list of a
workflow, a task or a script that is missing there.

## Features that are not used

| Feature | Why not |
|---|---|
| `concurrency: queue: max` | keeps every waiting run of `main`; the newest is enough, because it contains the others |
| `ubuntu-slim` runners | no Docker and 15 minutes per job at most, and they count against the same limit of parallel jobs |
| `cache-mode`, `parallel`, `background` | the released actionlint refuses these keys, and the workflows are not checked without it |
| `vitest --changed` for web-only pull requests | measured with three real changes: two of them ran all 206 test files, so they would save nothing |
| a Go cache for release and signing jobs | a restored cache could carry content of another run into a release; `TestReleaseWorkflowsRestoreNoCache` refuses it |

## Release evidence

A reduced run is never release evidence.

- `acceptance-criteria coverage` checks full runs. On a reduced run it says
  "Reduced run" and passes; `release evidence` reports there and does not block.
- The last steps of `acceptance-criteria coverage` write `ci-verdict`: the tested
  commit, the event, the plan, the result of every job and the digest of every
  result file. They run after a full run only.
- `attackcheck -release` accepts CI results only with the verdict of a green full
  run of `halvo-dev/halvo` on exactly the candidate commit. It refuses pull
  request runs, because they test a merge commit, a ref the event cannot have,
  a planned job without a result, and result files the verdict does not name.
  The one exception are `ac-results-*--internal-notes` files: the maintainer adds
  them for tests that need the internal notes ([beta](../release/beta.md)), and
  no CI run vouches for them.
- `attackcheck -release` needs the internal notes. Without them it would check no
  CI result, so it fails with exit code 2. Only the check without `-release`
  skips the threat ownership then.

So a green reduced run on a commit that later gets a tag proves nothing; the
tag's own run or the one on `main` does. [Release evidence](release-evidence.md)
lists which gate blocks where.

The self-hosted fork guard applies to both modes. A fork pull request must be
taken over onto a reviewed branch of this repository before its checks can run.
