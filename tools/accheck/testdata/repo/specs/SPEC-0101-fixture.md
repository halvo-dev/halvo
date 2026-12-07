---
id: SPEC-0101
title: accheck fixture
---

## Decisions

**AC-99 (U)** outside the section does not count.

## Acceptance criteria

- **AC-01 (U)** a reference inside a Go test body.
- **AC-02 (U)** a reference directly above a Go test, in its doc comment.
- **AC-03 (U)** a blank line between the reference and the test.
- **AC-04 (I)** a skipped test.
- **AC-05 (I)** a failed test.
- **AC-06 (I)** a package no CI job runs.
- **AC-07 (W)** a Go test, the wrong class for W.
- **AC-08 (U)** only in a helper and in TestMain.
- **AC-09 (U)** only in a file that is not a test file.
- **AC-10 (U)** only informal mentions.
- **AC-11 (U+I, `halvo_root`)** one test in the go job and in a root job.
- **AC-12 (C+M)** a contract test and a manual entry.
- **AC-13 (E, online)** passes only in the deterministic e2e job.
- **AC-14 (E)** a Playwright test that passed.
- **AC-15 (E)** a pending (fixme) Playwright test.
- **AC-16 (W)** a Vitest test in a .tsx file.
- **AC-17 (W+E)** one Vitest and one Playwright test.
- **AC-18 (S)** a bats test.
- **AC-19 (P)** a D24 perf-smoke evidence file of HEAD.
- **AC-20 (B)** only an evidence file of another commit.
- **AC-21 (M)** a manual entry Jonas has not approved.
- **AC-22 (D)** a manual entry with its document, approved.
- **AC-23 (I root, ≥ 4 CPUs)** a root job.
- **AC-24 (I, TASK-0032)** the dbhost job.
- **AC-25 (I, systemd container)** passes only in the go job.
- **AC-26 (E)** a node:test harness test in an e2e job.

**Contracts (TASK-0000)** — **AC-27 (C)** the paragraph form of SPEC-0009. **AC-28 (W)** a second token in the same paragraph, referenced only in a mock spec no CI job runs.

- **AC-30a (U)** a suffix letter, referenced inside a subtest.

## Open questions

**AC-98 (U)** after the section does not count.
