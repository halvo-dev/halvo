# S-16 helper exemption

Every production package under the S-16 roots requires an executable fuzz
target in the shared `task attack` manifest. Generated SQL wrappers and job
adapters are production packages and are not exempt.

Only these existing test fixtures are exemption candidates:

- `internal/panel/auth/authfake`: in-memory authentication fake.
- `internal/panel/auth/idptest`: local identity-provider test server.
- `internal/panel/auth/webauthntest`: virtual WebAuthn authenticator.
- `internal/shared/release/releasetest`: signed release test fixtures.
- `internal/shared/safehttp/safehttptest`: fake public HTTPS hosts for the
  safehttp public and release clients (TASK-0326).

Two existing fixture consumers outside S-16 participate in the same closed
set: `internal/panel/paneltest` (the integration-test panel harness, also used
by `authfake`) and `test/install/freshvm` (the disposable-VM fixture generator,
including throwaway release signing). Their imports of `releasetest` are
test infrastructure. A production import of either consumer revokes the
exemptions of all reachable S-16 helpers; these are not unchecked exceptions.

`testOnlyHelpers` parses non-test Go imports across the repository, including
platform-specific source files, without relying on package naming conventions.
A candidate loses its exemption if any non-exempt package imports it. This
propagates through helper imports until a fixed point is reached. Thus adding
a production caller requires a fuzz target, even through another helper.
Imports from `_test.go` files do not revoke the exemption. Hidden directories,
`node_modules`, `vendor`, and Go `testdata` fixture directories are not source
packages. Parse failures fail the check rather than granting an exemption.

## Internal notes

SPEC-0015's D25 ownership table and the release evidence are maintainer notes
(TASK-0324). They are read at the repository root, else under
`$HALVO_INTERNAL_DIR` (default `internal-notes`). Without the spec the static
check still runs every public check (S-rules, S-16, fuzz manifest) and prints
`internal notes not present: attackcheck threat ownership (SPEC-0015 D25, D28)
skipped` for the threat ownership. `attack:long` writes its evidence into
`attack-long/` of the release evidence; without internal notes it still runs
the fuzz targets and skips the record.

## Proving tests outside the host build

A priority-h proof cell names Go tests with their package path. attackcheck
first lists the package on the host (`go test -list`). A test that builds only
on the Linux CI runners or only with a job's build tags, such as T-C11's root
suites (`linux && halvo_root && halvo_restic`), counts through each blocking CI
run that executes it, when every build that run may use registers it:

- Runner: `runs-on` must be a known Linux runner, matched exactly. The
  `HALVO_LINUX_RUNNER` and `HALVO_ROOT_RUNNER` fallbacks may be amd64 or
  arm64, so both are checked.
- Environment: workflow, job, step and Taskfile `env`, reduced to the
  preserved variables for a `sudo` run. `CGO_ENABLED` as set, otherwise both
  settings. `-race` (which requires cgo) when the selector runs without tags,
  as `tools/ci/testselect` does. Any other build variable, a `GOFLAGS` beyond
  `-p=N` or an expression leaves the run without a build (fail closed). So
  does any earlier step of the job, blocking or not, that can write
  `GITHUB_ENV` or `GITHUB_PATH`: its `run` text mentions one, or a task it
  runs does. A task is read in every form it runs commands (plain and
  `cmd:` commands, `defer:`, `for:`, `sh:` variables, `task:` calls, `deps`,
  `task` calls in a command), including the Taskfiles `Taskfile.yml`
  includes, and the top-level `env` and `vars` of each. A task that is not
  defined there, or a `task` call with arguments other than task names,
  variables and `--silent`, counts as a write. Writes inside scripts a step
  calls and inside `uses:` actions are not inspected.
- Listing: `go list -test -json` with that build selects the test files and
  reports the registration errors `go test` reports (a wrong Test, Fuzz or
  Benchmark signature, a generic or duplicate `TestMain`); a failed listing
  gives no proof. go test's registration rules then pick the tests from the
  declarations. Nothing is built or run, so the static check does not show
  that the test compiles in that build. A compile in another build (cgo off, no `-race`) would check
  other files, and a cgo cross-build is not available on every host.
  Executability is proven only by the release-mode pass of the crediting job.

In release mode such a proof needs a passing result from one of those jobs;
another job's result for the same name does not count (D28). A CI result
names only the package and test, so a package/name pair declared in more
than one test file (under any build constraints) is ambiguous and never
credited in release mode. A failed listing is reported with the row instead
of aborting the check.

A priority-h row marked `accepted residual` needs a signed D28 waiver in
the release checklist's D13 residual acceptance table. Use the existing
six columns with an ID of `D28-<threat ID>`, an explicit decision,
evidence, `yes`, `Jonas` and a valid `YYYY-MM-DD` date. The record applies
to that threat's accepted residual. Rows marked `mitigated` still need CI
proof, and gap rows remain findings.
