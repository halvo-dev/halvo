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
| 1 | Parity and done tasks | Fails on any claimed parity row whose implementing task is not `done` (D26) or whose coverage status is not claimed. | Inventory integrity still fails: a baseline item without a coverage row, a duplicate or malformed row, a claimed row without any implementing task, an empty baseline. A `security_critical` task in `review` or `in_progress` fails: its code may be on `main`, or about to land, without the task being done. Every other unfinished task of a claimed row (a security-critical one only while `open`, `ready`, `draft` or not started), and an uncovered row, becomes a `known gap:` note grouped by area and does not fail. | **yes** |
| 2 | Threat walk-through and residuals | `attackcheck`, all eight walk-through files with no `gap`, `V1-RESIDUALS` signed with every residual item listed. | Same. | no |
| 3 | S-rule completeness | `attackcheck` inventory. | Same. | no |
| 4 | Absolute performance smoke | ADR-0049 absolute smoke for the candidate. | Same. | no |
| 5 | AC coverage and manual ACs | Full candidate CI, no missing AC, the manual ACs signed. | Same. | no |
| 6 | Fresh install | Clean install with times and conditions; only more than twice a target fails. | Same. The RC install-budget item (`RC-INSTALL-BUDGET`) is RC-only, as for an rc. | no |
| 7 | Upgrade | Every published start point; before the first published version a pre-release passes on `NoPublishedStartPoint` evidence. | Same. beta.1 passes on `NoPublishedStartPoint`; from beta.2 on, beta.1 is a start point. | no |
| 8 | Operator guide | `task docs:check`. | Same. | no |
| 9 | Blockers, keys, protection, build, notes, channels | `BLOCKERS`, `MAIN-PROTECTION`, `RELEASE-KEYS`, unsigned build, release notes, no expired channel index (`.sigs` verified with the release keys). `RC-RESULT` binds stable only. | Same, and the release notes must also link the parity list (`docs/parity/v1-parity-list.md`) as the known-gaps reference. `RC-RESULT` does not apply. | **yes**, added check |
| 10 | External review | `EXTERNAL-REVIEW` signed (review done or waiver with a dated v1.x plan). | Same. | no |
| 11 | Parity sections D and E | All 71 D/E rows with spec, test and a CI proof. | Same. | no |
| 12 | License audit | `task license:audit`. | Same. | no |
| 13 | Vulnerability policy | `task vuln`, signed exceptions only. | Same. | no |
| 14 | SBOM, reproducibility, no secret in artifacts | `task release:sbom`, `task release:repro`, and the artifact secret scan: every file of `dist/releases/<version>`, tarball members, OCI image layers and `.deb` payloads (via `dpkg-deb`) must hold no PEM private key and no minisign secret key; unreadable content and a missing `dpkg-deb` fail closed. | Same. | **new** for every profile |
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

beta.1 is the first published version. `test/upgrade/start-points.txt` is
empty until then, so the upgrade gate (criterion 7) of beta.1 runs between
two locally built candidates and records `NoPublishedStartPoint`
([ADR-0049](../decisions/0049-release-gate-simplification.md) §4). After
publishing, beta.1 becomes the first start point:

```text
v1.0.0-beta.1 <full SHA of the commit the tag v1.0.0-beta.1 points to>
```

From then on every beta, rc and stable release must upgrade from beta.1, so
its database schema is a published state: later schema changes follow the
expand/contract rule (AGENTS.md §8). Operators update a beta install to
later betas and to v1.0.0 from the **Updates** page.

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
task release:check RELEASE_VERSION=1.0.0-beta.1 RESULTS=… FRESH_VM=…
```

The short `https://get.halvo.dev/install.sh` keeps answering 404 at GitHub
after beta.1: it follows GitHub's "Latest", which only a stable release
moves. Beta installs use the versioned script.

## Beta index re-issue date

The channel index is valid for 30 days (`release.MaxIndexValidity`) from its
`issued_at`, which the publish run's assemble job sets when it builds the
draft, not when Jonas approves the publish job. `release:check` warns 10
days before `expires_at` (TASK-0516), and `install.sh` refuses an expired
index.

- Expiry: `expires_at` of the published `channels/beta.json` = `issued_at` + 30 days.
- Re-issue date: **`issued_at` + 20 days**, the day the `release:check` warning starts. For a draft assembled on 2026-12-20 that is 2027-01-09 (expiry 2027-01-19); read the real values with the `jq` line above right after publishing and put the date in the calendar.
- How: [Re-issuing the channel index](../release.md#re-issuing-the-channel-index), as normal user and `halvo-sign`, with `-previous` set to the current `beta.json`. A later beta publishes a new index and resets the date.

## Post-publish smoke install

The fresh-VPS evidence of this task uses a locally served, test-signed
candidate (`docs/release/evidence/1.0.0-beta.1/`). The install from the real
`get.halvo.dev` beta channel can only run after publishing. On a freshly
imaged test VPS (`staging.halvo.dev`), as root:

```sh
curl -fsSL https://get.halvo.dev/releases/1.0.0-beta.1/install.sh | sudo bash -s -- --channel beta --version 1.0.0-beta.1
```

Then the setup wizard, the node step (`node.sh --local` with the command the
wizard shows, which carries `--channel beta --version 1.0.0-beta.1`) and one
Paper server reachable on its port. Record the date, the commands and the
result in `docs/release/evidence/1.0.0-beta.1/post-publish.md`.
