# S-rule evidence (SPEC-0015 D5)

The table is input to `go run ./tools/attackcheck`. Each row is required;
several rows for one rule mean all are required. `go` and `fuzz` names are
resolved with `go test -list`, never accepted from a source-code match alone.
`fuzz` rows must also be in the strict `task attack` manifest. `static` rows
name an exact YAML scalar command, excluding comments. `file` rows name
supporting evidence, not a claim that its tests passed.

| Rule | Kind | Package or file | Test or command | Required evidence |
|---|---|---|---|---|
| S-01 | go | ./internal/panel/authz | TestCheckGrant | Grant and changed-field authorization matrix. |
| S-02 | go | ./internal/daemon/api | TestS02NegativeTableFromGeneratedEndpoints | Generated endpoint and scope negative table. |
| S-02 | go | ./internal/shared/tokens | TestNegativeCasesEveryScope | Negative corpus for every token scope. |
| S-03 | go | ./internal/daemon/revocation | TestRevocationClosesMatchingSessionsWithinOneSecond | Delivered events end matching live sessions. |
| S-03 | file | test/e2e/specs/auth-revocation.spec.ts | – | End-to-end account and key revocation; the G1 daemon walkthrough records trigger coverage and residual delivery bounds. |
| S-04 | go | ./internal/panel/nodelink | TestAssertionRejectedPerRPC | Every RPC rejects another node identity. |
| S-05 | fuzz | ./internal/daemon/egg/template | FuzzRender | Allowlisted, single-pass egg substitution including placeholders inside values. |
| S-06 | go | ./internal/daemon/fs | TestAttackQuota | Reserve before all server-file writes. |
| S-06 | go | ./internal/daemon/fs | TestFreeReserveAndMkdirReservation | Host reserve and directory reservations. |
| S-07 | fuzz | ./internal/daemon/archive | FuzzExtractTar | Bounded archive parser. |
| S-07 | fuzz | ./internal/daemon/archive | FuzzExtractXz | Bounded xz decoder. |
| S-07 | fuzz | ./internal/daemon/archive | FuzzExtractZstd | Bounded zstd decoder. |
| S-07 | fuzz | ./internal/daemon/archive | FuzzHelperStream | The answer of the archive helper is untrusted. |
| S-07 | fuzz | ./internal/daemon/archive/helper | FuzzHelperOutput | An archive helper that dies never leaves a stream that looks whole. |
| S-07 | fuzz | ./internal/daemon/archive/decoder | FuzzHelperArchive | Bounded 7z and rar readers of the archive helper. |
| S-07 | fuzz | ./internal/daemon/archive/decoder | FuzzHelperHeader | Bounded 7z header reader of the archive helper. |
| S-07 | go | ./internal/daemon/archive | TestAttackSevenZipAndRar | Hostile 7z and rar archives are refused and leave nothing behind. |
| S-07 | file | internal/daemon/archive/helper_root_linux_test.go | – | The real sandboxed archive helper runs in the daemon-root CI matrix. |
| S-07 | fuzz | ./internal/daemon/egg/configfile | FuzzIniEdit | Bounded INI editor. |
| S-07 | fuzz | ./internal/daemon/egg/configfile | FuzzXmlEdit | Bounded XML editor. |
| S-07 | fuzz | ./internal/daemon/egg/configfile | FuzzTomlEdit | Bounded TOML editor. |
| S-08 | go | ./internal/daemon/sftp | TestHandshakeTimeout | Handshake deadline. |
| S-08 | go | ./internal/daemon/sftp | TestPreAuthCaps | Pre-auth per-IP and aggregate limits. |
| S-08 | fuzz | ./internal/daemon/sftp | FuzzSFTPHandshake | Pre-auth SSH transport fuzzing. |
| S-08 | fuzz | ./internal/daemon/api | FuzzWebSocketDecoder | WebSocket protocol decoder fuzzing. |
| S-09 | go | ./internal/panel/auth/http | TestLoginLockout | Per-account and per-IP bounded lockouts. |
| S-10 | go | ./internal/panel/auth/totp | TestVerifyWindowAndReplay | Persisted TOTP step rejects reuse. |
| S-11 | go | ./internal/panel/backups | TestBackupLimitConcurrencyThrottleAndValidation | Backup quota concurrency under row lock. |
| S-12 | go | ./internal/daemon/fs | TestAttackPaths | Server paths cannot escape the root. |
| S-12 | fuzz | ./internal/shared/safehttp | FuzzDialPolicy | Outbound target policy rejects internal paths. |
| S-13 | go | ./internal/shared/secret | TestSecretInLogsAndJSON | Secret values render redacted. |
| S-13 | static | Taskfile.yml | go run ./tools/repocheck secrets | CI lint rejects credential-like log arguments. |
| S-14 | go | ./internal/daemon/doctor | TestChecksTable | Doctor status table, warning exit codes and node-check mapping. |
| S-14 | go | ./internal/daemon/advisory | TestRefreshMatchesWarnsAndRecordsOnce | Signed runtime advisory matching, warning-only node check and deduplicated activity event across refresh and restart. |
| S-14 | go | ./internal/daemon/platform | TestDoctorRuntimeAdvisoryWarning | Doctor warns for a signed runc fixture, missing release keys or a missing verified list; rejects a foreign signature without fetching or writing. |
| S-15 | go | ./internal/daemon/network | TestAttackEgressValidation | Host and link-local isolation policy. |
| S-15 | file | internal/daemon/network/nft_root_linux_test.go | – | Real nftables effects run in the daemon-root CI matrix. |
| S-16 | go | ./tools/repocheck | TestS16ListCopiesMatch | Protected-path source and copies agree. |
| S-16 | fuzz | ./tools/gen | FuzzCatalogs | Contract catalog and generated-code proxy. |
| S-16 | fuzz | ./tools/gen | FuzzWSSchema | WebSocket schema and generated-code proxy. |
| S-16 | static | Taskfile.yml | go run ./tools/repocheck tasks | Task scope, dependency and security-critical declarations. |

