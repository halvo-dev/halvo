// SPEC-0010 wiring (TASK-0096): the e2e:admin task and its CI job, the panel
// log directory only in that suite, built-in imports only, and pending steps
// only in the admin flows while their owners are open (no stack).
//
// The threat-row byte and hash pins that lived here were removed by
// TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat model and
// the walk-through structurally.

import { assertE2ERunners } from "./ci-test-plan.ts";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { ADMIN_SUITE_ENV, adminSuiteFromEnv, panelLogDir } from "./admin-accounts.ts";
import { expectedProbe, type HealthReport, normalizedProbe } from "./admin.ts";
import { WAITS_FOR } from "./pending.ts";
import { REPO_ROOT } from "./run-state.ts";
import { internalFile } from "./internal-notes.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const SPEC = internalFile("specs/SPEC-0010-admin.md");

/** The body of one top-level key (task or CI job): from its line to the next sibling. */
function section(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("SPEC-0010 wiring (AC-07, AC-08)", { skip: SPEC.skip }, () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");

  it("runs the SPEC-0010 flows only in e2e:admin, on halvo serve, in its own CI job", () => {
    for (const name of [
      "e2e",
      "e2e:tier",
      "e2e:eggs",
      "e2e:backups",
      "e2e:sched-db",
      "e2e:activity",
      "e2e:auth",
    ]) {
      assert.doesNotMatch(section(tasks, name), new RegExp(ADMIN_SUITE_ENV), name);
    }
    const body = section(tasks, "e2e:admin");
    assert.match(body, new RegExp(`${ADMIN_SUITE_ENV}: "1"`));
    assert.doesNotMatch(
      body,
      /HALVO_E2E_BACKUP_FIXTURE|HALVO_E2E_SCHED_DB|HALVO_E2E_ACTIVITY|HALVO_E2E_AUTH/,
    );
    assertE2ERunners("e2e:admin");
    assert.match(section(ci, "e2e-admin"), /- run: task e2e:admin\n/);
    assert.match(section(ci, "e2e-admin"), /^ {6}- name: .*\n {8}timeout-minutes: \d+\n {8}run: bash tools\/ci\/install-chromium\.sh\n {6}- /m);
  });

  it("the suite switch is exactly HALVO_E2E_ADMIN=1; the log directory lies in the run directory", () => {
    assert.equal(adminSuiteFromEnv({}), false);
    assert.equal(adminSuiteFromEnv({ [ADMIN_SUITE_ENV]: "true" }), false);
    assert.equal(adminSuiteFromEnv({ [ADMIN_SUITE_ENV]: "1" }), true);
    assert.equal(panelLogDir("/tmp/halvo-e2e-x"), "/tmp/halvo-e2e-x/panel-logs");
    // D50: only the admin suite sets HALVO_LOG_DIR, from the run state.
    const setup = read("test/e2e/harness/global-setup.ts");
    assert.equal(setup.match(/HALVO_LOG_DIR/g)?.length, 2, "one assignment and its comment");
    assert.match(
      setup,
      /state\.panelLogDir === undefined \? \{\} : \{ HALVO_LOG_DIR: state\.panelLogDir \}/,
    );
  });

  it("the probe expectation follows D11: ok, failing with the failed IDs, stale", () => {
    type Check = HealthReport["checks"][number];
    const check = (id: Check["id"], status: Check["status"]): Check => ({
      id,
      status,
      message_key: `health.${id}`,
      details: [],
      checked_at: "2026-11-26T00:00:00Z",
    });
    const report = (stale: boolean, ...checks: Check[]): HealthReport => ({
      status: "ok",
      stale,
      refreshed_at: "2026-11-26T00:00:00Z",
      failed_count: checks.filter((c) => c.status === "failed").length,
      warning_count: checks.filter((c) => c.status === "warning").length,
      checks,
    });
    assert.deepEqual(
      expectedProbe(report(false, check("database", "ok"), check("mail", "warning"))),
      {
        status: 200,
        body: { status: "ok" },
      },
    );
    assert.deepEqual(
      expectedProbe(report(false, check("scheduler", "failed"), check("database", "failed"))),
      { status: 503, body: { status: "failing", failed: ["database", "scheduler"] } },
    );
    assert.deepEqual(expectedProbe(report(true, check("database", "ok"))), {
      status: 503,
      body: { status: "stale", failed: [] },
    });
    assert.deepEqual(normalizedProbe({ status: "ok", failed: [] }), { status: "ok" });
    assert.deepEqual(normalizedProbe({ status: "failing", failed: ["b", "a"] }), {
      status: "failing",
      failed: ["a", "b"],
    });
  });

  it("the admin helpers use built-ins only (no new package)", () => {
    for (const file of ["admin-accounts.ts", "admin.ts"]) {
      const imports = [
        ...read(`test/e2e/harness/${file}`).matchAll(/^import .* from "([^"]+)";$/gm),
      ].map((m) => m[1] as string);
      assert.deepEqual(
        imports.filter(
          (i) =>
            !i.startsWith("node:") &&
            !i.startsWith("./") &&
            i !== "@playwright/test" &&
            i !== "../../../web/api-client/src/schema.ts",
        ),
        [],
        file,
      );
    }
  });

  it("every awaited SPEC-0010 owner is waited for by an admin step, and only there", () => {
    const dir = join(REPO_ROOT, "test", "e2e", "specs");
    const byFile = new Map<string, Set<string>>();
    for (const name of readdirSync(dir).filter((f) => f.endsWith(".spec.ts"))) {
      const text = readFileSync(join(dir, name), "utf8");
      for (const m of text.matchAll(/pendingUntil\(\s*\[([^\]]*)\]/g)) {
        for (const t of (m[1] as string).matchAll(/"(TASK-\d{4})"/g)) {
          const set = byFile.get(name) ?? new Set<string>();
          set.add(t[1] as string);
          byFile.set(name, set);
        }
      }
    }
    for (const name of byFile.keys()) {
      assert.match(name, /^admin-(roles|health-logs)\.spec\.ts$/, `${name} has a pending step`);
    }
    const named = new Set([...byFile.values()].flatMap((s) => [...s]));
    assert.deepEqual([...named].sort(), Object.keys(WAITS_FOR).sort());
  });
});
