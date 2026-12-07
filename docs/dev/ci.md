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
