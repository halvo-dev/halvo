// Unit tests of the data filesystem tiers (harness/datafs.ts; SPEC-0004
// D3, D37; node --test, no stack).

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  DATA_FS_ENV,
  DATA_FS_KINDS,
  dataFsFromEnv,
  dataFsImage,
  dataFsSetup,
  expectedQuotaMode,
  usernsRemapFrom,
} from "./datafs.ts";
import { daemonDirs, loopsUnderRoot, unmountPlan } from "./node.ts";

const dirs = daemonDirs("abcd1234", "/var/tmp");

describe("dataFsFromEnv", () => {
  it("defaults to the plain directory", () => {
    assert.equal(dataFsFromEnv({}), "default");
    assert.equal(dataFsFromEnv({ [DATA_FS_ENV]: "" }), "default");
  });
  it("accepts every tier", () => {
    for (const kind of DATA_FS_KINDS) {
      assert.equal(dataFsFromEnv({ [DATA_FS_ENV]: kind }), kind);
    }
  });
  it("refuses anything else, tmpfs included (D35)", () => {
    for (const bad of ["xfs", "tmpfs", "EXT4-PROJECT", "ext4-project "]) {
      assert.throws(() => dataFsFromEnv({ [DATA_FS_ENV]: bad }), /HALVO_E2E_DATA_FS/);
    }
  });
});

describe("dataFsSetup", () => {
  it("does nothing for the default tier", () => {
    assert.deepEqual(dataFsSetup("default", dirs, "sudo"), []);
  });

  it("mounts XFS with prjquota at --servers-dir", () => {
    const image = dataFsImage(dirs, "sudo");
    assert.deepEqual(dataFsSetup("xfs-prjquota", dirs, "sudo"), [
      ["truncate", ["--size", "64G", "--", image]],
      ["mkfs.xfs", ["-q", "-f", "--", image]],
      ["install", ["-d", "-m", "0700", "-o", "root", "-g", "root", "--", dirs.servers]],
      ["mount", ["-o", "loop,prjquota", "--", image, dirs.servers]],
      ["chmod", ["0700", "--", dirs.servers]],
    ]);
  });

  it("creates ext4 with the project and quota features, mounted prjquota", () => {
    const steps = dataFsSetup("ext4-project", dirs, "sudo");
    assert.deepEqual(steps[1], [
      "mkfs.ext4",
      ["-q", "-F", "-O", "project,quota", "--", dataFsImage(dirs, "sudo")],
    ]);
    assert.deepEqual(steps[3], [
      "mount",
      ["-o", "loop,prjquota", "--", dataFsImage(dirs, "sudo"), dirs.servers],
    ]);
  });

  it("creates ext4 without project and mounts it without quota options", () => {
    const steps = dataFsSetup("ext4-noproject", dirs, "sudo");
    assert.deepEqual(steps[1], [
      "mkfs.ext4",
      ["-q", "-F", "-O", "^project,^quota", "--", dataFsImage(dirs, "sudo")],
    ]);
    assert.deepEqual(steps[3], [
      "mount",
      ["-o", "loop", "--", dataFsImage(dirs, "sudo"), dirs.servers],
    ]);
  });

  it("ends every argv list before a path with --", () => {
    for (const kind of DATA_FS_KINDS) {
      for (const [, args] of dataFsSetup(kind, dirs, "sudo")) {
        const paths = args.filter((a) => a.startsWith("/"));
        const sep = args.indexOf("--");
        assert.ok(paths.length === 0 || (sep !== -1 && args.indexOf(paths[0] as string) > sep));
      }
    }
  });

  it("puts the image on the node's disk volume in the container mode, below the root under sudo", () => {
    assert.equal(dataFsImage(dirs, "container"), "/disk/data-fs.img");
    assert.equal(dataFsImage(dirs, "sudo"), `${dirs.root}/data-fs.img`);
    const [truncate] = dataFsSetup("xfs-prjquota", dirs, "container");
    assert.deepEqual(truncate, ["truncate", ["--size", "64G", "--", "/disk/data-fs.img"]]);
  });

  it("is removed by the root cleanup: a nested mount and a loop backed below the root", () => {
    const procMounts = [
      `/dev/loop7 ${dirs.servers} xfs rw,relatime,prjquota 0 0`,
      `/dev/loop8 ${dirs.servers}/srv_1 ext4 rw 0 0`,
    ].join("\n");
    assert.deepEqual(unmountPlan(procMounts, dirs).nested, [`${dirs.servers}/srv_1`, dirs.servers]);
    assert.deepEqual(loopsUnderRoot(`/dev/loop7 ${dataFsImage(dirs, "sudo")}\n`, dirs), [
      "/dev/loop7",
    ]);
  });
});

describe("usernsRemapFrom", () => {
  it("finds name=userns among Docker's security options", () => {
    assert.equal(
      usernsRemapFrom([
        "name=apparmor",
        "name=seccomp,profile=builtin",
        "name=userns",
        "name=cgroupns",
      ]),
      true,
    );
    assert.equal(usernsRemapFrom(["name=apparmor", "name=seccomp,profile=builtin"]), false);
    assert.equal(usernsRemapFrom([]), false);
    assert.equal(usernsRemapFrom(["name=usernsx"]), false);
  });
});

describe("expectedQuotaMode (SPEC-0004 D3)", () => {
  it("is hard only on a project-quota filesystem with userns-remap", () => {
    assert.equal(expectedQuotaMode("xfs-prjquota", true), "project_quota");
    assert.equal(expectedQuotaMode("ext4-project", true), "project_quota");
    assert.equal(expectedQuotaMode("xfs-prjquota", false), "project_quota_without_userns");
    assert.equal(expectedQuotaMode("ext4-project", false), "project_quota_without_userns");
  });
  it("is measured without the project feature, with or without userns-remap", () => {
    assert.equal(expectedQuotaMode("ext4-noproject", true), "measured");
    assert.equal(expectedQuotaMode("ext4-noproject", false), "measured");
  });
  it("is not chosen by the harness for the default tier", () => {
    assert.equal(expectedQuotaMode("default", true), undefined);
  });
});
