// SPEC-0014 checks without a stack (TASK-0138): the coverage file marks
// every SPEC-0014 row claimed (D30), the architecture docs name the env files
// (D52), the new fuzz targets are in `task attack`, and the e2e:parity task,
// its CI job and its harness switch.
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
import {
  cookieAttributes,
  DENIED,
  DENYLIST,
  denylistEgg,
  PARITY_ENV,
  PARITY_HALVOD,
  PULL_ORIGINS_ENV,
  parityFromEnv,
  pullOriginURL,
  sessionCookie,
} from "./parity.ts";
import { REPO_ROOT } from "./run-state.ts";
import { internalFile } from "./internal-notes.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const SPEC = internalFile("specs/SPEC-0014-parity-remainder.md");
const spec = SPEC.text.split("\n");

const COVERAGE = internalFile("specs/PARITY-COVERAGE.md");
describe("coverage file and architecture docs (SPEC-0014 AC-11, D30, D52)", { skip: COVERAGE.skip || SPEC.skip }, () => {
  const coverage = COVERAGE.text.split("\n");
  const front = /^parity: \[([^\]]+)\]$/m.exec(spec.join("\n"))?.[1] ?? "";
  const items = front.split(",").map((s) => s.trim());
  const status = (id: string) =>
    coverage.find((l) => l.startsWith(`| ${id} |`))?.split(" | ")[2] ?? "missing";

  it("every SPEC-0014 item is claimed (D-LIFE-09 narrowed, P-BASE-04 combined)", () => {
    assert.equal(items.length, 30);
    for (const id of items) {
      const want =
        id === "D-LIFE-09"
          ? "claimed, narrowed"
          : id === "P-BASE-04"
            ? "claimed (combined)"
            : "claimed";
      assert.equal(status(id), want, id);
    }
  });

  it("no row is uncovered or unclaimed any more, and the counts add up", () => {
    const rows = coverage.filter((l) => /^\| [PD]-[A-Z]+-\d+ \|/.test(l));
    assert.equal(rows.length, 173);
    const counts = new Map<string, number>();
    for (const r of rows) {
      const s = r.split(" | ")[2] as string;
      assert.doesNotMatch(s, /uncovered|unclaimed/, r.slice(0, 40));
      counts.set(s, (counts.get(s) ?? 0) + 1);
    }
    const start = coverage.indexOf("## Counts");
    const table = coverage
      .slice(start)
      .filter((l) => /^\| [a-z]/.test(l))
      .map((l) => l.split(" | "));
    assert.deepEqual(
      new Map(
        table.map(([k, v]) => [(k as string).slice(2), Number((v as string).replace(" |", ""))]),
      ),
      counts,
    );
  });

  it("03-daemon.md and 06-cross-cutting.md name the env files, not daemon.toml or panel.toml (D52)", () => {
    const daemon = read("docs/architecture/03-daemon.md");
    const cross = read("docs/architecture/06-cross-cutting.md");
    for (const [name, text] of [
      ["03-daemon.md", daemon],
      ["06-cross-cutting.md", cross],
    ] as const) {
      assert.doesNotMatch(text, /\/etc\/halvo\/(daemon|panel)\.toml/, name);
      assert.match(text, /\/etc\/halvo\/halvod\.env/, name);
    }
    assert.match(cross, /\/etc\/halvo\/halvo\.env/);
  });
});

/** The Go packages (repo-relative) whose tests define `func <target>(`. */
function definingPackages(target: string): string[] {
  try {
    const out = execFileSync(
      "grep",
      ["-rlE", "--include=*_test.go", `^func ${target}\\(`, "internal", "tools"],
      { cwd: REPO_ROOT, encoding: "utf8" },
    ).trim();
    return out === "" ? [] : [...new Set(out.split("\n").map((f) => f.replace(/\/[^/]+$/, "")))];
  } catch (err) {
    if ((err as { status?: number }).status === 1) return [];
    throw err;
  }
}

/** SPEC-0014's fuzz targets and the package that defines each. */
const FUZZ = {
  FuzzEnvFile: "internal/shared/envfile",
  FuzzIniEdit: "internal/daemon/egg/configfile",
  FuzzXmlEdit: "internal/daemon/egg/configfile",
  FuzzTomlEdit: "internal/daemon/egg/configfile",
  FuzzDenylist: "internal/daemon/fs",
} as const;

