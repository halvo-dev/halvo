# v1 release criteria

SPEC-0015 D1, D14, D20, D23 and D28 define the seventeen gates below, as
simplified by [ADR-0049](../decisions/0049-release-gate-simplification.md)
(report D, accepted by Jonas on 2026-12-16).
**Current status (2026-12-17): blocked. No release approval is claimed.**
Only Jonas selects a candidate commit on `main`, accepts residuals and gives
the final go (ADR-0024). The one sign-off document is
Jonas's release checklist (maintainer notes, not in the public repository); this page references
its rows instead of duplicating approvals. Never fill an approval for Jonas.

Run from a clean, committed candidate checkout:

```sh
task release:check RELEASE_VERSION=1.0.0-rc.1 \
  RESULTS=/absolute/path/to/candidate-ci-artifacts \
  FRESH_VM=/absolute/path/to/fresh-vm/artifacts/report.md
```

`RESULTS/commit.txt` and the fresh-VM report's sibling `commit.txt` must
contain the full candidate SHA. `RESULTS/ci-verdict/` must hold the `ci-verdict`
artifact of the same `ci.yml` run; without it, or after a reduced run, the check
refuses the results. Download CI artifacts from that SHA into
`RESULTS/ac-results-JOB[--LEG]/`; use `accheck run`'s normalized TSV artifacts
for D/E proof matching. Keep the unmodified original reports and logs with
them. `release:check` reads the fresh-VM report; it never boots another VM. The report must contain the TASK-0201 milestone rows `| ↳ panel usable | DURATION | … |` and `| ↳ Paper reachable | DURATION | … |` (Go duration syntax); installed/running alone do not prove usable/reachable.
`FRESH_VM` is the install report of the fresh host (the rc.1 VPS for an RC, the nested-VM run otherwise); it must also carry its `| ↳ Measurement conditions: … |` row.
Missing inputs fail closed. Older evidence is insufficient: upgrade evidence
may name an ancestor only when every intervening change is inside
the release evidence (D24; internal notes). CI evidence must name HEAD exactly. Performance reports and Jonas approvals may name an ancestor only when the remaining diff contains release records alone (evidence files, perf.md, this criteria page and the Jonas checklist). This avoids asking a commit to contain its own SHA; any product, test or tool change invalidates the report/approval.

