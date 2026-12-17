# ADR-0049: Simplified v1 release gates (2026-12-16)

- **Status:** accepted (Jonas, 2026-12-17)
- **Date:** 2026-12-16
- **Decided by:** Jonas accepted report D's SIMPLIFY/DEFER/DROP set as recommended on 2026-12-16 (v1 audit, decision 12); this record was drafted by TASK-0518 and awaits his acceptance.
- **Amends:** ADR-0033 (the Wings benchmark is no longer a release gate), SPEC-0015 D16/D29(2) (upgrade start points), D17 (M3 note), D23 (sign-off model) and the RC plan of 2026-11-28. **Keeps:** every security gate, ADR-0024 (signing), ADR-0027 (isolation), ADR-0045 (residual decisions).

## Context

Most v1 release gates were set by the coordinator during the autonomous run of 2026-11-23 (SPEC-0015 § Decisions). The v1 audit's report D checked all 32 gate rows against what comparable projects do before a 1.0 (Pelican, Coolify, k3s, Nextcloud, Forgejo, Caddy, Kubernetes, OpenSSF, SLSA). None of them gates a 1.0 on a benchmark against a competitor, on a paid pentest or on per-criterion human sign-offs. They gate on green CI for the tagged commit, a public RC phase, signed artifacts and a known-blocker triage.

Three gates had also lost their premise. The head-to-head perf gate needs "a dedicated test machine (not shared cloud vCPUs)" (ADR-0033), but on 2026-12-13 Jonas accepted the test VPS, where a 5 % / 1 ms tolerance is below the expected noise. The 14 upgrade start points in `test/upgrade/start-points.txt` are private `integration/*` merge commits that are absent after the public split, so the upgrade gate fails even in the private repository (audit RB-3). The Mac heavy-test lock existed because of the 2,000 Actions minutes of the private plan; the public repository has free hosted runners.

## Decision

1. **Performance (C4, C4a, C4b, C4c).** The release bar is an absolute smoke on the candidate: one `halvod-default` run with 40 bots on the release test host, D70 load validity, Docker memory limits equal to L, zero OOM kills and MSPT p99 ≤ 50 ms (one tick at 20 TPS). `release:check` criterion 4 re-derives the verdict from the recorded values in `docs/release/perf.md`. The Wings head-to-head of ADR-0033 moves to v1.x: it runs once on rented bare metal before any public "as fast as Wings" claim. The M3-GATE sign-off and the "dedicated machine" wording are dropped. SPEC-0004 AC-39 (harness validation) is deferred to v1.x with the head-to-head.
2. **Process-meta ACs (C5).** SPEC-0015 AC-08 (external-review package), AC-09 (criteria document), AC-10 (re-check review) and AC-12 (comment retrofit) are no release gates; they move to the spec's superseded criteria. Full CI green for the candidate SHA with complete accheck coverage stays the gate. The remaining manual ACs (SPEC-0004 AC-03, SPEC-0015 AC-03 and AC-06) are signed once each in the generated table; their separate yes/no companion rows are dropped.
3. **Install budget (C6).** The gate is a clean install from the UI command without manual repair, with the times and the measurement conditions (hardware, storage, link speed, mirror) recorded. 120 s to a usable panel and 300 s to a reachable Paper server are published targets. Only a gross regression, more than twice a target (240 s / 600 s), blocks. This supersedes Jonas's 2026-12-13 decision that both budgets were binding.
4. **Upgrade (C7).** Start points are published versions only. The gate keeps the rc.1 → rc.2 path, the panel and daemon rollback and "old daemon refused". The pre-1.0 dev-build integration merges are dropped; test-build users reinstall. Before the first published version (`v1.0.0-beta.1`, TASK-0613) the start-point list is empty: the gate records "no published start point" and runs the upgrade path between two locally built candidates (the test-key candidate → candidate+1 self-update and the broken-release rollback). A pre-release may pass that way; a stable release needs at least one published start point.
5. **RC (C9e).** rc.1 is published openly as a GitHub pre-release. The functional RC checks stay (install, backup and restore, rc.1 → rc.2 update, reboot, panel and daemon rollback). The soak is a fixed 72 h with a log and error scan instead of "several days".
6. **External review (C10).** The external review and pentest are deferred: Jonas waives them for v1.0.0 with a dated v1.x plan (for example a focused review of S-16 and the update chain, or OSTIF/NLnet funding). The `EXTERNAL-REVIEW` sign-off stays and records the waiver and the plan date.
7. **Sign-off model (P8, C17).** Jonas's release checklist shrinks from about 46 decisions to 8 sign-offs plus the three manual ACs: one batched `V1-RESIDUALS` (ADR-0045, the threat-model residuals, the S-16 §6 decisions and the T-L03 D28 waiver as a list of items), `EXTERNAL-REVIEW`, `BLOCKERS`, `MAIN-PROTECTION`, `RELEASE-KEYS`, the vulnerability exception GO-2026-7043, one `RC-RESULT` for a stable release and `FINAL-GO`. Every batched item is listed with evidence; `release:check` fails when a floor item or a walk-through residual newly marked "needs Jonas" is missing. Criterion 17 stays an automated `attackcheck -release` line.
8. **Stale process text (P1, P7, P9).** The Mac heavy-test lock as the place for release evidence, the per-PR CODEOWNERS review by Jonas and the "all CI jobs green, linear history" wording of the main-protection confirmation are dropped. Solo-mode main protection (2026-12-07, 2026-12-13) is unchanged.

### Unchanged

Report D's KEEP rows stay as they are: C1 parity and done tasks, C2 no walk-through gap, C3 S-01–S-16 inventory, C8 operator guide (`docs:check`), C9a no known blocker and no container-to-host path, C9b unsigned build, C9c release keys and backup recovery, C9d solo-mode main protection, C11 parity D/E proofs, C12 license audit, C13 vulnerability policy, C14 SBOM and byte-reproducible build, C15 accessibility, C16 internationalization, P2 candidate SHA binding, P3 ADR-0024 signing, P4 installer signatures, P5 get.halvo.dev, P6 signed vulnerability exceptions. No security gate is loosened: a walk-through gap or a known container-to-host path still blocks, and a signature still cannot close either.

## Rejected alternatives

- **Keep the head-to-head on the VPS:** a pass or fail would mostly measure the VM's noise, at about 20 h of VPS time per attempt.
- **Recreate the dev-build start points in the public history:** it would test upgrades no v1 user takes; SemVer gives pre-1.0 builds no compatibility promise.
- **Wait for the first published version before running the upgrade gate:** the self-update and rollback path would go untested until beta.1; running it between local candidates keeps that coverage.
- **Drop the per-AC Name/Date rows too:** `accheck` reports an unsigned manual AC as awaiting Jonas; changing that is a tooling decision outside this record.

## Consequences

- `docs/release/v1-criteria.md`, `docs/release/perf.md`, `tools/releasecheck`, `test/upgrade` and the release checklist follow this record (TASK-0518).
- The perf harness needs a profile that runs the absolute smoke and writes the record criterion 4 reads; until then criterion 4 stays NOT RUN. ADR-0033 keeps its decision for the v1.x comparison.
- The release step adds each published version to `test/upgrade/start-points.txt` with the commit of its tag.
- Running repro, upgrade and the AC bundle as a `workflow_dispatch` on hosted runners needs CI configuration in a separate task; the upgrade gate keeps its VM lock until then.
