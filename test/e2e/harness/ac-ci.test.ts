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
it("pull requests run the deterministic E2E suites in parallel with Go and web checks", () => {
  assert.match(ci, /^ {2}pull_request:/m);
  assert.match(job("go-lint"), /- run: task gen:check\n\s+- run: task lint\n/);
  const gate = job("go");
  assert.match(gate, /name: lint and test\n/);
  const needs = /^ {4}needs: \[(.+)\]$/m.exec(gate)?.[1]?.split(", ") ?? [];
  // The plan, and every job of ci.yml that follows it, except the web tests
  // behind `web checks` (TASK-0627). tools/ci checks the gate's decisions.
  const planned = [...ci.matchAll(/^ {4}if: .*\(fromJSON\(needs\.changes\.outputs\.jobs\)\['([\w-]+)'\]\)$/gm)].map(
    ([, name]) => name as string,
  );
  for (const name of ["go-lint", "go-tests-1", "go-tests-2", "go-tests-3", "go-release", "go-attack", "e2e", "e2e-tiers"]) {
    assert.ok(planned.includes(name), `ci.yml has the planned job ${name}`);
  }
  assert.deepEqual([...needs].sort(), ["changes", ...planned.filter((name) => name !== "web")].sort());
  for (const shard of [1, 2, 3]) {
    assert.match(job(`go-tests-${shard}`), /- run: go run \.\/tools\/ci\/testselect go -- \S+/);
  }
  assert.match(job("web"), /- run: task web:check/);
  for (const [, name] of ci.matchAll(/^  (e2e(?:-[\w-]+)?):$/gm)) {
    assert.match(job(name), /^ {4}needs: \[changes\]$/m, name);
  }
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
  assert.match(job("go-attack"), /- run: go run \.\/tools\/binaries fetch\n\s+- run: task attack\n/);
  assert.match(job("e2e"), /- run: task e2e\n/);
  assert.match(read("test/e2e/playwright.config.ts"), /name: "m3", spec: \/m3-files/);
});
