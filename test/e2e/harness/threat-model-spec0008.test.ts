// SPEC-0008 wiring (TASK-0075): the CI and task wiring of SPEC-0008
// (node --test, no stack). The threat-row byte pins that lived here were
// removed by TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat
// model and the walk-through structurally.

import { assertE2ERunners } from "./ci-test-plan.ts";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { assertStrictAttackRunner, locatedTargets } from "./attack-wiring.ts";
import { REPO_ROOT } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");

/** The body of one top-level key (task or CI job): from its line to the next sibling. */
function section(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("SPEC-0008 wiring (AC-15, AC-16)", () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");

  it("task attack fuzzes the SPEC-0008 targets, each located by its one defining package", () => {
    const attack = section(tasks, "attack");
    // TASK-0182: the located targets are the FUZZ_LOCATED list (harness/attack-wiring.ts).
    const located = locatedTargets(attack);
    for (const target of [
      "FuzzWebhookTemplate",
      "FuzzWebhookRender",
      "FuzzActivityBatch",
      "FuzzActivityAck",
      "FuzzSFTPAggregate",
    ]) {
      assert.ok(located.includes(target), target);
    }
    assertStrictAttackRunner(attack);
  });

  it("runs the SPEC-0008 flows only in e2e:activity, on halvo serve, in its own CI job", () => {
    for (const name of ["e2e", "e2e:tier", "e2e:eggs", "e2e:backups", "e2e:sched-db"]) {
      assert.doesNotMatch(section(tasks, name), /HALVO_E2E_ACTIVITY/, name);
    }
    const body = section(tasks, "e2e:activity");
    assert.match(body, /HALVO_E2E_ACTIVITY: "1"/);
    assert.doesNotMatch(body, /HALVO_E2E_BACKUP_FIXTURE|HALVO_E2E_SCHED_DB/);
    assertE2ERunners("e2e:activity");
    assert.match(section(ci, "e2e-activity"), /- run: task e2e:activity\n/);
  });

  it("the sink and the receiver use node built-ins only (no new package)", () => {
    for (const file of ["smtpsink.ts", "webhookreceiver.ts"]) {
      const imports = [
        ...read(`test/e2e/harness/${file}`).matchAll(/^import .* from "([^"]+)";$/gm),
      ].map((m) => m[1] as string);
      assert.deepEqual(
        imports.filter((i) => !i.startsWith("node:") && !i.startsWith("./")),
        [],
        file,
      );
    }
  });
});
