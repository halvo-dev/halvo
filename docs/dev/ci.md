# CI on draft and ready pull requests

Draft pull requests use fewer matrix legs to fit the two self-hosted runners.
The selection depends on the event payload's `pull_request.draft` flag.

| Job | Draft pull request | Full run |
|---|---|---|
| Install scripts | Ubuntu 24.04 | Ubuntu 24.04/26.04, Debian 12/13 |
| Daemon root | userns off, userland proxy on | also userns on, userland proxy off |
| Filesystem E2E | XFS with project quota, userns on | also ext4 without project quota, userns off |
| Online eggs | userns off | userns off and on |
| AC aggregation | skipped | strict results-based check |

Test steps, job names and artifact names stay the same. The short attack corpus
and the release gates keep their existing conditions.
The filesystem draft leg keeps quota and user namespace coverage; the daemon
root draft leg also runs the systemd update suites.

Mark a pull request **Ready for review** to start the full matrices. The workflows
listen for `ready_for_review` as well as `opened`, `synchronize` and `reopened`.
Converting back to a draft starts a reduced run and cancels an older run of the
same workflow/ref. Online eggs retain their path filter on pull requests.

The `changes` job runs `tools/release/ci-plan.sh`, the shared source of matrix
values and path decisions for `ci` and `e2e-eggs`. It diffs the PR base against
the checked-out commit with Git, without a third-party changes action. Draft
filters include each leg's source files and execution inputs:

- Installer legs cover install/packaging/tests, Compose and workflow shell
  scripts, task definitions and the planner itself.
- Daemon-root covers internal sources, commands, generated bindings, contracts,
  deployment files, Go dependencies, task definitions and CI/test helpers. The
  systemd suites build both panel and daemon binaries, so panel changes count.
- E2E covers internal/web sources, commands, bindings, contracts, E2E tests,
  image/egg fixtures, Go/npm dependencies, workspace/toolchain configuration,
  task definitions and CI/test helpers. Every online-egg workflow trigger path
  must also enable E2E; a regression test checks this against the workflow YAML.

The exact patterns live in `tools/release/ci-plan.sh`. Workflow changes enable
daemon-root and E2E; workflow shell scripts also enable installer checks.
Unrelated jobs skip with GitHub's success-compatible skipped state. Full runs
ignore these filters. A failed diff fails the plan rather than skipping work.

Pushes to `main`, release-candidate tags and manual `ci` runs keep the full
matrices. Online eggs run both legs nightly and support `workflow_dispatch`
for the selected evidence commit. Existing trigger scopes otherwise stay the
same; the fresh-VM job still runs only on release-candidate tags or manual CI runs.

For a full run of the integration branch, mark its PR ready for review or run:

```sh
gh workflow run ci.yml --ref integration/m5
gh workflow run e2e-eggs.yml --ref integration/m5
```

GitHub schedules run on the default branch. There is no nightly dispatcher for
`integration/m5`; the explicit trigger avoids another workflow and write
permissions. The existing online-egg schedule still runs on the default branch.

## What the required checks report

A newer push to a branch cancels its older run. The cancelled run must end at
once, because its successor waits for the concurrency group. So no job in a
workflow with a concurrency group uses `always()`, which would keep the run
alive until that job got a runner. `!cancelled()` also runs after a failed or
skipped job, and only the cancellation of the whole run stops it.

`lint and test` is the job `go`, a gate over `go-lint`, `go-tests-1` to
`go-tests-3` and `go-attack`:

| Case | `lint and test` | `web checks`, `task scope`, `in-repo branch` |
|---|---|---|
| Every needed job succeeded | runs, success | own result |
| A needed job failed or hit its time limit | runs, failure | own result |
| A needed job was skipped | runs, failure | own result |
| Run cancelled by a newer push | cancelled; the newer run reports on the new commit | cancelled, or the result they already had |
| Run cancelled by hand | cancelled, blocks the merge until a re-run | cancelled, or the result they already had |
| Pull request from a fork | skipped | skipped, but `in-repo branch` fails |
| Push to `main`, tag, schedule or manual run | as above | as above; `task scope` runs on pull requests only |

GitHub accepts success, skipped and neutral for a required check, never
cancelled. `task scope` is also skipped for `integration/` branches.
`TestRequiredGoGate` runs the gate's script with every result of every needed
job; `TestCancelledRunsLeaveTheirConcurrencyGroup` refuses `always()`.

A push to `main` also cancels the `release-candidate` build of the commit it
replaces. Only the first attempt of a push run can be superseded: dispatched
runs and re-runs have a concurrency group of their own. To release a commit
whose build shows `cancelled`, run `gh run rerun <run id>`.

## Time limits and retries

Every job has a `timeout-minutes`, and so has every step that downloads tools
or packages, with two exceptions: `release.yml` has no limits, and
`release-candidate.yml` has them per job only, because the release checks allow
no other step fields. `TestJobsAndNetworkStepsHaveTimeLimits` refuses a download
without a limit or a retry. Syft (`task release:sbom`) has no retry, and
`go run ./tools/binaries fetch` needs no step limit, because the program limits
each download itself.

Use these scripts for new steps. Each makes three attempts:

| Script | Downloads | Limits per attempt |
|---|---|---|
| `tools/ci/apt-install.sh` | Ubuntu packages | lists 90 s, packages 450 s |
| `tools/ci/install-chromium.sh` | Playwright's Chromium | its packages through `apt-install.sh`, browser 180 s |
| `tools/ci/prepare-host.sh` | Docker, if the image's is too old | lists 90 s, packages 240 s |

- The limits let a slow mirror finish. In 137 green runs of December 2026 the
  browser's 22.7 MB of packages took more than 150 s in 23 of 1506 steps, and
  19 minutes once. apt continues partial files, so the attempts add up.
- A mirror that never answers fails after about five minutes (3 x 90 s). One
  that sends lists but no packages fails after 23 minutes at most.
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
| `task i18n:check` | `web checks` (required) and `task lint` | release gates |
| bot licenses | release gates (`task license:audit`) on pull requests | `bot license audit`, which covers `main`, tags and the weekly run |
| harness unit tests | the `e2e` job (`HALVO_CI_HARNESS_JOB`) | every other E2E job of the run |

Online eggs start only for files the suite builds or runs. Go tests, harness
unit tests, documents and the specs of other suites do not start it.

## Merge and release evidence

A draft run is development feedback and cannot satisfy the full-run requirement
before merging to `main`. Follow the [branch protection policy](../release/branch-protection.md).
After marking the pull request ready, wait for every full matrix leg to pass
on the commit being reviewed.

SPEC-0015 D24/D28 evidence requires a full run for the evidence commit. Mark the
pull request ready or dispatch `ci` (and `e2e-eggs` when online evidence is needed)
at that commit. The release check's `RESULTS` bundle must come from a non-draft,
full CI run at that commit; a reduced draft bundle is not release evidence.
AC aggregation remains strict on full runs; draft artifacts do
not replace missing legs. D28 still requires passing CI tests for high-priority
threats, and D24 evidence for suites outside CI keeps its existing requirements.

The self-hosted fork guard applies to both modes. A fork pull request must be
taken over onto a reviewed branch of this repository before its checks can run.