The command attempts every gate sequentially, including the local unsigned
`task release:build`, and prints **one verdict** after all seventeen rows.
Each command has a 30-minute default timeout (`CHECK_TIMEOUT` may shorten a diagnostic run; a timeout fails its criterion). Exit 0 means only **ready for Jonas's
decision**; exit 1 lists failing criteria. It never signs, tags, uploads or
publishes. A failed build is criterion (9), not a reason to hide later gates.
It runs `release:repro`, which writes its own D24 evidence; retain that output
for the release candidate. Generation drift is reported, never committed by
the checker. It may download pinned build tools and needs the normal release
prerequisites (Go 1.27.4, Node 26, pnpm 12.21.0, Task v3, Docker, Syft, and `dpkg-deb` for criterion 14's scan of the `.deb` packages: `brew install dpkg` on macOS).

| # | Criterion and pass condition | Evidence / command | Current status |
|---|---|---|---|
| 1 | Every A/B parity item is claimed, claimed (combined), claimed, narrowed or not v1; every implementing task of a claimed item is **done**, never merely review (D26). | the parity coverage table (internal notes), parity baseline, task front matter; `tools/releasecheck` checks direct parity claims and tasks of the deciding specs. | Blocked: tasks still in review/draft; merging into integration/m5 alone does not satisfy D26. |
| 2 | Every threat/privacy row is mitigated or accepted residual; all eight walk-through files and complete ownership; no gap. New residuals require Jonas's acceptance or an evidenced fix disposition. Jonas accepts all residuals with **one** signature (`V1-RESIDUALS`: ADR-0045, the threat-model residuals, the S-16 §6 decisions and the T-L03 D28 waiver, ADR-0049); every residual is a listed item with evidence. | `go run ./tools/attackcheck`; walk-through status cells; checklist `V1-RESIDUALS` and its residual items (D13), including any newly marked “needs Jonas”. | Blocked: walk-through gaps T-L02/T-L07 open; `V1-RESIDUALS` unsigned. |
| 3 | Complete S-01–S-16 attack/fuzz/static inventory, no skipped target, valid S-16 helper exemptions. | `go run ./tools/attackcheck`; `docs/security/s-rules.md`; long-run evidence is recorded separately by TASK-0149. | Static inventory available; current report is authoritative. |
| 4 | Absolute performance smoke passed for HEAD (ADR-0049, amending ADR-0033): one `halvod-default` run with 40 bots on the release test host, D70 load validity, memory limits equal to L, zero OOM kills, MSPT p99 ≤ 50 ms. The Wings head-to-head is v1.x work, not a gate; the missed M3 gate needs no sign-off. | `docs/release/perf.md` generated record (measured commit, variant, bots, D70, memory, OOM kills, MSPT p99); `release:check` re-derives the verdict from the values. | Blocked: never run; the harness has no absolute-smoke profile yet. |
| 5 | Full CI green for the candidate SHA: every AC's matching test classes ran and passed; no missing/unknown AC, no manual AC awaiting Jonas, even if accheck's gap inventory permits it in lint. The process-meta ACs SPEC-0015 AC-08/09/10/12 and the AC-39 harness validation are no release gates (ADR-0049); each remaining manual AC is signed once (Name/Date) in the generated checklist table. | `go run ./tools/accheck -results "$RESULTS" -commit HEAD -v`; checklist manual-AC table. | Blocked: no candidate CI bundle; three manual ACs unsigned. |
| 6 | A clean fresh install from the UI command with no manual repair passes, with its times and measurement conditions (hardware, storage, link speed, mirror) recorded. 120 s to a usable panel and 300 s to a reachable Paper server are published **targets** (ADR-0049; supersedes the binding budgets of 2026-12-13): above a target prints a note; only a gross regression, more than twice a target (240 s / 600 s), blocks. | TASK-0119 `report.md` plus commit.txt, with the TASK-0201 panel usable / Paper reachable milestones and the measurement-conditions row. | Blocked: no candidate report. |
| 7 | Every **published** version in `test/upgrade/start-points.txt` upgrades or has an evidenced “reinstall required” disposition with data loss documented; old daemon refused until upgraded; candidate self-update (rc.1 → rc.2 path) and panel/daemon rollback pass. The pre-1.0 dev-build integration merges are no start points (ADR-0049): test-build users reinstall. Before the first published version a pre-release passes on the local candidate → candidate+1 run whose evidence records “no published start point”; a stable release needs a published start point. | `task test:upgrade`; `test/upgrade/start-points.txt`; candidate-bound upgrade evidence (`upgrade/*.md` and `.results.tsv`, internal notes). | Blocked: no run for the current start-point model; must run for the release candidate. |
| 8 | Operator guide covers every D7 topic and its references match the code. | `task docs:check`; manual SPEC-0015 AC-06 approval under (5). | Mechanical check available; Jonas's document review pending. |
| 9 | Jonas selected the candidate on main; no known release blocker (especially container → host); unsigned build succeeds; production public keys and main protection confirmed; release notes for the version are written; no published channel index has expired. Stable v1 additionally needs the RC result: rc.1 published as a public pre-release, the functional RC checks passed and a fixed 72 h soak with a log and error scan. | `task release:build VERSION=…`; checklist `BLOCKERS`, `MAIN-PROTECTION`, `RELEASE-KEYS`, and for stable `RC-RESULT` with evidence for every RC check; `docs/release/notes/<version>.md` (written from [TEMPLATE.md](notes/TEMPLATE.md): no template comment or placeholder left, not the template itself, at most 100 KiB, heading `# Halvo <version>`, a non-empty `## Security` section; `release.yml` refuses the tag without it and publishes it as the release body, TASK-0516); the signed `https://get.halvo.dev/channels/{stable,beta}.json` read by `release:check`: expired fails, expiry within 10 days prints a warning, nothing published yet prints a note. | Blocked: no candidate precondition approvals or RC result. |
| 10 | External review **and pentest against the attack corpus** completed with findings handled, or explicitly waived by Jonas for v1.0.0 with a dated v1.x plan (D9/D28; ADR-0049: waiver accepted as the v1 path). | the external-review package (internal notes); checklist `EXTERNAL-REVIEW` with the waiver, its plan and date. | Awaiting Jonas's signed waiver and plan date. |
| 11 | All 71 parity D/E bullets have their deciding spec and proving test, no gap, and a matching normalized CI test pass. | `docs/security/walkthrough/privacy-parity-bugs.md`; candidate `ac-results-JOB/*.tsv` proofs matched by Go package/test or JS file/declaration line. | Blocked: retained gaps and candidate test results missing. |
| 12 | Allowed license for every Go/npm module and pinned binary, including the bot closure. | `task license:audit` (includes `audit:bots`); `docs/licenses.md`. | Must pass for candidate; scanner/tool errors fail. |
| 13 | Vulnerability policy passes (reachable Go findings and high/critical production npm findings block; exceptions only under the gate's verified policy). | `task vuln`; `docs/release/vuln-policy.md`; checklist vulnerability section for Jonas. | No signed exceptions; must pass for candidate. |
| 14 | Checked SPDX SBOMs and byte-reproducible production build pass; no private key (PEM or minisign secret key) in any artifact of the unsigned build (TASK-0613). | `task release:sbom`; `task release:repro` (D24 evidence); the artifact secret scan of `dist/releases/<version>` (formats detected by content; gzip/bzip2 read to the end, tar and ZIP members at any depth, OCI image layers, `.deb` contents via `dpkg-deb`; fails closed on any format it cannot open, a read error or a missing `dpkg-deb`; the files in `halvod-sources_<version>.tar` are accepted without a look inside only as `packaging/image-halvod/source-packages.txt` pins them by name, size and SHA-256). | Older repro evidence exists; candidate run required. |
| 15 | WCAG 2.2 AA Axe, keyboard/dialog/focus and 320 CSS px checks pass for changed surfaces; no agent waiver. | `task a11y`, the whole browser suite of the web app; the job `a11y` of `ci.yml` also runs it on the candidate commit, and `ci-verdict` covers the job. | Candidate run required. |
| 16 | EN/DE catalogs, formal German address and SPEC-0013 D18 generator checks pass with no drift. | `task i18n:check`; `task gen:check`. | Candidate run required. |
| 17 | Every priority-h threat is mitigated by a test that passed in a wired **CI** job for this commit, or has status `accepted residual` and a threat-specific D28 waiver signed by Jonas. Ordinary manual approval, D24 runs and static inventories do not satisfy the CI proof requirement. The waiver is an item of the batched residual acceptance (`V1-RESIDUALS`, criterion 2), not a signature of its own. | `go run ./tools/attackcheck -release -results "$RESULTS"`; item `D28-T-L03` of `V1-RESIDUALS`. | Blocked: no candidate CI bundle and `V1-RESIDUALS` unsigned. |

### D28 waiver T-L03

`D28-T-L03` is an item of the batched residual acceptance (`V1-RESIDUALS`)
in the release checklist. Jonas confirms that solo-mode branch protection
cannot enforce a second review; his one `V1-RESIDUALS` signature (evidence,
`yes`, `Jonas`, a valid `YYYY-MM-DD` date) covers it.
[ADR-0045 §6](../decisions/0045-residual-risks-and-threat-narrowing-v1.md#6-t-l03-protection-of-main).

The main protection confirmation (`MAIN-PROTECTION`) follows the solo mode
of the [branch protection document](branch-protection.md): a PR, the required
status checks bound to GitHub Actions, signed commits, no force-push or
deletion, and enforcement for administrators. The read-only
`tools/release protection` check covers those settings. Linear history is a
practice, not a gate (Jonas, 2026-12-13), and the candidate's own full CI run
is criterion 5, not a separate protection item. This task changes no
repository settings or CI configuration.

Release profiles: the version decides which criteria bind. Only `X.Y.Z`,
`X.Y.Z-rc.N` and `X.Y.Z-beta.N` are accepted. An rc and a stable release
get every criterion above. A beta (`X.Y.Z-beta.N`) gets the
[beta profile](beta.md): every security criterion binds unchanged, and
unfinished parity work is reported as known gaps instead of failing
criterion 1, except a security-critical task in review or in progress.

Release sequence: `v1.0.0-beta.1` is the first public pre-release (TASK-0613).
Then `v1.0.0-rc.1`, published openly as a GitHub pre-release so real users
test it, and installed on a **fresh VPS**; the functional RC checks (install
from the UI command with times and conditions recorded, backup and restore,
rc.1 → rc.2 update, reboot, panel and daemon rollback) and a **fixed 72 h
soak with a log and error scan**; then `rc.2` and `v1.0.0` after Jonas's
decision. The checklist records each check's evidence and one `RC-RESULT`
sign-off. A green local report is no production go.

After v1, Renovate policy is weekly grouped patch/minor PRs, immediate
security updates and manual major upgrades; Renovate PRs may change
lockfiles. Apply the ADR-0039 cooldown to ordinary updates. This records
Jonas's policy; TASK-0160 does not edit Renovate/CI configuration.
