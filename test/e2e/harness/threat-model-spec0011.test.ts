// SPEC-0011 wiring (TASK-0110): the e2e:transfers task and its CI job, the
// transfer switch only in that suite, the fuzz targets of D43 in `task
// attack`, and one docker:dind digest everywhere it is named.
//
// The threat-row byte and hash pins that lived here were removed by
// TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat model and
// the walk-through structurally.

import { assertE2ERunners } from "./ci-test-plan.ts";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { locatedTargets, packagedTargets, taskSection } from "./attack-wiring.ts";
import { DIND_IMAGE } from "./node.ts";
import { TRANSFERS_ENV, transfersFromEnv } from "./node2.ts";
import { REPO_ROOT } from "./run-state.ts";
import { internalFile } from "./internal-notes.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const SPEC = internalFile("specs/SPEC-0011-transfers-mounts.md");

/** The Go packages (repo-relative) whose tests define `func <target>(`. */
function definingPackages(target: string): string[] {
  const out = execFileSync(
    "grep",
    ["-rlE", "--include=*_test.go", `^func ${target}\\(`, "internal", "tools"],
    { cwd: REPO_ROOT, encoding: "utf8" },
  ).trim();
  return out === "" ? [] : [...new Set(out.split("\n").map((f) => f.replace(/\/[^/]+$/, "")))];
}

/** The body of one top-level key (task or CI job): from its line to the next sibling. */
function section(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("SPEC-0011 wiring (AC-08, D43)", { skip: SPEC.skip }, () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");

  it("runs the transfer flow only in e2e:transfers, on the backup fixture, in its own CI job", () => {
    for (const name of [
      "e2e",
      "e2e:tier",
      "e2e:eggs",
      "e2e:backups",
      "e2e:sched-db",
      "e2e:activity",
      "e2e:auth",
      "e2e:admin",
    ]) {
      assert.doesNotMatch(section(tasks, name), new RegExp(TRANSFERS_ENV), name);
    }
    const body = section(tasks, "e2e:transfers");
    assert.match(body, new RegExp(`${TRANSFERS_ENV}: "1"`));
    assert.match(body, /HALVO_E2E_BACKUP_FIXTURE: "1"/);
    assert.doesNotMatch(
      body,
      /HALVO_E2E_ONLY_BACKUPS|HALVO_E2E_SCHED_DB|HALVO_E2E_ACTIVITY|HALVO_E2E_AUTH|HALVO_E2E_ADMIN/,
    );
    assertE2ERunners("e2e:transfers");
    assert.match(section(ci, "e2e-transfers"), /- run: task e2e:transfers\n/);
    assert.match(section(ci, "e2e-transfers"), /^ {6}- name: .*\n {8}timeout-minutes: \d+\n {8}run: bash tools\/ci\/install-chromium\.sh\n {6}- /m);
    assert.doesNotMatch(ci, new RegExp(TRANSFERS_ENV));
  });

  it("the suite switch is exactly HALVO_E2E_TRANSFERS=1", () => {
    assert.equal(transfersFromEnv({}), false);
    assert.equal(transfersFromEnv({ [TRANSFERS_ENV]: "true" }), false);
    assert.equal(transfersFromEnv({ [TRANSFERS_ENV]: "1" }), true);
  });

  it("task attack fuzzes the D43 targets once, located in their owners' packages", () => {
    const attack = taskSection(tasks, "attack");
    const located = locatedTargets(attack);
    for (const [target, pkg] of [
      ["FuzzStreamTrailer", "internal/daemon/archive"],
      ["FuzzPinnedPeer", "internal/shared/safehttp"],
      ["FuzzSectionHeader", "internal/daemon/transfer"],
    ] as const) {
      assert.equal(located.filter((t) => t === target).length, 1, `${target} once in FUZZ_LOCATED`);
      assert.ok(!packagedTargets(attack).includes(target), `${target} not also in FUZZ_PACKAGED`);
      assert.deepEqual(definingPackages(target), [pkg], target);
    }
  });

  it("one docker:dind digest in the harness, the node image and docs/licenses.md", () => {
    const digest = /^docker@(sha256:[0-9a-f]{64})$/.exec(DIND_IMAGE)?.[1];
    assert.ok(digest, "DIND_IMAGE is docker pinned by digest");
    assert.match(read("test/e2e/node/dind.Dockerfile"), new RegExp(`^FROM docker@${digest}$`, "m"));
    assert.ok(read("docs/licenses.md").includes(`\`${digest}\``), "licenses.md names the digest");
  });

  it("the transfer flow skips and fixmes nothing", () => {
    const flow = read("test/e2e/specs/transfers-flow.spec.ts");
    assert.doesNotMatch(flow, /test\.(?:skip|fixme)\(/);
    assert.doesNotMatch(flow, /pendingUntil\(/);
  });
});