## Checker modes and findings

`go run ./tools/attackcheck` checks this table, every Go package beneath the
S-16 paths taken from AGENTS.md, both contract proxies, and the real D25
ownership table from SPEC-0015. Only complete threat IDs in the first column
of walkthrough tables define rows; IDs in prose and notes do not count.
T-E1 through T-E4 are decisions, not threat IDs. Every priority-h row must
be mitigated and cite an executable Go proving test with its package path
or a Playwright test with its file and declaration line.

`go run ./tools/attackcheck -release -results /path/to/ci-artifacts` also
requires a passing proving test for every priority-h row. The artifact root
must contain `commit.txt` with the full candidate HEAD SHA, written by the
coordinator after downloading artifacts from that SHA's CI run, `ci-verdict/`
with the verdict of a green full run on it
([Release evidence](../dev/ci.md#release-evidence)), and the job artifacts
`ac-results-JOB/` or `ac-results-JOB--LEG/` with accheck TSV, raw
`go test -json` or Playwright JSON reports.
The candidate worktree must be clean; otherwise its files are not the tested
commit even when HEAD has the expected hash.
The checker verifies the CI `go` job still runs `task test` over all packages.
A skip, failure or failed package overrides a pass. Local D24 evidence and
manual checks never satisfy D28. Go proving tests must be listed by the current platform without extra build
tags; a root-only proof that cannot be resolved is reported as missing.
E2E results must match the declaration file, line and title, in a CI job
that runs the recorded Playwright task. TASK-0160 invokes release mode in `task release:check`.

Missing evidence is a finding, not permission to mark a threat mitigated.
Each diagnostic proposes updating the owning test/evidence task and rechecking
with TASK-0164. The walkthroughs retain ownership of their findings, fix tasks
and re-check columns. The S-14 implementation and its executable proving tests
are listed above; historical T-C01/T-C02 walkthrough gaps need their own
TASK-0164 re-check. Install-script signing T-I02 and enrollment T-I04 likewise
stay with their owning fix and re-check tasks.

## Local long fuzz runs (D24)

Run long fuzz runs on an otherwise idle machine and hold a host-wide lock for
heavy tests (for example `lockf -k /tmp/halvo-heavy-tests.lock`, or `flock` on a
shared Linux test VM, there as root with `GOFLAGS=-p=1`). The caller holds the
lock, so a run started through a wrapper that already holds it does not
acquire it recursively. No tooling is installed.

`task attack:long` defaults to 10 minutes per target. For a smoke shard use
`task attack:long FUZZTIME=30s SHARD=1/8`. Targets are sorted by package and
name, then assigned by index modulo shard count; the union of all shards is
exactly the short attack manifest. Empty and invalid shards fail. Each package
is compiled once and each target uses two fuzz workers; concurrency defaults
to two targets. A missing or failed target fails the run.

Every completed long run, including a failed one, writes Markdown and a sibling
`results.tsv` in the release evidence (`attack-long/`; at the repository root
or under the internal notes, see `tools/attackcheck/README.md`). The name begins with
the UTC date and candidate commit; UTC time with nanoseconds prevents shards overwriting
one another. Evidence includes commit, host, exact command, UTC start/end,
exit status, summary, full-log SHA-256 and the last 2,000 log lines. A dirty
tree is explicitly marked diagnostic. A clean committed implementation is
required for release evidence. No CI workflow invokes the long run.
