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
