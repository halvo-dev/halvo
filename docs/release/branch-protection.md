# Required protection of `main`

`.github/CODEOWNERS` and the CI gates only stop a merge when `main` is
protected. Integration branches are merged locally by the coordinator
without CI or code-owner review, so the pull request into `main` is the only
gate (threat model T-L03; G6 walk-through gap G6-2;
`docs/architecture/06-cross-cutting.md` § 8: "Branch protection, signed
commits, mandatory CI").

This page records the required settings. Only Jonas changes repository
settings; no agent, task or workflow does.

## Settings

Set as classic branch protection or as an active repository ruleset
targeting `main` (either works, also split between both).

Halvo has one maintainer, and GitHub does not let an author approve their
own pull request. On 2026-12-07 Jonas therefore chose a solo mode: a pull
request is required, but no approval, and the two release-evidence checks
are left out until rc.1. `scripts/split/branch-protection.sh` applies these
settings, and `mainProtection` in `tools/release/protection.go` checks them.

| Setting | Required value | Why |
|---|---|---|
| Pull request before merging | required, no approving review (solo mode) | no direct push to `main`; every change runs the required checks first |
| Review from code owners | not required (solo mode) | Jonas is the only code owner and cannot approve his own pull requests; see [Stricter mode](#stricter-mode) |
| Dismiss stale pull request approvals when new commits are pushed | on | an approval does not cover commits pushed after it |
| Required status checks | `lint and test`, `web checks`, `task scope`, `in-repo branch` | the `go`, `web-gate` and `in-repo` jobs of `.github/workflows/ci.yml` and the `scope` job of `pull-request.yml`; see [Pull requests from forks](#pull-requests-from-forks) |
| Force pushes blocked | on (classic: "Allow force pushes" off; ruleset: "Block force pushes") | reviewed history cannot be rewritten |
| Deletion blocked | on | `main` and its history cannot be removed |
| Require signed commits | on | 06 § 8; merge with **squash and merge** unless every commit in the pull request is signed (GitHub signs the squash commit) |
| No bypass | classic: "Do not allow bypassing the above settings" (`enforce_admins`) on and no bypass list for pull requests; ruleset: empty bypass list | the rules also bind administrators |

### Stricter mode

Switch to it when a second maintainer can review, and for the
`acceptance-criteria coverage` and `release evidence` checks at the latest
with rc.1:

- at least 1 approving review and review from code owners
  (`.github/CODEOWNERS`);
- the required checks above plus `acceptance-criteria coverage` and
  `release evidence` (SPEC-0015 D35, TASK-0350). They fail on a release
  candidate tag, a manual run with the `evidence` input and every non-draft
  pull request to `main` until the D24 bundles exist; elsewhere they pass
  with a warning.

Change `scripts/split/branch-protection.sh`, `mainProtection` and this page
together; `TestProtectionCompareStrict` already checks the stricter values.

### What `task scope` proves, before and after the split

`task scope` (`repocheck scope`) checks that a pull request touches only
its task's `allowed_paths`, adds only the dependencies the task lists, and
that a task touching an S-16 path is `security_critical: true`. The task
files are internal notes. Without them `repocheck tasks`, `repocheck
scope` and `releasecheck` fail; they skip with "internal notes not present"
only in the public export, which carries the marker file `.halvo-public`
(written by the export script, refused by `repocheck tasks` in the private
repository). `repocheck scope` refuses every pull request that adds, changes
or deletes the marker, in both repositories. A pull request that deletes the
task directory therefore turns the check red, not green (TASK-0335).

| Repository | Where scope and `security_critical` are enforced |
|---|---|
| Private repository (today) | the required `task scope` job, from the task files in the tree |
| Public `halvo-dev/halvo` after the split | **not by its CI**: the `task scope` job there prints the skip line and passes, so as a required check it proves only that the job ran. Enforcement moves to the maintainers' side: the coordinator runs `task scope` in a working copy with the internal notes cloned (where it fails closed) before a task branch is pushed, and records the result in the task file. A contributor's pull request has no task file; the maintainer who takes it over (fork flow below) assigns one. In solo mode GitHub enforces no review on the public repository: agents review and merge pull requests through Jonas's account on his delegation, and he decides who reviews a change to an S-16 path. The [stricter mode](#stricter-mode) makes CODEOWNERS review of the S-16 paths, `.github/` and the repository tools a GitHub rule again. |

The status check names are the CI job names. When a job is renamed,
change this table, `mainProtection` in `tools/release/protection.go` and the
branch protection together (`TestProtectionPolicyDocumented` fails
otherwise).

The required `lint and test` check waits for every job of `ci.yml` that the CI
plan can start, except the web tests; `web checks` waits for those. Both compare
their jobs with the plan of their run: a job must have succeeded, or the plan
must have left it out. Any other skipped, failed or cancelled job fails the
check. The browser suite of the web app with its accessibility checks (job
`a11y`) is one of these jobs. The license checks of `release gates` and the AC
coverage are not behind a required check ([what the required checks report](../dev/ci.md#what-the-required-checks-report)).

AC coverage (`tools/accheck`) and threat ownership, structural threat rows and
D28 proof checks (`tools/attackcheck check`) also need the internal notes.
Missing notes fail these checks in a private working copy. Only a public export
with `.halvo-public` may skip them; its green CI check does not prove AC coverage
or D28. For each release candidate, maintainers run these checks with the notes
and the full CI results for that candidate commit (`accheck -results DIR` and
`attackcheck check -release -results DIR`), and record the results as rc evidence
before Jonas's release decision.

## Reduced and full runs

A pull request runs the jobs its change can affect (TASK-0627). Security-critical
paths, migrations, the installer, CI files, lockfiles and unknown paths run
everything. The full run happens on `main`: a running one always finishes, and a
red `main` is fixed at once or the pull request is reverted. The
[CI plan](../dev/ci-selection.md) decides per path.

Draft pull requests run one installer distribution (Ubuntu 24.04), one daemon
root leg (userns off, userland proxy on), one filesystem E2E leg (XFS project
quota, userns on) and one online-egg leg (userns off). Test steps and check names
stay the same. The AC aggregation job skips drafts because the
reduced artifacts cannot prove complete acceptance-criteria coverage.

Before merging to `main`, mark the pull request **Ready for review** and wait
for its checks at the reviewed commit. GitHub prevents merging a draft pull
request; the ready-for-review run supplies the missing matrix legs.

SPEC-0015 D24/D28 evidence needs a full run on exactly the evidence commit; a
reduced run and a pull request run never count. A manual
`ci` run at the evidence commit uses full matrices; dispatch `e2e-eggs` too when
online-egg evidence is needed. In a blocking run `acceptance-criteria coverage`
waits for the `e2e-eggs` run of the same head commit and reads its results
(TASK-0431); the B, P, `fresh-vm` and `upgrade` evidence comes only from D24
bundles, produced for rc.1 (decision of 2026-12-04), so on the private pull
request into `main` that check is expected red for exactly those four ACs
([where each AC class gets its results](../dev/release-evidence.md#where-each-ac-class-gets-its-results)). Pushes to `main`, release-candidate tags and the
online-egg schedule retain their full matrices. Full-run AC aggregation stays
strict. See [CI in two stages](../dev/ci.md) for the matrix and trigger details.
For `integration/m5`, use `gh workflow run ci.yml --ref integration/m5` or mark
the PR ready. A GitHub schedule runs on the default branch, so it cannot directly
schedule that integration ref; no scheduled dispatcher or extra write permission
is introduced.

## Pull requests from forks

Decision of 2026-12-02 (TASK-0325): once `halvo-dev/halvo` is public, code
from a fork never runs on the self-hosted runners on Jonas's Mac
(`HALVO_LINUX_RUNNER` → `halvo-ci`, `HALVO_ROOT_RUNNER` → `halvo-root`).
A `pull_request` from a fork runs in this repository's context, with its
runner variables, and with the workflow files of the pull request itself.
A fork can therefore change `.github/workflows` freely: drop any `if:`,
write `runs-on: [self-hosted]` or edit what a job runs. Nothing in the
workflow files can stop fork code; only something outside the pull request
can.

- **Hard barrier: the runner's start hook.** `job-hook.sh` on `halvo-ci` and
  `halvo-root` (`ACTIONS_RUNNER_HOOK_JOB_STARTED`, maintained in the internal
  notes, runner runbook § "Fork guard in the start hook") reads the
  event file the runner writes and terminates the job's `Runner.Worker`
  with SIGKILL before its first step
  unless it is a `push`, `schedule` or `workflow_dispatch` of this
  repository, or a `pull_request` whose head and base repository are this
  repository (TASK-0335 dropped `merge_group` and `pull_request_review`: no
  workflow uses them). A failed hook exit alone would still allow
  `always()`/`failure()` steps (TASK-0339). The hook kills only its verified
  worker ancestor; it leaves a shared listener process group alone. If
  identity is ambiguous, a root helper stops the runner unit and kills its
  remaining cgroup, leaving it offline for operator intervention. A pull
  request cannot change the hook file in its
  diff. A job of this repository runs as a user with password-less sudo,
  though, and could change the installed hook until the next re-install:
  the weekly runner update re-installs the hooks from the reviewed copy on
  the Mac before every machine check, compares their hashes and keeps a
  runner stopped whose hooks changed on the host (TASK-0335). Ephemeral
  runners, a fresh VM per job, are the full fix and come after v1. After a
  change to the hook, both runner hosts get it with `reinstall-hook.sh`
  (runner runbook, internal notes) before the repository may be public.
- **Convenience: the workflow guard.** Every job whose `runs-on` can select a
  self-hosted runner starts with the condition
  `(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)`
  (a further condition follows as `&& (…)`). For an unmodified fork pull
  request the job is skipped instead of being queued and refused by the
  hook. It protects against our own mistakes, not against a fork that edits
  the file.
- **Triggers.** No workflow uses `pull_request_target`, `workflow_run`,
  `issue_comment` or the pull request review events, and a workflow with a
  self-hosted job starts only on `push`, `pull_request`, `schedule` or
  `workflow_dispatch`. Every `actions/checkout` sets
  `persist-credentials: false`.
- **Enforcement of our own workflows.** `task lint` runs `tools/release
  check`, which parses every workflow and refuses a self-hosted job without
  the guard, a forbidden trigger or a checkout that keeps credentials
  (`tools/release/forkguard.go`, tests in `forkguard_test.go`).

### Required checks for fork pull requests and maintainer branches

GitHub counts a skipped required check as passed. A fork pull request would
therefore show `lint and test`, `web checks` and `task scope` as passed
without running them. The GitHub-hosted `in-repo branch` job turns that into
a failure for an unmodified fork pull request: it fails when the head
repository is not this one, and passes for every other run. It checks out
nothing and has no token permission.

| | Fork pull request | Branch of this repository |
|---|---|---|
| `lint and test`, `web checks`, `task scope` and the other self-hosted jobs | skipped (counted as passed); refused by the runner hook if a fork removes the guard | run on the self-hosted runners |
| `in-repo branch` (GitHub-hosted, required) | fails, so it cannot be merged | passes |
| Merge possible | never directly (taken over below) | when every required check is green and the review rules hold |

Required checks are no proof for a fork pull request. A fork that edits
`ci.yml` can give any job a required check's name and replace its steps
with `true`, the `in-repo branch` job included; GitHub matches required
checks only by name. In solo mode no review rule stops such a pull request:
only maintainers can merge, and a maintainer never merges a fork pull request
directly. It is taken over as below, so its commits reach `main` only through
a branch of this repository that the maintainer reviewed. The stricter mode
adds the code-owner review for `/.github/` back as a GitHub-enforced rule.

The fork flow:

1. A contributor opens a pull request from a fork. Nothing runs until a
   maintainer approves the run (setting below). Then only GitHub-hosted
   jobs run; `in-repo branch` fails with a note that a maintainer has to
   take the branch over.
2. A maintainer reviews the diff before approving any run. Never approve a
   run of a fork pull request that touches `.github/`; ask for that change
   in a separate issue instead. Read `Taskfile.yml`, `tools/`, `scripts/`
   and test harness changes with the same care, because they run on the
   self-hosted runners once the branch is pushed here.
3. The maintainer pushes the reviewed commits to a branch of this repository
   (for example `gh pr checkout <number>` and
   `git push origin HEAD:contrib/<number>-<topic>`) and opens a pull request
   from it, linking the original one. The full suite runs there.
4. `main` requires signed commits, and a contributor's commits are usually
   unsigned. The maintainer merges with **squash and merge** (GitHub signs
   the squash commit; add `Co-authored-by:` for the contributor) or re-signs
   the commits before pushing them, then closes the fork's pull request.

### Before making the repository public (mandatory)

1. Both runner hosts run the start hook with the fork guard of the reviewed
   state: run `reinstall-hook.sh` from a clean checkout of the runner
   tooling (runner runbook in the internal notes). It installs the reviewed
   copy, compares the hashes of the installed hooks with it, runs the
   machine check and restarts the runners; a hash difference is logged
   loudly.
2. The public tree carries the marker `.halvo-public` (the export script's
   verification checks it), and `go run ./tools/repocheck tasks` there
   prints `internal notes not present: repocheck tasks skipped`.
3. Settings → Actions → General → "Approval for running fork pull request
   workflows from contributors": **Require approval for all external
   contributors**. Check it read-only:

   ```sh
   gh api repos/halvo-dev/halvo/actions/permissions/fork-pr-contributor-approval
   # expected: {"approval_policy":"all_external_contributors"}
   ```

4. `in-repo branch` is a required check of `main`, and `cd tools/release &&
   go run . protection` reports no problem.

With approval required, no workflow of a fork pull request starts until a
maintainer approves the run, including the GitHub-hosted jobs. Approval is
not a safety check on its own: an approved run uses the fork's workflow
files, and only the runner hook keeps it off the self-hosted machines.

The other GitHub settings a release depends on (the `v*` tag ruleset, the
`release` environment, GHCR access) are listed in
[docs/release.md § Repository prerequisites](../release.md#repository-prerequisites-check-before-the-first-release).

## Decided by Jonas (2026-12-07)

- **Who opens the pull requests.** Agents open pull requests from Jonas's
  account. GitHub does not count the author's own approval, so solo mode
  requires no approval instead of a bypass or a second account.
- **Signed commits.** Agents commit locally without a signature, so pull
  requests are merged with **squash and merge**; GitHub signs the squash
  commit.

## Decided by Jonas (2026-12-10)

- **No second account, no label gate.** The S-16 label gate of TASK-0475
  was removed again (TASK-0477): with agents on Jonas's account it could
  not tell his review from an agent's. Solo mode stays. T-L03 is an
  accepted residual with an explicit D28 waiver that Jonas signs in his
  release checklist ([ADR-0045 §6](../decisions/0045-residual-risks-and-threat-narrowing-v1.md)).
  After the merge, delete the repository Actions policy that allowed
  `pull_request_target` for the removed workflow.

## Checking the settings

```sh
cd tools/release && go run . protection            # repository of the current checkout
cd tools/release && go run . protection -repo OWNER/NAME -branch main
```

The command reads the classic branch protection and the active rulesets
for the branch with `gh api` (GET only) and prints every requirement above
that no source enforces without a bypass; it exits non-zero if there is
one. A required check counts only when it is bound to GitHub Actions
(`app_id` 15368); a check required by name only is reported, because any
commit status could satisfy it. The rules listing is read page by page. It needs a `gh` login that may read the branch protection (repository
administrator). It never changes a setting and runs in no CI job.
