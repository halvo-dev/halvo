// Contract-independent evidence for AC-36 and the pending E2E integration.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { assertStrictAttackRunner } from "./attack-wiring.ts";
import { assertTaggedSuite, assertTaskDependency, assertVerifiedBefore, jobCommands, shellWords, taskCommands } from "./ci-test-plan.ts";
import { REPO_ROOT } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const tasks = read("Taskfile.yml");
const ci = read(".github/workflows/ci.yml");
const section = (source: string, name: string) => {
  const lines = source.split("\n");
  const start = lines.indexOf(`  ${name}:`);
  assert.ok(start >= 0, `${name} is defined`);
  const end = lines.findIndex((line, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(line));
  return lines.slice(start, end < 0 ? undefined : end).join("\n");
};

describe("backup CI and runtime wiring (AC-36)", () => {
  // TASK-0626: the packages with halvo_restic files; the Go shards and the
  // daemon-root job run every other test of the three trees.
  const suites = [
    { name: "shared", tags: "halvo_restic", packages: ["./internal/shared/restic"] },
    { name: "panel", tags: "halvo_restic", packages: ["./internal/panel/backups"] },
    {
      name: "daemon-root",
      tags: "halvo_root,halvo_restic",
      packages: ["./internal/daemon/archive", "./internal/daemon/backup", "./internal/daemon/transfer"],
    },
  ];
  const packagesOf = (command: string) => shellWords(command).filter((word) => /^\.\/(?:internal|cmd|tools|test|gen)\b/.test(word) && !word.startsWith("./tools/"));
  for (const { name, tags, packages } of suites) {
    it(`${name} has its own CI job and task, with verified binaries before tests`, () => {
      const root = name === "daemon-root";
      const commands = jobCommands(`restic-${name}`);
      const suite = assertTaggedSuite(commands, packages[0] ?? "", tags, root);
      assert.deepEqual(packagesOf(commands[suite] ?? ""), packages);
      assertVerifiedBefore(commands, suite);
      assertTaskDependency(`test:restic:${name}`, "binaries");
      const local = taskCommands(`test:restic:${name}`);
      assert.deepEqual(packagesOf(local[assertTaggedSuite(local, packages[0] ?? "", tags, root)] ?? ""), packages);
    });
  }
  it("runs every package that has a halvo_restic file", () => {
    // A tagged test in a package outside the lists would run nowhere.
    const tagged = new Set<string>();
    for (const tree of ["cmd", "deploy", "gen", "internal", "test", "tools"]) {
      for (const file of readdirSync(join(REPO_ROOT, tree), { recursive: true, encoding: "utf8" })) {
        if (!file.endsWith(".go") || file.includes("node_modules")) continue;
        if (/^\/\/go:build .*\bhalvo_restic\b/m.test(read(join(tree, file)))) tagged.add(`./${dirname(join(tree, file))}`);
      }
    }
    assert.deepEqual([...tagged].sort(), suites.flatMap((suite) => suite.packages).sort());
  });
  it("fetches pinned binaries and ignores their cache", () => {
    assert.match(section(tasks, "binaries"), /go run \.\/tools\/binaries fetch/);
    assert.match(read(".gitignore"), /^\/\.cache\/binaries\/$/m);
  });
  it("fuzzes all three backup parsers without a missing-package guard", () => {
    const attack = section(tasks, "attack");
    for (const target of ["FuzzRecoveryFile", "FuzzResticJSON", "FuzzExtractStream"]) {
      assert.ok(attack.includes(`- ${target}\n`));
    }
    assertStrictAttackRunner(attack);
  });
  it("puts each real append-only backend behind a Halvo proxy on loopback", () => {
    const compose = read("deploy/dev/backups.compose.yaml");
    assert.match(compose, /:\/usr\/lib\/halvo\/bin\/rest-server:ro/);
    assert.match(compose, /command: \[serve, s3,/);
    assert.equal((compose.match(/command: \[backup-gateway-upstream, --config,/g) ?? []).length, 2);
    // The verified upstream CLI owns append-only/private-repos flags and
    // the S3 CONNECT proxy; Compose cannot accidentally omit those flags.
    assert.match(compose, /--cert, \/runtime\/s3-endpoint\/cert.pem, --key,/);
    assert.equal((compose.match(/command: \[backup-gateway-proxy, --config,/g) ?? []).length, 2);
    assert.equal((compose.match(/network_mode: service:backup-/g) ?? []).length, 2);
    assert.doesNotMatch(compose, /8000/);
    assert.equal((compose.match(/ports: \["127\.0\.0\.1::/g) ?? []).length, 3);
  });
  it("runs the earlier suites on halvo serve and only e2e:backups on the fixture", () => {
    // AC-38 holds for the shipped composition: neither general suite selects
    // the e2e-backuppanel composition, and the backups suite has its own job.
    for (const name of ["e2e", "e2e:tier", "e2e:eggs"])
      assert.doesNotMatch(section(tasks, name), /HALVO_E2E_BACKUP_FIXTURE:/);
    const backups = section(tasks, "e2e:backups");
    assert.match(backups, /HALVO_E2E_BACKUP_FIXTURE: "1"/);
    assert.match(backups, /HALVO_E2E_ONLY_BACKUPS: "1"/);
    assert.match(section(ci, "e2e"), /- run: task e2e\n/);
    assert.match(section(ci, "e2e-backups"), /- run: task e2e:backups\n/);
    assert.doesNotMatch(ci, /HALVO_E2E_BACKUP_FIXTURE:/);
  });
  it("keeps backup flow and artifact scanning in the deterministic project chain", () => {
    assert.match(
      read("test/e2e/playwright.config.ts"),
      /name: "backups",[\s\S]*?testMatch: \/backups-flow/,
    );
    const flow = read("test/e2e/specs/backups-flow.spec.ts");
    assert.doesNotMatch(flow, /test\.(?:skip|fixme)\(/);
    assert.doesNotMatch(flow, /pendingUntil\(/);
    assert.doesNotMatch(flow, /TASK-00(?:53|54|56|57|58|76|77|78)/);
  });
});
