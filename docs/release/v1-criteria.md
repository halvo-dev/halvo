# v1 release criteria

SPEC-0015 D1, D14, D20, D23 and D28 define the seventeen gates below.
**Current status (2026-11-28): blocked. No release approval is claimed.**
Only Jonas selects a candidate commit on `main`, accepts residuals and gives
the final go (ADR-0024). The one sign-off document is
Jonas's release checklist (maintainer notes, not in the public repository); this page references
its rows instead of duplicating approvals. Never fill an approval for Jonas.

Run from a clean, committed candidate checkout, under the shared heavy-test
lock on the Mac, or the documented isolated runner lock:

```sh
task release:check RELEASE_VERSION=1.0.0-rc.1 \
  RESULTS=/absolute/path/to/candidate-ci-artifacts \
  FRESH_VM=/absolute/path/to/fresh-vm/artifacts/report.md
```

`RESULTS/commit.txt` and the fresh-VM report's sibling `commit.txt` must
contain the full candidate SHA. Download CI artifacts from that SHA into
`RESULTS/ac-results-JOB[--LEG]/`; use `accheck run`'s normalized TSV artifacts
for D/E proof matching. Keep the unmodified original reports and logs with
them. `release:check` reads the fresh-VM report; it never boots another VM. The report must contain the TASK-0201 milestone rows `| ↳ panel usable | DURATION | … |` and `| ↳ Paper reachable | DURATION | … |` (Go duration syntax); installed/running alone do not prove usable/reachable.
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
prerequisites (Go 1.27.4, Node 26, pnpm 12.21.0, Task v3, Docker, Syft).

