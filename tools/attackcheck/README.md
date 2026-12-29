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
- `internal/daemon/archive/archivetest`: writer of 7z and rar test archives.
- `internal/daemon/archive/decoder/decodertest`: the decoder in a test process.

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

## D28 proving tests

A priority-h proof cell names Go tests with their package path. A test
qualifies in a blocking CI run when all builds that run may use register
it. This applies to untagged tests and tagged suites such as T-C11's
`linux && halvo_root && halvo_restic` tests.

- Runner labels must identify a known Linux runner. The
  `HALVO_LINUX_RUNNER` and `HALVO_ROOT_RUNNER` expressions can resolve to
  amd64 or arm64, so attackcheck checks both. A step guarded by
  `matrix.userns == 'off'` requires an off leg in a literal matrix. Dynamic
  matrices and nonempty exclusions leave that guard unresolved.
- Attackcheck reads workflow, job, step and Taskfile `env`, applying the
  preserved variables and assignments of a modeled `sudo` invocation.
  It uses the configured `CGO_ENABLED` or checks both settings. The
  selector uses `-race` for untagged runs, which requires cgo. An
  unmodeled build variable, an expression in a build setting or
  `GOFLAGS` beyond `-p=N` disqualifies the run.
- An earlier step that can write `GITHUB_ENV` or `GITHUB_PATH` disqualifies
  later proof steps. Attackcheck checks inline commands and follows task
  calls, dependencies, included Taskfiles and shell variables. Script
  calls are opaque except for the exact runner setup invocations and
  script digests listed in `proof.go`. The AC-results helper sets only
  results-directory variables. For `uses:` steps, the reviewed actions
  are pinned by commit. Review changes to these scripts or pins before
  updating their entries.
  Accepted limit (TASK-0478 review): the script-call check looks at the
  first command word of a line only. A script reached through a wrapper
  (`timeout`, `nice`, `xargs`, `sudo -u`, an interpreter such as
  `python3`), a custom step `shell:`, `BASH_ENV` or a Taskfile `status:`
  command is not treated as opaque, so its `GITHUB_ENV` writes are not
  seen. The static check is a guard against mistakes, not against a
  hostile workflow; the D28 proof itself is the release-mode pass of the
  crediting CI job, and workflow changes are code-owner paths.
- `go list -test -json` selects test files and checks test registration
  for the CI build independently of the host's Go settings. A listing
  failure is reported on the threat row. Release mode requires a passing
  result from a job whose build registered the test.

The root selector covers the root module. Tests in `tools/release` are
listed in that module with race enabled and qualify through the
`accheck run -name go-release` command in `task test`. The artifact's
package must match the import path from that module's `go.mod`.
In release mode, a package/name pair declared in multiple test files
remains ambiguous because CI results identify tests by package and name.

A priority-h row marked `accepted residual` needs a signed D28 waiver in
the release checklist. The waiver is part of the batched residual
acceptance (ADR-0049): list `D28-<threat ID>` once under "Residual items",
as a three-column row with the decision and its evidence, and have Jonas
sign the one six-column `V1-RESIDUALS` row with evidence, `yes`, `Jonas` and
a valid `YYYY-MM-DD` date. A missing or repeated section, sign-off row or
item waives nothing. `tools/releasecheck` reads the same layout. The waiver
applies to that threat's accepted residual. Rows marked `mitigated` still
need CI proof, and gap rows remain findings.
