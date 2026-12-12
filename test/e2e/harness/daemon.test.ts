// Pinned restic is a daemon startup requirement for every E2E suite.
import assert from "node:assert/strict";
import { join } from "node:path";
import { describe, it } from "node:test";
import {
  daemonContainerPid,
  daemonRunArgs,
  OPERATOR_ENV,
  operatorEnvDrift,
  operatorEnvPath,
  ownedContainerPid,
  parseOperatorEnvFacts,
} from "./daemon.ts";
import { daemonDirs, NODE_BIN_DIR, nodeHost } from "./node.ts";
import type { RunState } from "./run-state.ts";

describe("daemon pinned binary startup", () => {
  for (const mode of ["sudo", "container"] as const) {
    for (const backupsEnabled of [undefined, false, true]) {
      it(`configures verified restic in ${mode} mode with backups=${backupsEnabled}`, () => {
        const state: RunState = {
          startedAt: "2026-11-24T00:00:00Z",
          composeProject: "halvo-e2e-ab12cd34",
          panelURL: "http://127.0.0.1:8080",
          daemonListen: "127.0.0.1:8081",
          daemonURL: "http://127.0.0.1:8081",
          sftpListen: "127.0.0.1:2022",
          admin: { username: "admin", email: "admin@example.test" },
          user: { username: "user", email: "user@example.test" },
          owner: { username: "owner", email: "owner@example.test" },
          subuser: { username: "subuser", email: "subuser@example.test" },
          containerUid: 1000,
          containerGid: 1000,
          pids: [],
          suite: "deterministic",
          daemonDirs: daemonDirs("ab12cd34", "/var/tmp"),
          node: nodeHost(mode, "ab12cd34", "/repo/bin/halvod"),
          dataFs: "default",
          usernsRemap: false,
          backupsEnabled,
        };
        const argv = daemonRunArgs(state);
        const backupIndex = argv.indexOf("--backups-dir");
        assert.ok(backupIndex >= 0, "every daemon must keep backup state under its own run root");
        assert.equal(argv[backupIndex + 1], join(state.daemonDirs.root, "backups"));
        const pathIndex = argv.indexOf("--restic-path");
        assert.ok(pathIndex >= 0, "every daemon startup must configure its verified binary");
        assert.equal(
          argv[pathIndex + 1],
          // Sudo mode: root's own copy below the run root (TASK-0110).
          mode === "container"
            ? `${NODE_BIN_DIR}/restic`
            : join(state.daemonDirs.root, "bin", "restic"),
        );
      });
    }
  }
});

describe("owned container daemon PID", () => {
  it("selects the exact daemon from the owned container process inventory", () => {
    assert.equal(daemonContainerPid("PID COMMAND\n12 sleep\n34 halvod\n56 halvo\n"), 34);
    assert.equal(daemonContainerPid("PID COMMAND\n12 sleep\n"), undefined);
  });
  it("refuses ambiguous or invalid inventories", () => {
    assert.throws(() => daemonContainerPid("12 halvod\n34 halvod\n"), /ambiguous/);
    assert.throws(() => daemonContainerPid("0 halvod\n"), /invalid/);
    assert.throws(() => daemonContainerPid("999999999999999999999 halvod\n"), /invalid/);
  });
  it("confirms the backup panel PID by exact command, never by prefix", () => {
    const inventory = "PID COMMAND\n12 halvod\n34 e2e-backuppanel\n56 halvo\n";
    assert.equal(ownedContainerPid(inventory, "e2e-backuppanel"), 34);
    assert.equal(ownedContainerPid(inventory, "halvo"), 56);
    assert.equal(
      ownedContainerPid("PID COMMAND\n34 e2e-backuppanelx\n", "e2e-backuppanel"),
      undefined,
    );
    assert.throws(
      () => ownedContainerPid("1 e2e-backuppanel\n2 e2e-backuppanel\n", "e2e-backuppanel"),
      /ambiguous/,
    );
  });
});

// Parity D2-10 (SPEC-0014 D52): every `halvod run` reads the run's operator
// env file, and the teardown compares its fingerprint.
describe("operator env file", () => {
  const base = (operatorEnv?: RunState["operatorEnv"]): RunState => ({
    startedAt: "2026-11-24T00:00:00Z",
    composeProject: "halvo-e2e-ab12cd34",
    panelURL: "http://127.0.0.1:8080",
    daemonListen: "127.0.0.1:8081",
    daemonURL: "http://127.0.0.1:8081",
    sftpListen: "127.0.0.1:2022",
    admin: { username: "admin", email: "admin@example.test" },
    user: { username: "user", email: "user@example.test" },
    owner: { username: "owner", email: "owner@example.test" },
    subuser: { username: "subuser", email: "subuser@example.test" },
    containerUid: 1000,
    containerGid: 1000,
    pids: [],
    suite: "deterministic",
    daemonDirs: daemonDirs("ab12cd34", "/var/tmp"),
    node: nodeHost("sudo", "ab12cd34", "/repo/bin/halvod"),
    dataFs: "default",
    usernsRemap: false,
    ...(operatorEnv === undefined ? {} : { operatorEnv }),
  });
  const sha = "a".repeat(64);
  const facts = { sha256: sha, stat: "600 0:0 180 1577934245" };

  it("passes --env-file once the file is recorded", () => {
    const path = operatorEnvPath(base().daemonDirs);
    assert.equal(path, "/var/tmp/halvo-e2e-ab12cd34/halvod.env");
    const argv = daemonRunArgs(base({ path, facts }));
    const at = argv.indexOf("--env-file");
    assert.ok(at >= 0);
    assert.equal(argv[at + 1], path);
    assert.ok(!daemonRunArgs(base()).includes("--env-file"));
  });

  it("holds comments, one default setting and no secret", () => {
    assert.match(OPERATOR_ENV, /^# /);
    assert.deepEqual(
      OPERATOR_ENV.split("\n").filter((l) => /^[A-Z]/.test(l)),
      ["HALVOD_DISK_CHECK_INTERVAL=60s"],
    );
    assert.ok(!OPERATOR_ENV.endsWith("\n"));
  });

  it("parses sha256sum and stat output and refuses anything else", () => {
    assert.deepEqual(
      parseOperatorEnvFacts(`${sha}  /var/tmp/x/halvod.env\n`, "600 0:0 180 1577934245\n"),
      facts,
    );
    assert.throws(
      () => parseOperatorEnvFacts("sha256sum: x: No such file", facts.stat),
      /sha256sum/,
    );
    assert.throws(() => parseOperatorEnvFacts(`${sha}  x`, "stat: cannot stat"), /stat/);
  });

  it("reports a changed hash, mode, owner, size or mtime", () => {
    assert.equal(operatorEnvDrift(facts, { ...facts }), undefined);
    assert.match(operatorEnvDrift(facts, { ...facts, sha256: "b".repeat(64) }) ?? "", /SHA-256/);
    for (const stat of [
      "640 0:0 180 1577934245",
      "600 0:988 180 1577934245",
      "600 0:0 181 1577934245",
      "600 0:0 180 1765500000",
    ]) {
      assert.match(
        operatorEnvDrift(facts, { ...facts, stat }) ?? "",
        /mode owner:group size mtime/,
      );
    }
  });
});