| # | Criterion and pass condition | Evidence / command | Current status |
|---|---|---|---|
| 1 | Every A/B parity item is claimed, claimed (combined), claimed, narrowed or not v1; every implementing task of a claimed item is **done**, never merely review (D26). | the parity coverage table (internal notes), parity baseline, task front matter; `tools/releasecheck` checks direct parity claims and tasks of the deciding specs. | Blocked: tasks still in review/draft; merging into integration/m5 alone does not satisfy D26. |
| 2 | Every threat/privacy row is mitigated or accepted residual; all eight walk-through files and complete ownership; no gap. New residuals require Jonas's acceptance or an evidenced fix disposition. | `go run ./tools/attackcheck`; walk-through status cells; checklist residual rows (D13), including any newly marked “needs Jonas”. | Blocked: TASK-0164 retains gaps; residual signatures empty. |
| 3 | Complete S-01–S-16 attack/fuzz/static inventory, no skipped target, valid S-16 helper exemptions. | `go run ./tools/attackcheck`; `docs/security/s-rules.md`; long-run evidence is recorded separately by TASK-0149. | Static inventory available; current report is authoritative. |
| 4 | Dedicated-machine ADR-0033 gate passed for HEAD, not a smoke run; Jonas records that the passing release run also stands in for the missed M3 gate (D17). | `task perf:gate DEDICATED=true` by Jonas/operator, `docs/release/perf.md` measured commit and D32 verdict; checklist `M3-GATE`. | Blocked: binding gate never run; M3 note unsigned. |
| 5 | Every AC's matching test classes ran and passed; no missing/unknown AC, no row awaiting Jonas, even if accheck's gap inventory permits it in lint. | `go run ./tools/accheck -results "$RESULTS" -commit HEAD -v`; checklist manual-AC table. | Blocked: no candidate CI bundle or Jonas approvals. |
| 6 | Fresh-VM run passes; panel **usable within 2 minutes**, first Paper server reachable within **5 minutes** of the UI installation command. | TASK-0119 `report.md` plus commit.txt; TASK-0201 supplies the stronger usable/reachable timing evidence. | Blocked: old 10-minute report does not prove these budgets; TASK-0201 remains required. |
| 7 | Every start point upgrades or has an evidenced “reinstall required” disposition with data loss documented; old daemon refused until upgraded; real candidate self-update and panel/daemon rollback pass. | `task test:upgrade`; `test/upgrade/start-points.txt`; candidate-bound upgrade evidence (`upgrade/*.md` and `.results.tsv`, internal notes). | Historical passing run exists; must be rerun for the release candidate. |
| 8 | Operator guide covers every D7 topic and its references match the code. | `task docs:check`; manual SPEC-0015 AC-06 approval under (5). | Mechanical check available; Jonas's document review pending. |
| 9 | Jonas selected the candidate on main; no known release blocker (especially container → host); unsigned build succeeds; production public keys and main protection confirmed; release notes for the version are written; no published channel index has expired. Stable v1 additionally needs the completed RC soak. | `task release:build VERSION=…`; checklist `BLOCKERS`, `MAIN-PROTECTION`, `RELEASE-KEYS`, and for stable `RC-SOAK`; `docs/release/notes/<version>.md` (written from [TEMPLATE.md](notes/TEMPLATE.md): no template comment or placeholder left, not the template itself, at most 100 KiB, heading `# Halvo <version>`, a non-empty `## Security` section; `release.yml` refuses the tag without it and publishes it as the release body, TASK-0516); the signed `https://get.halvo.dev/channels/{stable,beta}.json` read by `release:check`: expired fails, expiry within 10 days prints a warning, nothing published yet prints a note. | Blocked: no candidate precondition approvals or RC soak. |
| 10 | External review **and pentest against the attack corpus** completed with findings handled, or explicitly waived by Jonas (D9/D28). | the external-review package (internal notes); checklist `EXTERNAL-REVIEW` with report or explicit waiver evidence. | Awaiting Jonas's review/budget/waiver decision. |
| 11 | All 71 parity D/E bullets have their deciding spec and proving test, no gap, and a matching normalized CI test pass. | `docs/security/walkthrough/privacy-parity-bugs.md`; candidate `ac-results-JOB/*.tsv` proofs matched by Go package/test or JS file/declaration line. | Blocked: retained gaps and candidate test results missing. |
| 12 | Allowed license for every Go/npm module and pinned binary, including the bot closure. | `task license:audit` (includes `audit:bots`); `docs/licenses.md`. | Must pass for candidate; scanner/tool errors fail. |
| 13 | Vulnerability policy passes (reachable Go findings and high/critical production npm findings block; exceptions only under the gate's verified policy). | `task vuln`; `docs/release/vuln-policy.md`; checklist vulnerability section for Jonas. | No signed exceptions; must pass for candidate. |
| 14 | Checked SPDX SBOMs and byte-reproducible production build pass. | `task release:sbom`; `task release:repro` (D24 evidence). | Older repro evidence exists; candidate run required. |
| 15 | WCAG 2.2 AA Axe, keyboard/dialog/focus and 320 CSS px checks pass for changed surfaces; no agent waiver. | `task a11y`. | Candidate run required. |
| 16 | EN/DE catalogs, formal German address and SPEC-0013 D18 generator checks pass with no drift. | `task i18n:check`; `task gen:check`. | Candidate run required. |
| 17 | Every priority-h threat is mitigated by a test that passed in a wired **CI** job for this commit, or has status `accepted residual` and a threat-specific D28 waiver signed by Jonas. Ordinary manual approval, D24 runs and static inventories do not satisfy the CI proof requirement. | `go run ./tools/attackcheck -release -results "$RESULTS"` and the D28 waiver sign-off in Jonas's release checklist. | Blocked: no candidate CI bundle and T-L03 waiver pending. |

### Open D28 waiver

- [ ] `T-L03` — `D28-T-L03` in the release checklist's D13 residual
  acceptance table. Jonas confirms that solo-mode branch protection cannot
  enforce a second review. The checklist uses the existing six columns
  and requires evidence, `yes`, `Jonas` and a valid `YYYY-MM-DD` date.
  [ADR-0045 §6](../decisions/0045-residual-risks-and-threat-narrowing-v1.md#6-t-l03-protection-of-main).

The main protection confirmation requires a PR, Jonas's review of S-16
paths as a process rule in solo mode, **all CI jobs green**, linear history,
no force-push, and enforcement
for administrators. Follow the existing branch protection document as well
(stale approvals, signed commits, deletion/bypass restrictions). The read-only
`tools/release protection` check currently checks only the named core status
checks and does not prove all CI jobs or linear history; Jonas must inspect
those extra settings and the candidate run. This task changes no repository
settings or CI configuration.

Release sequence: `v1.0.0-rc.1` first, then several days on a **fresh VPS
provided by Jonas**, then `rc.2` and the completed upgrade/rollback exercise,
then `v1.0.0` after Jonas's decision. The checklist records the test plan,
dates, logs and yes/no decisions. A green local report is no production go.

After v1, Renovate policy is weekly grouped patch/minor PRs, immediate
security updates and manual major upgrades; Renovate PRs may change
lockfiles. Apply the ADR-0039 cooldown to ordinary updates. This records
Jonas's policy; TASK-0160 does not edit Renovate/CI configuration.
