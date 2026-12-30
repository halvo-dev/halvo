// Pinned restic is a daemon startup requirement for every E2E suite.
import assert from "node:assert/strict";
import { join } from "node:path";
import { describe, it } from "node:test";
import { daemonContainerPid, daemonRunArgs, ownedContainerPid } from "./daemon.ts";
import { daemonDirs, NODE_BIN_DIR, nodeHost } from "./node.ts";
import type { NodeMode, RunState } from "./run-state.ts";
import { customNetworkName } from "./v113.ts";

const runState = (mode: NodeMode, more: Partial<RunState> = {}): RunState => ({
  startedAt: "2026-11-24T00:00:00Z",
  composeProject: "halvo-e2e-ab12cd34",
  panelURL: "http://127.0.0.1:8080",
  daemonListen: "127.0.0.1:8081",
  daemonURL: "http://127.0.0.1:8081",
  sftpListen: "127.0.0.1:2023",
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
  ...more,
});

describe("daemon pinned binary startup", () => {
  for (const mode of ["sudo", "container"] as const) {
    for (const backupsEnabled of [undefined, false, true]) {
      it(`configures verified restic in ${mode} mode with backups=${backupsEnabled}`, () => {
        const state = runState(mode, { backupsEnabled });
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

describe("the flags of the NodeLink v1.13 flow", () => {
  const consent = [
    "--allow-host-network",
    "--custom-network",
    "--mount-root",
    "--allow-data-mount-targets",
  ];

  it("no other flow gets the consent of the operator", () => {
    const argv = daemonRunArgs(runState("sudo"));
    for (const flag of consent) assert.ok(!argv.includes(flag), flag);
    assert.equal(argv[argv.indexOf("--sftp-listen") + 1], "127.0.0.1:2023");
  });
  it("leaves the SFTP listener to the panel and keeps every path below the run's root", () => {
    const base = runState("sudo");
    const flags = { customNetwork: customNetworkName(base), dataMountTargets: true };
    const argv = daemonRunArgs({ ...base, v113: flags });
    for (const flag of consent) assert.ok(argv.includes(flag), flag);
    assert.ok(!argv.includes("--sftp-listen"), "a flag would lock the setting");
    assert.equal(argv[argv.indexOf("--custom-network") + 1], "halvo-e2e-ab12cd34-v113");
    for (const flag of ["--mount-root", "--mount-staging-dir"]) {
      const path = argv[argv.indexOf(flag) + 1] ?? "";
      assert.ok(path.startsWith(`${base.daemonDirs.root}/`), `${flag} ${path}`);
    }
    const later = daemonRunArgs({ ...base, v113: { ...flags, dataMountTargets: false } });
    assert.ok(!later.includes("--allow-data-mount-targets"));
  });
  it("has no mounts in the node container, where halvod refuses the flag", () => {
    const base = runState("container");
    const argv = daemonRunArgs({
      ...base,
      v113: { customNetwork: customNetworkName(base), dataMountTargets: true },
    });
    assert.ok(!argv.includes("--mount-root"));
    assert.ok(!argv.includes("--allow-data-mount-targets"));
  });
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
