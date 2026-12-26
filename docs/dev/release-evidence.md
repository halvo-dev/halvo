# Release evidence and test tiers

Since 2026-12-03 (SPEC-0015 D35, TASK-0350) the checks that prove release
readiness run on every relevant change but block only where a release is
decided. Tests that only re-pinned hashes, byte copies or counts of documents
and earlier contract deltas were removed or replaced by structural checks.

## What blocks where

| Check | Where it runs | Pull request | Push to `main` | Release candidate tag `v*-rc.*` | `workflow_dispatch` with `evidence` | Non-draft PR to `main` with a full plan |
| --- | --- | --- | --- | --- | --- | --- |
| Unit, integration, E2E, attack corpus (`task test`, `task e2e*`, `task attack`) | the test jobs of `ci.yml` | blocking | blocking | blocking | blocking | blocking |
| Static AC references (`go run ./tools/accheck`) | `task lint` in the `go` job | blocking | blocking | blocking | blocking | blocking |
| AC coverage by passing tests (`accheck -results`) | `ac-coverage` job | reports (warning) | **blocking** | **blocking** | **blocking** | **blocking** |
| Threat model and walk-through completeness, threat ownership, S-rule coverage (`go run ./tools/attackcheck check`) | `release-evidence` job | reports, only when an input changed | **blocking** | **blocking** | **blocking** | **blocking** |
| Priority-h threats proven by passing CI tests (`attackcheck -release`), the remaining release criteria | `task release:check` (coordinator, D20) | – | – | before the candidate | – | – |

"Reports" means the step runs with `continue-on-error`, the job stays green
and a warning annotation plus the job summary list the findings. The switch
is the workflow variable `HALVO_EVIDENCE_BLOCKING` in `ci.yml`. A draft PR to
`main` reports; marking it ready for review re-runs the workflow
(`ready_for_review`), and from then on the gates of a full run block it. An
edited title or description starts no run and changes no result. After a new
base branch without a new commit, `task scope` stays red until `ci` ran for that
base ([CI in two stages](ci.md#edited-pull-requests)).

On a reduced pull request run (TASK-0627) the two evidence jobs never block:
`acceptance-criteria coverage` checks nothing and says "Reduced run", and
`release evidence` reports. The full run on `main` checks what these left open.

"Blocking" means that the job turns red. On a pull request the required check
`lint and test` covers the test jobs and `release evidence`, so they also stop
the merge. `acceptance-criteria coverage` is behind no required check, because it
waits for `lint and test` itself ([CI in two stages](ci.md#what-the-required-checks-report)).
Where the two evidence checks do not block they finish green with a warning; on
a draft PR `acceptance-criteria coverage` is skipped. It also runs when a test
job failed, so missing results fail it where it blocks.

On a pull request the `release-evidence` job runs when the
[CI plan](ci-selection.md#the-table) finds a changed input: `docs/architecture/`,
`docs/security/`, `test/ac-*.yaml`, `AGENTS.md`, a test file, or anything that
needs every job.

Passing results still count only from CI or from an evidence bundle for the
same commit (D24); D35 changes when the checks block, not what counts. The CI
results of a release candidate need the `ci-verdict` artifact of a green full run
on that commit ([CI in two stages](ci.md#release-evidence)).

## Where each AC class gets its results

`ac-coverage` reads the `ac-results-*` artifacts of its own run and the D24
evidence files of the tree under check (SPEC-0015 D22, D24; TASK-0431):

| Class | Source in a blocking run |
| --- | --- |
| U, C, F, I, I root, W, E | the test jobs of the same `ci` run |
| S | the `install-scripts` job of the same run (bats TAP, one artifact per distribution) |
| I, systemd container | the systemd step of `daemon-root` (artifact `ac-results-systemd--…`) |
| E, online | the newest trusted `e2e-eggs` run of the same head commit (this repository's `.github/workflows/e2e-eggs.yml`, a branch of this repository, the same pull request and branch or the same ref): `ac-coverage` waits up to 40 minutes for it and downloads its artifacts only when it succeeded; a newest run that failed is never replaced by an older one. Otherwise a D24 `e2e-eggs` evidence file |
| B | D24 `repro` or `release-build` evidence (`task release:repro`) |
| P | D24 `perf-smoke` evidence (`task perf:smoke`) |
| E of SPEC-0012 AC-09 | D24 `fresh-vm` evidence (the `fresh-vm` job of `ci` records no AC results) |
| E of SPEC-0015 AC-07 | D24 `upgrade` evidence (`task test:upgrade`) |

A `fresh-vm` or `upgrade` file counts only with exactly one exit code
field, `- Exit code: 0`, in its metadata before the first `##` heading;
exit codes in quoted text (code blocks, block quotes) are not fields. An
evidence file counts for a tree when the commit it names differs from the
head only in the evidence directory.

Coordinator decision of 2026-12-04 (Jonas): the B, P, `fresh-vm` and
`upgrade` evidence (SPEC-0012 AC-03, SPEC-0015 AC-05, SPEC-0012 AC-09,
SPEC-0015 AC-07) is produced for the first release candidate (rc.1), not for
the private pull request into `main`. On that pull request
`acceptance-criteria coverage` is expected to fail for exactly these four
ACs, as `release evidence` is for T-L03; any other missing AC is a finding.

## What the structural checks require

- Every threat-model row has its seven columns with a countermeasure, a
  residual and a priority `h`, `m` or `l`; no row appears twice.
- Every threat has exactly one walk-through row, in the file its D25 owner
  names, with the status `mitigated`, `accepted residual` or `gap`; a release
  run (`-release`) refuses every `gap` row (D12).
- A row a spec's threat-model delta introduced exists once with the delta's
  STRIDE class (`tools/gen` `Test*ThreatModelDelta`).
- Every panel operation declares a known permission or an explicit `none`, a
  route class and its error codes (`TestEveryOperationHasPermissionAndClass`).
  Each spec's contract test checks its own operations, events and settings by
  name and the frozen ones unchanged; none lists the later deltas.

A wording change of a threat row or a walk-through note therefore fails no
check. A row without a status or a countermeasure fails the
`release-evidence` job.

## Local duties

`AGENTS.md` §3: run the checks your change can affect before you report done;
CI runs the full suites; the full `task test`, `task e2e` and `task attack`
runs are required before a release candidate.
