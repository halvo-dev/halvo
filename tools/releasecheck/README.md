# releasecheck

The local, unsigned SPEC-0015 D20 aggregator. Run with Task:

```sh
task release:check RELEASE_VERSION=1.0.0-rc.1 RESULTS=/path/to/ci FRESH_VM=/path/to/report.md
```

Or use `go run ./tools/releasecheck -help`. The plan is fixed in
`evaluate`; input reports never supply executable commands. Every gate
is attempted after a failed criterion. The process prints exactly one final
verdict and exits 1 for any failing criterion, 2 for invalid CLI usage.
There is no approval/publish mode. Only Jonas can supply approvals.

Criterion 9 also requires `docs/release/notes/<version>.md`, written from
`docs/release/notes/TEMPLATE.md`. No template comment or `<…>` placeholder
of the template may be left, the file must not equal the template, and it
may be at most 100 KiB (GitHub's release body limit). `tools/release notes`
applies the same validator and limit in `release.yml`, and
`publish-channel -notes` publishes the file as the release body. It also reads the published
channel indexes `https://get.halvo.dev/channels/{stable,beta}.json` with
their `.sigs` (TASK-0516). This is the checker's only network access. The
fetch goes through `internal/shared/safehttp`, and the signature is checked
with the built-in release keys; freshness is not, because an expired index
must be reported, not refused. An expired index fails the criterion
(`install.sh` refuses it, so new installs fail). One that expires within
10 days prints a `warning:` line, and nothing published yet prints a
`note:` line. Neither of those two fails the criterion. A network or
signature error fails it. Tests inject the fetcher and a fixed clock.

See [the criteria](../../docs/release/v1-criteria.md) for evidence formats,
candidate binding, prerequisites and all seventeen pass conditions. The
checker reads the current tools' output; static accheck success with allowed
gaps or `awaiting Jonas` is never sufficient for release. Manual ACs retain
accheck's generated Name/Date table and have companion yes/no decisions in
the same checklist. Conditional residuals require an explicit disposition.

Jonas sign-off rows are derived from the checklist itself: every data row
of a sign-off section (residuals, S-16 decisions, performance, external
review, vulnerability exceptions, prerequisites, and for a stable release
the RC plan) gates its criterion, and a row in an unknown section gates
criterion 9, so a new row cannot be forgotten. A fixed minimum list in
`signoff.go` additionally fails the gate when a known row is deleted.
The manual-AC tables are checked separately; FINAL-GO is never required.

All child commands are sequential. Each has a 30-minute default timeout;
`CHECK_TIMEOUT=2m` is useful for a bounded diagnostic run and turns any
over-budget gate into a reported failure, never a waiver. On Unix each
command has its own process group, terminated as a group on timeout so Task
or `go run` does not orphan its child processes beyond the heavy lock.
`release:repro` writes D24 evidence; the CI priority-h check runs before
that write because attackcheck requires a clean checkout. Generated drift
is a failure, not an automatically committed change.

Tests inject command results and create temporary candidate repository layouts:
one failing fixture for each criterion, ready/awaiting-Jonas verdicts,
candidate mismatch/dirty/missing evidence, D26 status enforcement, VM
budgets, duplicate/invalid approvals, stable RC completion, proof identity
and failure precedence, evidence-only ancestry, and the no-publish plan.
The Unix process test uses a synchronized helper process, without sleeps.

```sh
go test -race -p 4 ./tools/releasecheck/...
```

Use the required heavy-test wrapper for this command on the shared Mac.

## Internal notes

The release checklist, the parity coverage table, the task files and the
release evidence are maintainer notes (TASK-0324). `releasecheck` reads each
at the repository root, else under `$HALVO_INTERNAL_DIR` (default
`internal-notes`, the cloned halvo-internal repository). Without the release
checklist it fails (exit 1) before running any command, so a scratch tree
never passes. Only the public export, which carries the marker
`.halvo-public` at its root (created by `scripts/split/export.sh`, never
committed to the private repository), prints `internal notes not present:
releasecheck skipped` and exits 0 (TASK-0335).
