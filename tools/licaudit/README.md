# Release gates

Run from the repository root with pnpm **12.21.0** and the Go toolchain
selected by `go.mod`. `task license:audit` first runs the existing bot
closure audit, then checks the root, release and generator module graphs,
the production workspace npm closure (`pnpm -r licenses list --json --prod`)
and every entry in `internal/shared/binaries/binaries.lock.json`.

Go licenses are read from the exact downloaded module's license files.
Standard MIT, BSD, Apache, ISC and MPL grants are normalized to SPDX;
unknown grants fail for review. SPDX `AND`, `OR` and parentheses are
parsed; unknown identifiers and malformed expressions fail closed. The
Allowed licenses table in `docs/licenses.md` is the policy. Its scoped
exceptions are kept scoped, never converted to global grants.

The approved `logex@v1.1.10` and `xi2/xz` exceptions apply only to graph
references. The gate resolves both shipped Linux architectures and the
compiled root/release test and generator-tool closures; either module
becoming compiled loses its exception. A vendored copy of logex also fails.
No grant is inferred for logex. SPDX LicenseRef identifiers explicitly mark
these exact-version exceptions.

`task release:sbom` creates an unsigned source dependency inventory and
converts it with **Syft 1.57.1** (Apache-2.0, non-shipped). The official
release checksum manifest has the committed SHA-256
`92466b2b1a4695ee908f8a1567f4ff074e0fbb4f34da28463927a2630901fe2c`;
the archive is verified against it on every run. Outputs are under
`.task/release-gates/`. The source SBOM complements the binary, deb and
image SBOMs of `tools/release` and `release.yml`; it does not claim to be
an image operating-system inventory. No tool scans arbitrary repository
files, credentials or environment files.

`task vuln` enforces [the policy](../../docs/release/vuln-policy.md).
govulncheck v1.10.0 is selected explicitly, not from an overridable PATH.
No report or scanner error is silently treated as a clean scan.

`task release:repro` requires committed candidate sources and the external
heavy-test lock. It runs the existing release binary reproducibility test,
which compares two fresh Linux/amd64 builds (empty second build cache),
checks release metadata and rejects checkout paths. Before that, it embeds
the production SPA with `task build` and compares two fresh SPA builds
using the same byte comparator as the seeded violation. It writes D24 Markdown
and derived TSV evidence into `repro/` of the release evidence (at the
repository root, else under the internal notes in `$HALVO_INTERNAL_DIR`,
default `internal-notes`, which must lie inside the checkout), including
failed runs, then propagates the command's exit code. Without internal notes
the test still runs and decides the exit code; the record is skipped with
"internal notes not present: release:repro evidence skipped". No signature or key
is involved. The broader unsigned packaging tests remain in `task test`.

`task release:gates:test` proves the violation fixtures are rejected. For
direct non-zero CLI examples:

```sh
go run ./tools/licaudit audit -inventory tools/licaudit/testdata/disallowed.json
go run ./tools/licaudit sbom -inventory tools/licaudit/testdata/disallowed.json
go run ./tools/licaudit repro -first tools/licaudit/testdata/nonrepro/first -second tools/licaudit/testdata/nonrepro/second
go run ./tools/licaudit vuln -root tools/licaudit/testdata/vulnerable
```

The vulnerability fixture is an isolated module with a reachable
`golang.org/x/text/language.ParseAcceptLanguage` call (GO-2022-1059). It is never imported
or shipped. Scanner-parser fixtures additionally test offline, deterministic
rejection and malformed reports. The i18n CLI fixtures live under
`tools/i18ncheck/testdata/release-violations.json`; the Axe fixture is in
`test/e2e/a11y/fixtures/`. The aggregate `release:check` task is owned by
TASK-0160 and calls these public task names.
