// SPEC-0009 wiring (TASK-0089): every SPEC-0009 fuzz target in `task attack`'s
// fixed loop, where a missing target fails, the e2e:auth task and its CI job
// (node --test, no stack).
//
// The threat-row byte and hash pins that lived here were removed by
// TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat model and
// the walk-through structurally.

import { assertE2ERunners } from "./ci-test-plan.ts";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import {
  assertShortFuzzBudgets,
  assertStrictAttackRunner,
  locatedTargets,
  packagedTargets,
} from "./attack-wiring.ts";
import { WAITS_FOR } from "./pending.ts";
import { REPO_ROOT } from "./run-state.ts";
import { internalFile } from "./internal-notes.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const SPEC = internalFile("specs/SPEC-0009-auth-account.md");

/** The body of one top-level key (task or CI job): from its line to the next sibling. */
function section(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

/**
 * SPEC-0009's fuzz targets and the task that owns each: AC-12's four plus the
 * request-body targets of the identity providers and passkeys.
 */
const FUZZ_OWNERS = {
  FuzzTotpInput: "TASK-0150",
  FuzzApiKeyParse: "TASK-0084",
  FuzzSshKeyParse: "TASK-0151",
  FuzzProviderBodies: "TASK-0083",
  FuzzPasskeyBodies: "TASK-0082",
  FuzzPowProof: "TASK-0152",
} as const;

/** SPEC-0012 D46(6): the release verifier's targets (TASK-0112). */
const RELEASE_FUZZ = ["FuzzMinisignSignature", "FuzzReleaseManifest", "FuzzChannelIndex"];

/** The Go packages (repo-relative) whose tests define `func <target>(`. */
function definingPackages(target: string): string[] {
  const out = execFileSync(
    "grep",
    ["-rlE", "--include=*_test.go", `^func ${target}\\(`, "internal", "tools"],
    { cwd: REPO_ROOT, encoding: "utf8" },
  ).trim();
  return out === "" ? [] : [...new Set(out.split("\n").map((f) => f.replace(/\/[^/]+$/, "")))];
}

function definingPackagesOrNone(target: string): string[] {
  try {
    return definingPackages(target);
  } catch (err) {
    // grep exits 1 when nothing matches.
    if ((err as { status?: number }).status === 1) return [];
    throw err;
  }
}

describe("SPEC-0009 wiring (AC-16, AC-17)", { skip: SPEC.skip }, () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");
  const attack = section(tasks, "attack");

  // TASK-0182: every target is in FUZZ_PACKAGED or FUZZ_LOCATED and runs
  // from its package's one instrumented binary (harness/attack-wiring.ts).
  const located = locatedTargets(attack);
  const packaged = packagedTargets(attack);

  it("task attack fuzzes each SPEC-0009 target once, located so that a missing target fails", () => {
    assert.doesNotMatch(
      attack,
      /skipped/,
      "no self-activating loop: every SPEC-0009 owner has merged",
    );
    assertStrictAttackRunner(attack);
    for (const [target, owner] of Object.entries(FUZZ_OWNERS)) {
      assert.ok(!(owner in WAITS_FOR), `${owner} (${target}) merged`);
      assert.equal(located.filter((t) => t === target).length, 1, `${target} once in FUZZ_LOCATED`);
      assert.ok(!packaged.includes(target), `${target} not also in FUZZ_PACKAGED`);
      assert.equal(definingPackagesOrNone(target).length, 1, `${target}: one defining package`);
    }
    assert.doesNotMatch(tasks, /SPEC0009_FUZZ_PENDING/);
  });

  it("task attack fuzzes the release verifier's targets (SPEC-0012 D46(6))", () => {
    for (const target of RELEASE_FUZZ) {
      assert.equal(located.filter((t) => t === target).length, 1, `${target} once in FUZZ_LOCATED`);
      assert.deepEqual(definingPackagesOrNone(target), ["internal/shared/release"], target);
    }
  });

  it("every fuzz run of task attack bounds its time and minimization (-fuzzminimizetime=2s)", () => {
    assertStrictAttackRunner(attack);
    assertShortFuzzBudgets();
    // Both lists go through those invocations; no target is fuzzed elsewhere.
    assert.ok(located.length + packaged.length >= RELEASE_FUZZ.length + 6);
  });

  it("every awaited task is waited for by an auth step", () => {
    const dir = join(REPO_ROOT, "test", "e2e", "specs");
    const named = new Set<string>();
    for (const name of readdirSync(dir).filter((f) => f.endsWith(".spec.ts"))) {
      const text = readFileSync(join(dir, name), "utf8");
      for (const m of text.matchAll(/pendingUntil\(\s*\[([^\]]*)\]/g)) {
        for (const t of (m[1] as string).matchAll(/"(TASK-\d{4})"/g)) named.add(t[1] as string);
      }
    }
    assert.deepEqual([...named].sort(), Object.keys(WAITS_FOR).sort());
  });

  it("runs the SPEC-0009 flows only in e2e:auth, on halvo serve, in its own CI job", () => {
    for (const name of [
      "e2e",
      "e2e:tier",
      "e2e:eggs",
      "e2e:backups",
      "e2e:sched-db",
      "e2e:activity",
    ]) {
      assert.doesNotMatch(section(tasks, name), /HALVO_E2E_AUTH/, name);
    }
    const body = section(tasks, "e2e:auth");
    assert.match(body, /HALVO_E2E_AUTH: "1"/);
    assert.doesNotMatch(body, /HALVO_E2E_BACKUP_FIXTURE|HALVO_E2E_SCHED_DB|HALVO_E2E_ACTIVITY/);
    assertE2ERunners("e2e:auth");
    assert.match(section(ci, "e2e-auth"), /- run: task e2e:auth\n/);
    assert.match(section(ci, "e2e-auth"), /^ {6}- name: .*\n {8}timeout-minutes: \d+\n {8}run: bash tools\/ci\/install-chromium\.sh\n {6}- /m);
  });

  it("the fake IdP and the SSH, TOTP and WebAuthn helpers use built-ins only (no new package)", () => {
    for (const file of ["auth-accounts.ts", "totp.ts", "sshkey.ts", "oidc.ts", "webauthn.ts"]) {
      const imports = [
        ...read(`test/e2e/harness/${file}`).matchAll(/^import .* from "([^"]+)";$/gm),
      ].map((m) => m[1] as string);
      assert.deepEqual(
        imports.filter(
          (i) => !i.startsWith("node:") && !i.startsWith("./") && i !== "@playwright/test",
        ),
        [],
        file,
      );
    }
    const goImports = read("test/e2e/tools/fakeidp/main.go").match(/import \(([^)]*)\)/)?.[1] ?? "";
    assert.deepEqual(
      goImports
        .split("\n")
        .map((l) => l.trim().replace(/"/g, ""))
        .filter((l) => l !== "" && l.includes(".")),
      [],
      "tools/fakeidp imports the standard library only",
    );
  });
});
