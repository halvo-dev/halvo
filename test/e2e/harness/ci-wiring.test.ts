// SPEC-0005 AC-40 (TASK-0046) and SPEC-0004 D84: the gates are wired, read
// from Taskfile.yml and the CI workflow as text (node --test, no stack).
//
// - `task test:daemon-root` passes HALVO_EXPECT_USERLAND_PROXY through sudo
//   (sudo drops the caller's environment, D56).
// - CI runs the root suite once with dockerd's userland proxy on and once
//   off, with the expectation set to match.
// - `task attack` fuzzes the SPEC-0005 targets (D71).
// - The bot license audit is a task and a CI job (SPEC-0004 D84).

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { locatedTargets } from "./attack-wiring.ts";
import { fullPlan } from "./ci-plan.ts";
import { assertTaggedSuite, invocation, taskCommands } from "./ci-test-plan.ts";
import { REPO_ROOT } from "./run-state.ts";

const taskfile = readFileSync(join(REPO_ROOT, "Taskfile.yml"), "utf8");
const ci = readFileSync(join(REPO_ROOT, ".github", "workflows", "ci.yml"), "utf8");

/** The body of one top-level task: from its key to the next task key. */
function task(name: string): string {
  const all = taskfile.split("\n");
  const start = all.findIndex((l) => l === `  ${name}:`);
  assert.notEqual(start, -1, `task ${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

/** The body of one CI job. */
function job(name: string): string {
  const all = ci.split("\n");
  const start = all.findIndex((l) => l === `  ${name}:`);
  assert.notEqual(start, -1, `CI job ${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("CI and task wiring (SPEC-0005 AC-40, SPEC-0004 D84)", () => {
  it("test:daemon-root passes HALVO_EXPECT_USERLAND_PROXY through sudo", () => {
    const commands = taskCommands("test:daemon-root");
    const index = assertTaggedSuite(commands, "./internal/daemon/...", "halvo_root", true);
    assert.equal(invocation(commands[index] ?? "").env.HALVO_EXPECT_USERLAND_PROXY, "${HALVO_EXPECT_USERLAND_PROXY:-}");
  });

  it("CI runs the root suite with the userland proxy on and off, expectation matching", () => {
    const body = job("daemon-root");
    // TASK-0349: the planner supplies the legs; its full matrix is what a
    // non-draft run uses (harness/ci-plan.ts).
    assert.match(body, /include: \$\{\{ fromJSON\(needs\.changes\.outputs\.root_matrix\) \}\}/);
    const legs = (fullPlan("root_matrix") as Array<{ userns: string; userland_proxy: string }>).map(
      (l) => [l.userns, l.userland_proxy],
    );
    assert.deepEqual(legs.map((l) => l[1]).sort(), ["off", "on"], "one leg per proxy setting");
    assert.deepEqual(
      legs.map((l) => l[0]).sort(),
      ["off", "on"],
      "userns-remap stays off and on (SPEC-0004 AC-45)",
    );
    assert.match(body, /docker-userland-proxy\.sh "\$USERLAND_PROXY"/);
    assert.match(body, /USERLAND_PROXY: \$\{\{ matrix\.userland_proxy \}\}/);
    assert.match(
      body,
      /HALVO_EXPECT_USERLAND_PROXY: \$\{\{ matrix\.userland_proxy \}\}\n\s+run: task test:daemon-root/,
    );
  });

  it("task attack fuzzes the SPEC-0005 targets", () => {
    // TASK-0182: the located targets are the FUZZ_LOCATED list (harness/attack-wiring.ts).
    const located = locatedTargets(task("attack"));
    for (const target of ["FuzzSubuserPermissions", "FuzzAllocationInput", "FuzzPurgeCursor"]) {
      assert.ok(located.includes(target), `${target} in FUZZ_LOCATED`);
    }
  });

  it("the bot license audit is a task and a CI job", () => {
    const body = task("audit:bots");
    assert.match(body, /node tools\/gen\/check-bots\.mjs/);
    assert.match(body, /node --test tools\/gen\/bot-license-policy\.test\.mjs/);
    assert.match(job("bot-licenses"), /run: task audit:bots/);
  });
});