describe("SPEC-0014 wiring (AC-11)", () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");
  const attack = taskSection(tasks, "attack");
  const located = locatedTargets(attack);
  const packaged = packagedTargets(attack);

  it("task attack fuzzes every SPEC-0014 target once, located so that a missing target fails", () => {
    for (const [target, pkg] of Object.entries(FUZZ)) {
      assert.equal(located.filter((t) => t === target).length, 1, `${target} once in FUZZ_LOCATED`);
      assert.ok(!packaged.includes(target), `${target} not also in FUZZ_PACKAGED`);
      assert.deepEqual(definingPackages(target), [pkg], target);
    }
  });

  it("e2e:parity builds the halvo_e2e halvod beside the release build and runs the suite", () => {
    const body = taskSection(tasks, "e2e:parity");
    assert.match(body, new RegExp(`${PARITY_ENV}: "1"`));
    assert.match(body, /HALVO_E2E_SKIP_BUILD: "1"/);
    assert.doesNotMatch(
      body,
      /HALVO_E2E_BACKUP_FIXTURE|HALVO_E2E_SCHED_DB|HALVO_E2E_ACTIVITY|HALVO_E2E_AUTH|HALVO_E2E_ADMIN/,
    );
    assertE2ERunners("e2e:parity");
    assert.match(body, /- task: build\n/);
    const build = body.split("\n").find((l) => l.includes("-tags halvo_e2e"));
    assert.ok(build, "a halvo_e2e build");
    assert.match(
      build,
      /go build -trimpath -tags halvo_e2e .* -o bin\/e2e\/halvod \.\/cmd\/halvod$/,
    );
    assert.ok(PARITY_HALVOD.endsWith(join("bin", "e2e", "halvod")), PARITY_HALVOD);
    assert.ok(body.indexOf("- task: build") < body.indexOf("-tags halvo_e2e"), "after task build");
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
      assert.doesNotMatch(taskSection(tasks, name), new RegExp(PARITY_ENV), name);
    }
  });

  it("its own CI job runs task e2e:parity", () => {
    const start = ci.indexOf("\n  e2e-parity:\n");
    assert.notEqual(start, -1, "the e2e-parity job");
    const end = ci.indexOf("\n  e2e-", start + 5);
    const job = ci.slice(start, end === -1 ? undefined : end);
    assert.match(job, /- run: task e2e:parity\n/);
    assert.match(job, /^ {6}- name: .*\n {8}timeout-minutes: \d+\n {8}run: bash tools\/ci\/install-chromium\.sh\n {6}- /m);
    assert.match(job, /nftables e2fsprogs/);
  });

  it("the suite switch is exactly HALVO_E2E_PARITY=1; the pull origin is loopback http with a port", () => {
    assert.equal(parityFromEnv({}), false);
    assert.equal(parityFromEnv({ [PARITY_ENV]: "true" }), false);
    assert.equal(parityFromEnv({ [PARITY_ENV]: "1" }), true);
    assert.equal(pullOriginURL(8080), "http://127.0.0.1:8080");
    assert.throws(() => pullOriginURL(0));
    assert.equal(PULL_ORIGINS_ENV, "HALVO_PULL_TEST_ORIGINS");
    // The daemon reads exactly this name in halvo_e2e builds; sudo passes it.
    assert.match(
      read("test/e2e/harness/node.ts"),
      /PASSED_ENV = \[[^\]]*"HALVO_PULL_TEST_ORIGINS"/,
    );
    const setup = read("test/e2e/harness/global-setup.ts");
    assert.match(
      setup,
      /parity && nodeMode\(\) !== "sudo"/,
      "the parity suite refuses the container node mode",
    );
    assert.match(setup, /auth \|\| parity \? `http:\/\/localhost:/, "the panel on localhost (D61)");
  });

  it("the denylist egg adds the flow's patterns; the session cookie is parsed by name", () => {
    const egg = JSON.parse(denylistEgg(read("test/eggs/halvo-test-server.egg.json"), "x")) as {
      name: string;
      file_denylist: string[];
    };
    assert.equal(egg.name, "x");
    assert.deepEqual(egg.file_denylist, DENYLIST);
    assert.ok(DENIED.every((p) => !p.startsWith("/")));
    assert.equal(
      sessionCookie([
        "other=1; Path=/",
        "__Secure-halvo_dl=abc; Path=/x; Secure; HttpOnly; SameSite=Lax",
      ]),
      "__Secure-halvo_dl=abc",
    );
    assert.equal(sessionCookie(["halvo_dl=abc"]), undefined);
    const attrs = cookieAttributes(
      "__Secure-halvo_dl=abc; Path=/x; Secure; HttpOnly; SameSite=Lax",
    );
    assert.equal(attrs.get("samesite"), "Lax");
    assert.equal(attrs.get("path"), "/x");
    assert.ok(attrs.has("secure") && attrs.has("httponly") && !attrs.has("domain"));
  });

  it("the parity helpers use built-ins only (no new package)", () => {
    for (const file of ["parity.ts"]) {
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
  });
});
