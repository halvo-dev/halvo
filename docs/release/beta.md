# Beta releases (v1.0.0-beta.N)

`v1.0.0-beta.1` is the first public pre-release of Halvo (Jonas, 2026-12-16).
`rc` and stable `v1.0.0` follow only at full visible parity
([ADR-0046](../decisions/0046-v1-scope-full-visible-parity.md)). A beta is
published to the `beta` channel like any pre-release; only Jonas tags, signs
and approves the publish job (ADR-0024).

## Beta profile of `release:check`

`task release:check RELEASE_VERSION=X.Y.Z-beta.N` evaluates the seventeen
[release criteria](v1-criteria.md) with the beta profile below. A
`X.Y.Z-rc.N` or stable `X.Y.Z` version keeps the full criteria. Every
security criterion binds a beta exactly as it binds an rc. The beta profile
changes one criterion, parity completion, and adds one check; the version
rule and the artifact secret scan are new for every profile. The coordinator
confirmed this table on 2026-12-18 (TASK-0613).

| # | Criterion | rc and stable | beta | Differs |
|---|---|---|---|---|
| — | Version | SemVer without a leading `v` | Only `X.Y.Z`, `X.Y.Z-rc.N` and `X.Y.Z-beta.N` are accepted, with `N` ≥ 1 and no leading zero. `1.0.0-beta`, `1.0.0-beta.01`, `1.0.0-alpha.1` exit 2. | **yes**, stricter for every profile |
| 1 | Parity and done tasks | Fails on any claimed parity row whose implementing task is not `done` (D26) or whose coverage status is not claimed, and on a task file whose front matter cannot be parsed (repocheck's grammar). | Inventory integrity still fails: a baseline item without a coverage row, a duplicate or malformed row, a claimed row without any implementing task, an empty baseline. A `security_critical` task in `review` or `in_progress` fails, whether or not a parity row links it: its code may be on `main`, or about to land, without the task being done. Every other unfinished task of a claimed row (a security-critical one only while `open`, `ready`, `draft` or not started), and an uncovered row, becomes a `known gap:` note grouped by area and does not fail. | **yes** |
| 2 | Threat walk-through and residuals | `attackcheck`, all eight walk-through files with no `gap`, `V1-RESIDUALS` signed with every residual item listed. | Same. | no |
| 3 | S-rule completeness | `attackcheck` inventory. | Same. | no |
| 4 | Absolute performance smoke | ADR-0049 absolute smoke for the candidate. | Same. | no |
| 5 | AC coverage and manual ACs | Full candidate CI, no missing AC, the manual ACs signed. | Same. | no |
| 6 | Fresh install | Clean install with times and conditions; only more than twice a target fails. | Same. The RC install-budget item (`RC-INSTALL-BUDGET`) is RC-only, as for an rc. | no |
| 7 | Upgrade | Every published start point; before the first published version a pre-release passes on `NoPublishedStartPoint` evidence. | Same. beta.1 passes on `NoPublishedStartPoint`; from beta.2 on, beta.1 is a start point. | no |
| 8 | Operator guide | `task docs:check`. | Same. | no |
| 9 | Blockers, keys, protection, build, notes, channels | `BLOCKERS`, `MAIN-PROTECTION`, `RELEASE-KEYS`, unsigned build, release notes, no expired channel index (`.sigs` verified with the release keys). `RC-RESULT` binds stable only. | Same, and the release notes must also have a Markdown link to the parity list (`docs/parity/v1-parity-list.md`, relative or repository-absolute) as the known-gaps reference; a mention, an HTML comment or an external URL does not count. `RC-RESULT` does not apply. | **yes**, added check |
| 10 | External review | `EXTERNAL-REVIEW` signed (review done or waiver with a dated v1.x plan). | Same. | no |
| 11 | Parity sections D and E | All 71 D/E rows with spec, test and a CI proof. | Same. | no |
| 12 | License audit | `task license:audit`. | Same. | no |
| 13 | Vulnerability policy | `task vuln`, signed exceptions only. | Same. | no |
| 14 | SBOM, reproducibility, no secret in artifacts | `task release:sbom`, `task release:repro`, and the artifact secret scan: every file of `dist/releases/<version>`, gzip and bzip2 streams (read to the end, checksum verified), tar and ZIP members at any depth, OCI image layers and `.deb` contents (via `dpkg-deb`) must hold no PEM private key and no minisign secret key. Formats are detected by content; any archive or compression format the scan cannot open (zstd, xz, 7z, rar and others), a read error and a missing `dpkg-deb` fail closed. One exception: `halvod-sources_<version>.tar` holds Debian source packages, most of them xz. The scan accepts a file in it without a look inside only if its name, size and SHA-256 are those in `packaging/image-halvod/source-packages.txt` of the candidate; a file that is not in the list, occurs twice, differs or is missing fails. | Same. | **new** for every profile |
| 15 | Accessibility | `task a11y`. | Same. | no |
| 16 | Internationalization | `task i18n:check`, `task gen:check`. | Same. | no |
| 17 | Priority-h threats in CI | `attackcheck -release`. | Same. | no |

### Why criterion 1 is the only relaxed row

A beta at partial parity is the point of the release. A missing feature is
not a vulnerability: the security gates (2, 3, 11, 13, 14, 17), the signed
residuals and the fresh-install gate judge the code that is on `main` at the
candidate commit, finished or not. The known-gaps notes are the list the
release notes publish. A coverage table that has lost a row, or a claim no
task implements, is still an inventory error and still fails. A
security-critical task in review or in progress is not a gap but unfinished
security work that may already be on `main`, so it blocks the beta.

## Release notes and changelog

The notes are [notes/1.0.0-beta.1.md](notes/1.0.0-beta.1.md), written from
the template: beta status in the first paragraph, the upgrade path, the
security status, and the known gaps grouped by area with the link to the
[parity list](../parity/v1-parity-list.md). `release.yml` publishes them as
the body of the GitHub release. [CHANGELOG.md](../../CHANGELOG.md) has the
beta.1 entry that links to them.

The known gaps list the parity backlog (TASK-0509 to TASK-0618) that is not
done on 2026-12-18. Before the tag, compare it with the `known gap:` lines of
`task release:check RELEASE_VERSION=1.0.0-beta.1` at the candidate commit
and remove every item that has been finished since.

## Upgrade path

beta.1 is the first published version (2026-12-24). It passed criterion 7
with an upgrade between two locally built candidates and the record
`NoPublishedStartPoint`
([ADR-0049](../decisions/0049-release-gate-simplification.md) §4). Since then
it is the first entry of `test/upgrade/start-points.txt`:

```text
v1.0.0-beta.1 52aa34bd439bc2dd52754869adbd0b14a4ab59b9
```

Every later beta, rc and stable release must upgrade from beta.1, so its
database schema is a published state: later schema changes follow the
expand/contract rule (AGENTS.md §8). Operators update a beta install to
later betas and to v1.0.0 from the **Updates** page.

## Candidate release evidence

Use the public repository's **Candidate release evidence** workflow for the
upgrade gate and the separate fresh-VM AC. GitHub registers manual workflows
from the default branch. Dispatch from a ref that contains the workflow and
has the candidate commit in its history:

```sh
CANDIDATE_SHA=$(git rev-parse HEAD)
gh workflow run release-evidence.yml -R halvo-dev/halvo --ref main \
  -f candidate_sha="$CANDIDATE_SHA"
```

Wait for both KVM jobs and take the run ID from the workflow run. In a clean
checkout of the measured commit with the maintainer notes available at
`$HALVO_INTERNAL_DIR` (absolute path), import the Markdown/TSV pairs:

```sh
for kind in upgrade fresh-vm; do
  gh run download "$RUN_ID" -R halvo-dev/halvo \
    -n "release-evidence-$kind-$CANDIDATE_SHA" \
    -D "$HALVO_INTERNAL_DIR/docs/release/evidence/$kind"
done
```

Use the original, successful evidence pairs. The upgrade results include
`TestOldDaemonRefusedUntilUpgraded`, `CandidateSelfUpdateAndRollback`, and
either the published start-point tests or `NoPublishedStartPoint`. The
separate fresh-VM report supplies SPEC-0012 AC-09 under its own install
budgets. Criterion 6 still needs the operator's fresh-install record.

Start with `RESULTS` set to the absolute path of the candidate's downloaded
CI results directory. With the candidate's maintainer notes mounted, rerun
the seven contract tests whose spec dependencies cause public CI to skip
them. Keep the public CI artifact and record the supplementary run in its
own Go shard directory:

```sh
AC_RESULTS_DIR="$RESULTS/ac-results-go-tests-3--internal-notes" \
  go run ./tools/accheck run -name spec-contracts -format gotest -- \
  go test -count=1 -run '^Test(JVMProfilesNormativeAndGenerated|(Resources|CoreOperations|Backups|Schedules|Account|Admin)ThreatModelDelta)$' ./tools/gen
```

Check that all seven entries in the resulting TSV are `pass`. The original
`skip` rows remain skips. For SPEC-0015 AC-05, run `task perf:smoke` on the
isolated Linux test host under its VM lock and retain the generated
`perf-smoke` Markdown/TSV pair in the same notes directory. That run supplies
P-class coverage. Criterion 4 uses the absolute smoke record in
[perf.md](perf.md).

```sh
go run ./tools/accheck -results "$RESULTS" -commit "$CANDIDATE_SHA" -v
task release:check RELEASE_VERSION=1.0.0-beta.1 RESULTS="$RESULTS" FRESH_VM="$FRESH_VM"
```

## get.halvo.dev beta paths

The [check list](get-halvo-dev.md#check-list) with the beta paths. The
redirect checks need no published release; checked on 2026-12-18 at
00:35 UTC:

```sh
dig +short get.halvo.dev AAAA
curl -sSI http://get.halvo.dev/channels/beta.json | grep -iE '^(HTTP|location)'
for p in channels/beta.json channels/beta.json.sigs \
         releases/1.0.0-beta.1/manifest.json releases/1.0.0-beta.1/manifest.json.sigs \
         releases/1.0.0-beta.1/install.sh releases/1.0.0-beta.1/install.sh.minisig \
         releases/1.0.0-beta.1/node.sh releases/1.0.0-beta.1/node.sh.minisig; do
  printf '%s -> ' "$p"
  curl -sSI "https://get.halvo.dev/$p" | tr -d '\r' | awk 'tolower($1)=="location:"{l=$2} /^HTTP/{s=$2} tolower($1)=="cache-control:"{c=$0} END{print s, l, c}'
done
```

| Path | Result on 2026-12-18 |
|---|---|
| DNS `get.halvo.dev AAAA` | Cloudflare edge addresses (proxied) |
| `http://get.halvo.dev/channels/beta.json` | 301 to `https://get.halvo.dev/channels/beta.json` |
| `/channels/beta.json` | 302 to `…/releases/download/channels/beta.json`, no `Cache-Control` |
| `/channels/beta.json.sigs` | 302 to `…/releases/download/channels/beta.json.sigs`, no `Cache-Control` |
| `/releases/1.0.0-beta.1/manifest.json` and `.sigs` | 302 to `…/releases/download/v1.0.0-beta.1/manifest.json` and `.sigs` |
| `/releases/1.0.0-beta.1/install.sh` and `.minisig` | 302 to `…/releases/download/v1.0.0-beta.1/install.sh` and `.minisig` |
| `/releases/1.0.0-beta.1/node.sh` and `.minisig` | 302 to `…/releases/download/v1.0.0-beta.1/node.sh` and `.minisig` |
| Following the redirect (`-L`, `--proto-redir =https`, at most 3 hops) | 404 at GitHub after one redirect: nothing is published yet, as expected |

`…` is `https://github.com/halvo-dev/halvo`. Every target matches the
redirect rules of [get.halvo.dev](get-halvo-dev.md#redirect-rules).

After publish (normal user, not `halvo-sign`):

```sh
# The beta index and its signatures download through the redirect.
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
  -o /tmp/beta.json https://get.halvo.dev/channels/beta.json
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
  -o /tmp/beta.json.sigs https://get.halvo.dev/channels/beta.json.sigs
jq -r '.channel, .latest, .issued_at, .expires_at' /tmp/beta.json
#   expect: beta, 1.0.0-beta.1, the publish run's assembly time, 30 days later

# The release files download through the redirect.
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
  -o /tmp/manifest.json https://get.halvo.dev/releases/1.0.0-beta.1/manifest.json

# The publish gate on exactly what clients receive, and straight from GitHub.
task release:verify:published RELEASE_VERSION=1.0.0-beta.1
task release:verify:published RELEASE_VERSION=1.0.0-beta.1 FROM=github:halvo-dev/halvo DIR=dist/published-github

# release:check reads the published index (criterion 9): no expiry warning.
# RESULTS and FRESH_VM as in the pre-tag check of Jonas's steps below.
task release:check RELEASE_VERSION=1.0.0-beta.1 RESULTS="$RESULTS" FRESH_VM="$FRESH_VM"
```

The short `https://get.halvo.dev/install.sh` keeps answering 404 at GitHub
after beta.1: it follows GitHub's "Latest", which only a stable release
moves. Beta installs use `https://get.halvo.dev/channels/install.sh` with
`--channel beta`, an asset of the `channels` release, or the versioned script.

## Beta index re-issue date

The channel index is valid for 30 days (`release.MaxIndexValidity`) from its
`issued_at`, which the publish run's assemble job sets when it builds the
draft, not when Jonas approves the publish job. `release:check` warns 10
days before `expires_at` (TASK-0516), and `install.sh` refuses an expired
index.

- Expiry: `expires_at` of the published `channels/beta.json` = `issued_at` + 30 days.
- Re-issue date: **`issued_at` + 20 days**, the day the `release:check` warning starts. For the index of beta.1 that is 2027-01-13 (expiry 2027-01-23). After a later release, read the values with the `jq` line above and put the new date in the calendar.
- How: [Re-issuing the channel index](../release.md#re-issuing-the-channel-index), as normal user and `halvo-sign`, with `-previous` set to the current `beta.json`. A later beta publishes a new index and resets the date.

## Post-publish smoke install

The fresh-VPS evidence of this task uses a locally served, test-signed
candidate (release evidence in the internal notes). The install from the real
`get.halvo.dev` beta channel can only run after publishing. On a freshly
imaged test VPS, as root:

```sh
curl -fsSL https://get.halvo.dev/releases/1.0.0-beta.1/install.sh | sudo bash -s -- --channel beta --version 1.0.0-beta.1
```

Then the setup wizard, the node step (`node.sh --local` with the command the
wizard shows, which carries `--channel beta --version 1.0.0-beta.1`) and one
Paper server reachable on its port. Record the date, the commands and the
result with the beta.1 release evidence in the internal notes.

## Fresh-VPS evidence

Criterion 6 evidence for beta.1 comes from a fresh test VPS
(Ubuntu 24.04 noble, reimaged for the run; it has no
`/dev/kvm`, so it is the fresh machine itself) with
`test/install/fresh-vm.sh` in remote mode, unchanged: the candidate commit
is built with throwaway test keys, the signed release site is served from
the build machine through an ssh reverse tunnel, and the run installs the
panel, completes the setup wizard, enrolls the host with `node.sh --local`,
starts one Paper server and checks that it is reachable, then updates and
rolls back. The harness numbers its test releases `0.90.x` (or `0.91.N`)
and publishes them on the `stable` channel of its local site, so this run
does not use the literal `--channel beta --version 1.0.0-beta.1` form; that
form is the post-publish smoke install above.

The evidence (commit SHA, image and hardware, the commands, panel usable and
Paper reachable times, measurement conditions, the redacted transcript and
`report.md` with its sibling `commit.txt`) is recorded in
the beta.1 release evidence of the internal notes, after the
candidate commit is fixed on `main`. `release:check` reads it as `FRESH_VM`.

## Jonas's steps for v1.0.0-beta.1

From [Release quickstart § Every release](quickstart.md#every-release), with
the values of this release: version `1.0.0-beta.1`, tag `v1.0.0-beta.1`,
channel `beta`, repository `halvo-dev/halvo`. Every command below reads its
inputs from these shell variables. Set them once per shell; the two marked
values make every command fail until they are filled in.

`CANDIDATE_SHA` is the **release commit**, the commit that gets the tag. It is
not the commit `task perf:absolute` measured: [perf.md](perf.md) names the
measured commit and can only be committed after it, while the CI, fresh-VPS,
KVM and `perf:smoke` evidence must name the tagged commit itself. The
coordinator therefore prepares the release in this order, and nothing else is
merged to `main` between the first step and the tag:

1. `task perf:absolute` on the candidate commit.
2. A pull request that changes only `docs/release/perf.md`. Its merge commit
   is the release commit.
3. On the release commit: the push runs of `ci.yml`, the release gates and
   `release-candidate.yml`, and dispatched runs of `e2e-eggs.yml` and
   [`release-evidence.yml`](#candidate-release-evidence).
4. `task perf:smoke` at the release commit on the test VPS.
5. The [fresh-VPS run](#fresh-vps-evidence) of the release commit on a newly
   imaged VPS.
6. `release:check`, which may then fail only on rows awaiting Jonas.

```sh
CANDIDATE_SHA='fill in: full SHA of the release commit on main'    # the coordinator, with the evidence
HALVO_PUBKEY='fill in: absolute path to halvo-1.pub'               # Jonas (release-keys.md)
RESULTS="$HOME/halvo-1.0.0-beta.1/ci"                              # CI artifacts of the candidate
FRESH_VM='fill in: absolute path to report.md of the beta.1 fresh-VPS run'  # release evidence, internal notes
```

Prerequisites for the normal macOS user, besides those of the
[release criteria](v1-criteria.md) (Go, Node, pnpm, Task, Docker, Syft):
`dpkg-deb` on `PATH` (`brew install dpkg`), because criterion 14 unpacks the
`.deb` packages with it and fails closed without it; or run the check in a
Linux container that has `dpkg`. `jq` for the index check after publishing.

### Before the tag

1. Normal user: the release commit's CI artifacts into `RESULTS`. The
   `ci.yml` run of the push to `main` and the dispatched `e2e-eggs.yml` run at
   `CANDIDATE_SHA` must be green, and so must the `release-gates.yml` run of
   that push (licenses, SBOM and the tests of the gates). Their `ac-results-*`
   artifacts are the CI evidence, `ci-verdict` proves that the `ci.yml` run was
   a full one, and `commit.txt` names the SHA they belong to. If a later merge
   replaced the waiting run of this commit, start all three by hand
   ([CI in two stages](../dev/ci.md#main)).

   ```sh
   gh run list --repo halvo-dev/halvo --workflow ci.yml --commit "$CANDIDATE_SHA"      --json databaseId,event,conclusion
   gh run list --repo halvo-dev/halvo --workflow release-gates.yml --commit "$CANDIDATE_SHA" --json databaseId,event,conclusion
   gh run list --repo halvo-dev/halvo --workflow e2e-eggs.yml --commit "$CANDIDATE_SHA" --json databaseId,event,conclusion
   CI_RUN='fill in: databaseId of the green push run above'
   EGGS_RUN='fill in: databaseId of the green e2e-eggs run above'
   mkdir -p "$RESULTS"
   for run in "$CI_RUN" "$EGGS_RUN"; do
     gh run download "$run" --repo halvo-dev/halvo --pattern 'ac-results-*' --dir "$RESULTS"
   done
   gh run download "$CI_RUN" --repo halvo-dev/halvo --name ci-verdict --dir "$RESULTS/ci-verdict"
   printf '%s\n' "$CANDIDATE_SHA" > "$RESULTS/commit.txt"
   ```

   `FRESH_VM` is the `report.md` of the fresh-VPS run (see
   [Fresh-VPS evidence](#fresh-vps-evidence)); its sibling `commit.txt` names
   the same SHA.
2. Normal user, in a clean checkout at `CANDIDATE_SHA` with the internal
   notes: the reproducible build, then the release check. The check needs the
   evidence of `release:repro` for this commit (SPEC-0012 AC-03) and must fail
   only on rows awaiting Jonas.

   ```sh
   git fetch origin main && git switch --detach "$CANDIDATE_SHA"
   task release:repro
   task release:check RELEASE_VERSION=1.0.0-beta.1 RESULTS="$RESULTS" FRESH_VM="$FRESH_VM"
   ```

3. Jonas signs those rows of his release checklist: `V1-RESIDUALS` (T-L02
   is one of its items), `EXTERNAL-REVIEW` (the waiver must name this beta
   and the v1.x plan date), `BLOCKERS` (naming
   `CANDIDATE_SHA`), `MAIN-PROTECTION`, `RELEASE-KEYS` and the three manual
   ACs, then runs step 2 again: the verdict must be "ready for Jonas's
   decision". The waiver text in
   [the release notes](notes/1.0.0-beta.1.md) is settled before the candidate
   is chosen: any later change on `main` makes a new release commit and voids
   its evidence.

### Tag, sign, publish

4. Normal user: check that the candidate run of `release-candidate.yml` on
   `CANDIDATE_SHA` is green.

   ```sh
   gh run list --repo halvo-dev/halvo --workflow release-candidate.yml --commit "$CANDIDATE_SHA"
   ```

   If the list shows `cancelled`, a later push to `main` superseded the
   build: start it again with `gh run rerun <run id>`, which nothing cancels.

5. Normal user: push the signed tag on that commit; `release.yml` starts. If
   Git signs with an SSH key, that key must also be registered on GitHub as a
   signing key; an authentication key alone shows the tag as unverified.

   ```sh
   git fetch origin main && git tag -s v1.0.0-beta.1 -m "Halvo 1.0.0-beta.1" "$CANDIDATE_SHA"
   git push origin v1.0.0-beta.1
   ```

6. Wait for the draft release `v1.0.0-beta.1`; leave the publish job
   waiting for approval.
7. On github.com: a fresh fine-grained token for `halvo-sign` (owner
   `halvo-dev`, only `halvo-dev/halvo`, Contents read and write, Metadata
   read, expiry 7 days). As `halvo-sign` (fast user switching): store it
   with `/usr/local/bin/gh auth login --hostname github.com --git-protocol https`
   and check `/usr/local/bin/gh auth status`.
8. Normal user, never `halvo-sign`: rebuild. `PUBKEYS` must be an absolute
   path (the task runs in `tools/release`). It can run on another machine, for
   example a throwaway server; copy its report to the path below.

   ```sh
   task release:rebuild RELEASE_VERSION=1.0.0-beta.1 REPO=halvo-dev/halvo \
     PUBKEYS="$HALVO_PUBKEY" \
     REPORT=/Users/Shared/halvo-1.0.0-beta.1-rebuild.json
   ```

9. `v1.0.0-beta.1` is signed in a throwaway container instead (amendment of
   [ADR-0024](../decisions/0024-release-signing-own-key-plus-sigstore.md#amendment-2026-12-23-key-and-signing-step-of-v100-beta1)); the container runs the same `release sign` command
   with Jonas's own GitHub login, so the `halvo-sign` token steps do not apply. With a
   signing user, as `halvo-sign`: build the tool from the reviewed `main` commit, attach
   the key image, sign, detach. Set `CANDIDATE_SHA` again in this user's
   shell.

   ```sh
   CANDIDATE_SHA='fill in: full SHA of the release commit on main'
   cd ~/halvo && git fetch --tags origin && git checkout --detach "$CANDIDATE_SHA"
   cd tools/release && CGO_ENABLED=0 GOFLAGS=-mod=readonly \
     GOTOOLCHAIN="go$(awk '/^go /{print $2}' go.mod)" \
     go build -trimpath -o ~/halvo-release .
   codesign --force -s - -o runtime ~/halvo-release

   hdiutil attach -owners on -nobrowse -mountpoint ~/halvo-key ~/HALVO-RELEASE-KEY.dmg
   cd ~/halvo/tools/release
   ~/halvo-release sign -version 1.0.0-beta.1 -repo halvo-dev/halvo \
     -pubkeys ~/halvo-key/release-keys/halvo-1.pub \
     -seckey ~/halvo-key/release-keys/halvo-1.key \
     -report /Users/Shared/halvo-1.0.0-beta.1-rebuild.json -repo-dir ../.. -upload
   hdiutil detach ~/halvo-key
   ```

   Read the summary, type `1.0.0-beta.1` when asked, and enter the key
   password only at minisign's prompt. `-upload` uploads the signatures
   (step 7 of the quickstart). Switch back to the normal user.
10. Normal user, in the browser: approve the `release` environment in the
    waiting `release.yml` run of `v1.0.0-beta.1`.

### After publishing

11. Normal user: the post-publish checks of
    [get.halvo.dev beta paths](#gethalvodev-beta-paths) above (download the
    beta index and its `.sigs`, `release:verify:published` through
    `get.halvo.dev` and from GitHub, `release:check` without an expiry
    warning), and note the [re-issue date](#beta-index-re-issue-date).

    ```sh
    curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
      -o /tmp/beta.json https://get.halvo.dev/channels/beta.json
    jq -r '.latest, .issued_at, .expires_at' /tmp/beta.json
    task release:verify:published RELEASE_VERSION=1.0.0-beta.1
    ```

12. On github.com: revoke the `halvo-sign` token.
13. Coordinator, by pull request: add the first upgrade start point to
    `test/upgrade/start-points.txt`, the line `v1.0.0-beta.1` followed by
    `CANDIDATE_SHA` (the commit the tag points to), and run the
    [post-publish smoke install](#post-publish-smoke-install) on a freshly
    imaged test VPS.

Checked on 2026-12-18 without a candidate: `gh run list`, `gh run download`
and `git tag` accept the flags above (`--help`), `task --dry` renders
`release:check`, `release:rebuild` and `release:verify:published` with
these variables, `tools/release sign -help` lists `-version`, `-repo`,
`-pubkeys`, `-seckey`, `-report`, `-repo-dir` and `-upload`, and every block
parses with `bash -n`.
