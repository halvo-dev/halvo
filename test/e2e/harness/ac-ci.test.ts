import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { it } from "node:test";
import { locatedTargets, taskSection } from "./attack-wiring.ts";
import { assertE2ERunners } from "./ci-test-plan.ts";
import { REPO_ROOT } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const ci = read(".github/workflows/ci.yml");
const taskfile = read("Taskfile.yml");

function job(name: string): string {
  const lines = ci.split("\n");
  const start = lines.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `CI job ${name} exists`);
  const end = lines.findIndex((line, i) => i > start && /^ {2}[a-z][\w-]*:$/.test(line));
  return lines.slice(start, end === -1 ? undefined : end).join("\n");
}

// AC: SPEC-0001 AC-50
it("pull requests run the deterministic E2E suite after generation, lint, Go and web checks", () => {
  assert.match(ci, /^ {2}pull_request:/m);
  const go = job("go");
  const commands = ["task gen:check", "task lint", "task test"].map((command) =>
    go.indexOf(`- run: ${command}\n`),
  );
  assert.ok(commands.every((index) => index >= 0));
  assert.ok((commands[0] as number) < (commands[1] as number));
  assert.ok((commands[1] as number) < (commands[2] as number));
  assert.match(job("web"), /- run: task web:check/);
  // TASK-0349 adds the planner (changes) as a further need.
  assert.match(job("e2e"), /needs: \[go, web(, changes)?\]/);
  assert.match(job("e2e"), /- run: task e2e\n/);
  assertE2ERunners("e2e");
});

// AC: SPEC-0003 AC-48
it("the M3 E2E flow and every M3 parser fuzz target remain in the PR jobs", () => {
  const targets = locatedTargets(taskSection(taskfile, "attack"));
  for (const target of [
    "FuzzExtractZip",
    "FuzzExtractTar",
    "FuzzSFTPRequests",
    "FuzzSFTPUsername",
    "FuzzSFTPFraming",
    "FuzzFileAPIRequests",
    "FuzzAuthenticateSftp",
  ]) {
    assert.ok(targets.includes(target), `task attack runs ${target}`);
  }
  assert.match(job("go"), /- run: task attack\n/);
  assert.match(job("e2e"), /- run: task e2e\n/);
  assert.match(read("test/e2e/playwright.config.ts"), /name: "m3", spec: \/m3-files/);
});
