// The fuzz wiring of `task attack` as the harness's wiring tests read it
// (ci-wiring, threat-model-spec0008, threat-model-spec0009).
//
// Since TASK-0182 the attack task lists its targets in two variables and
// runs every one from one instrumented test binary per package:
// FUZZ_PACKAGED (`<package> <target>`; a missing package fails the build, a
// target the binary does not list fails the run) and FUZZ_LOCATED (each
// target located by its one defining package; none or several fail).
// TASK-0149 (794c2b24) moved validation and the shared budget to attackcheck.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { REPO_ROOT } from "./run-state.ts";

/** The body of one top-level key of Taskfile.yml: from its line to the next sibling. */
export function taskSection(taskfile: string, name: string): string {
  const all = taskfile.split("\n");
  const start = all.indexOf(`  ${name}:`);
  if (start === -1) throw new Error(`${name} is not a task`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

/** The items of a list variable under the attack task's `vars:`, comments skipped. */
export function attackList(attack: string, name: string): string[] {
  const lines = attack.split("\n");
  const start = lines.indexOf(`      ${name}:`);
  if (start === -1) return [];
  const items: string[] = [];
  for (const line of lines.slice(start + 1)) {
    if (/^ {8}#/.test(line)) continue;
    const m = /^ {8}- (.+)$/.exec(line);
    if (m === null) break;
    items.push((m[1] as string).trim());
  }
  return items;
}

/** The targets of FUZZ_LOCATED (each located by its one defining package). */
export const locatedTargets = (attack: string): string[] => attackList(attack, "FUZZ_LOCATED");

/** The targets of FUZZ_PACKAGED (`<package> <target>` items). */
export const packagedTargets = (attack: string): string[] =>
  attackList(attack, "FUZZ_PACKAGED").map((item) => item.split(/\s+/)[1] as string);

type ReadSource = (path: string) => string;
const readSource: ReadSource = (path) =>
  readFileSync(join(REPO_ROOT, path), "utf8");

/** TASK-0149 (794c2b24): strict validation moved from shell to attackcheck. */
export function assertStrictAttackRunner(
  attack: string,
  read: ReadSource = readSource,
): void {
  const commands = attack.split("    cmds:\n")[1]?.trim();
  assert.equal(
    commands,
    "- go run ./tools/attackcheck short -jobs {{.ATTACK_JOBS}}",
  );
  const targets = read("tools/attackcheck/targets.go");
  assert.match(
    targets,
    /if len\(matches\) != 1[^\n]*\{\s+return nil, fmt\.Errorf\("%s: expected one defining package/,
  );
  assert.match(
    targets,
    /if !cache\[t\.Package\]\[t\.Name\] \{\s+return fmt\.Errorf\("%s %s: go test -list does not list target/,
  );
  assert.match(
    targets,
    /if i > 0 && t == ts\[i-1\] \{\s+return nil, fmt\.Errorf\("duplicate fuzz target/,
  );
  const main = read("tools/attackcheck/main.go");
  assert.match(
    main,
    /targets, err := loadTargets\(abs\)\s+if err == nil \{\s+err = validateTargets\(ctx, abs, targets, goListing\)\s+\}\s+if err != nil \{\s+_, _ = fmt\.Fprintln\(stderr, err\)\s+return 1/,
  );
  assert.match(main, /if err := fuzzRun\(ctx, abs, targets,/);
}

/** The actual executable invocation, rather than the runner's log message. */
export function assertShortFuzzBudgets(read: ReadSource = readSource): void {
  const main = read("tools/attackcheck/main.go");
  assert.match(
    main,
    /if mode == "short" \{[\s\S]*?\*fuzztime, \*shard = 5\*time\.Second, "1\/1"\s+\}/,
  );
  assert.match(main, /fuzzRun\(ctx, abs, targets, \*fuzztime,/);
  const run = read("tools/attackcheck/run.go");
  const invocations = run
    .split("\n")
    .filter((line) => line.includes('"-test.fuzz='));
  assert.equal(invocations.length, 1, "one shared executable fuzz invocation");
  assert.match(
    invocations[0] as string,
    /"-test.fuzztime="\+budget\.String\(\)/,
  );
  assert.match(invocations[0] as string, /"-test.fuzzminimizetime=2s"/);
  assert.match(invocations[0] as string, /"-test.parallel=2"/);
  assert.match(
    invocations[0] as string,
    /"-test.timeout="\+\(budget\+5\*time\.Minute\)\.String\(\)/,
  );
}
