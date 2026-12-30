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
candidate binding, prerequisites and all seventeen pass conditions, as
simplified by ADR-0049 (report D, Jonas 2026-12-16). The
checker reads the current tools' output; static accheck success with allowed
gaps or `awaiting Jonas` is never sufficient for release. Manual ACs keep
accheck's generated Name/Date table, signed once per AC; the separate yes/no
companion table is gone. Conditional residuals require an explicit disposition.

The criteria that ADR-0049 changed, and how the checker decides them:

- (4) reads the generated record of `docs/release/perf.md` and re-derives
  the absolute smoke verdict: `halvod-default`, 40 bots, D70 valid, memory
  limits equal to L, zero OOM kills, MSPT p99 ≤ 50 ms, for the candidate.
  A head-to-head `(dedicated-machine run)` report no longer passes.
- (6) needs a passed fresh install with the panel usable / Paper reachable
  milestones and a measurement-conditions row. The 120 s / 300 s targets
  print a `note:` when exceeded; only more than twice a target fails.
- (7) reads `test/upgrade/start-points.txt` as published versions
  (`vX.Y.Z[-pre] SHA`); a dev-build `M1/TASK-0011`-style line is invalid.
  With no published version, a pre-release passes on evidence that records
  `NoPublishedStartPoint` (printed as a `note:`); a stable release fails.

The version selects the profile (TASK-0613,
[beta.md](../../docs/release/beta.md)): only `X.Y.Z`, `X.Y.Z-rc.N` and
`X.Y.Z-beta.N` (N at least 1, no leading zero) are accepted, anything else
exits 2. A stable version and an rc get the full criteria. Under the beta
profile every security criterion binds unchanged; criterion 1 keeps its
inventory checks (missing, duplicate or malformed coverage rows, a claim no
task implements) and fails on a `security_critical` task in `review` or
`in_progress`, while every other unfinished parity task, and an uncovered
row, is printed as a `known gap:` note grouped by area. Criterion 9 also
requires the beta's release notes to link `docs/parity/v1-parity-list.md`.

Criterion 14 also scans the unsigned build for private keys (every
profile): every file under `dist/releases/<version>`. The format is decided
by the content (magic bytes, a valid tar header checksum), never by the file
name. gzip and bzip2 streams are decompressed and read to their end, so a
missing trailer or a wrong checksum fails; tar archives (ustar, GNU and
legacy V7, so also the OCI image archives and their layers) and ZIP archives
(store and deflate, CRC-32 checked) are walked member by member, nested ones
too; an ar archive at the release root is unpacked with the system
`dpkg-deb --ctrl-tarfile` / `--fsys-tarfile` (the `.deb` payload is zstd,
outside the standard library). A PEM private key or a minisign secret key
fails the criterion, naming the file and the key kind, never its bytes.
Every archive or compression format the scan cannot open fails closed:
zstd, xz, lzip, lz4, 7z, rar, Unix compress, cpio, squashfs and an ar
archive inside another archive, as do a read error, a link or special file
at the root, a missing or empty release directory, and a missing `dpkg-deb`
when the release has an ar archive. The one exception is the archive of the
Debian source packages, which are xz files (`sourcescan.go`): a file in
`halvod-sources_<version>.tar` is accepted without a look inside if its name,
size and SHA-256 are those in `packaging/image-halvod/source-packages.txt`. A
file that is not in the list, occurs twice, differs or is missing fails, and
so does a release without the archive, or an archive with PAX records or any
other data besides its files. Content without a recognizable archive
or compression format (binaries, text, images, fonts) is scanned as plain
bytes. `dpkg-deb` is the only executable besides `go`, `git` and `task`; it
gets a fixed mode and the artifact path. On macOS install it with
`brew install dpkg`, or run the check in a Linux container with `dpkg`.

Criterion 1 reads the task files with the front matter grammar of
`tools/repocheck` (a verbatim copy, `taskfrontmatter.go`, pinned by a
test): inline comments and quotes never change a value. A task file whose
front matter cannot be parsed, or that lacks `id`, `status` or a
`true`/`false` `security_critical`, fails criterion 1 in every profile.
Under the beta profile the security-critical blocker binds every task file,
linked to a parity row or not, and the release notes need a rendered
Markdown link (relative or repository-absolute; not a mention, an HTML
comment, code or an external URL) to `docs/parity/v1-parity-list.md`.

Jonas sign-off rows are derived from the checklist itself: every data row
of a sign-off section (the batched v1 residual acceptance, external review,
vulnerability exceptions, prerequisites, and for a stable release the RC
result) gates its criterion, and a row in an unknown section gates
criterion 9, so a new row cannot be forgotten. A fixed minimum list in
`signoff.go` additionally fails the gate when a known row is deleted.
Two sign-offs are batched: `V1-RESIDUALS` (criterion 2) and `RC-RESULT`
(criterion 9, stable only). Their items are listed in the "Residual items"
and "RC checks" sections as three-column rows (ID, what, evidence); each
item of the fixed floor must be listed exactly once with evidence, and a
walk-through residual newly marked "needs Jonas" must be listed too.
The manual-AC table is checked separately; FINAL-GO is never required.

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
candidate mismatch/dirty/missing evidence, D26 status enforcement, the
absolute perf bar per recorded value, install targets and the gross-regression
line, published start points and the no-published-version case, batched
residual items, duplicate/invalid approvals, stable RC result, proof identity
and failure precedence, evidence-only ancestry, and the no-publish plan.
The Unix process test uses a synchronized helper process, without sleeps.

```sh
go test -race -p 4 ./tools/releasecheck/...
```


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
