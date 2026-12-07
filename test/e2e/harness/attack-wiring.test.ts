import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import {
  assertShortFuzzBudgets,
  assertStrictAttackRunner,
  taskSection,
} from "./attack-wiring.ts";
import { REPO_ROOT } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const attack = taskSection(read("Taskfile.yml"), "attack");

describe("strict attack runner regression guards (TASK-0194)", () => {
  it("accepts the shipped shared runner and its short-run budget", () => {
    assertStrictAttackRunner(attack);
    assertShortFuzzBudgets();
  });

  it("rejects a task command that hides a runner failure", () => {
    assert.throws(() =>
      assertStrictAttackRunner(
        attack.replace(
          "-jobs {{.ATTACK_JOBS}}",
          "-jobs {{.ATTACK_JOBS}} || true",
        ),
      ),
    );
  });

  it("rejects an additional unbounded fuzz invocation with a different target format", () => {
    assert.throws(() =>
      assertShortFuzzBudgets((path) => {
        const source = read(path);
        return path === "tools/attackcheck/run.go"
          ? `${source}\nfunc extraFuzz() { _ = run(context.Background(), ".", io.Discard, "go", "tool", "test2json", "extra.test", "-test.fuzz=FuzzOther", "-test.fuzztime=0") }\n`
          : source;
      }),
    );
  });

  for (const [name, path, before, after] of [
    [
      "missing or ambiguous package",
      "targets.go",
      "len(matches) != 1",
      "len(matches) > 1",
    ],
    [
      "unlisted executable target",
      "targets.go",
      "if !cache[t.Package][t.Name]",
      "if false",
    ],
    ["duplicate target", "targets.go", "if i > 0 && t == ts[i-1]", "if false"],
    [
      "validation before execution",
      "main.go",
      "err = validateTargets(ctx, abs, targets, goListing)",
      "err = nil",
    ],
  ]) {
    it(`rejects removal of the ${name} check`, () => {
      const file = `tools/attackcheck/${path}`;
      assert.ok(read(file).includes(before));
      assert.throws(() =>
        assertStrictAttackRunner(attack, (p) =>
          p === file ? read(p).replace(before, after) : read(p),
        ),
      );
    });
  }

  for (const [name, path, before, after] of [
    ["short-run time", "main.go", "5*time.Second", "10*time.Minute"],
    [
      "fuzz budget forwarding",
      "run.go",
      '"-test.fuzztime="+budget.String()',
      '"-test.fuzztime=0"',
    ],
    [
      "minimization time",
      "run.go",
      '"-test.fuzzminimizetime=2s"',
      '"-test.fuzzminimizetime=0"',
    ],
    ["worker count", "run.go", '"-test.parallel=2"', '"-test.parallel=16"'],
    [
      "process deadline",
      "run.go",
      '"-test.timeout="+(budget+5*time.Minute).String()',
      '"-test.timeout=0"',
    ],
  ]) {
    it(`rejects an unbounded or changed ${name}`, () => {
      const file = `tools/attackcheck/${path}`;
      assert.ok(read(file).includes(before));
      assert.throws(() =>
        assertShortFuzzBudgets((p) =>
          p === file ? read(p).replace(before, after) : read(p),
        ),
      );
    });
  }
});
