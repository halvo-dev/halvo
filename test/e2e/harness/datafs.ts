// The server data filesystem of an E2E run (SPEC-0004 AC-41, AC-42, D37;
// TASK-0036).
//
// SPEC-0004 puts every server on a bind-mounted data directory below
// `--servers-dir` with a kernel project quota, or measures usage where the
// filesystem cannot enforce one (ADR-0034, D3). The E2E tiers choose that
// filesystem with HALVO_E2E_DATA_FS:
//
// - `default` (unset): `--servers-dir` is a plain directory on the run's
//   root, as before SPEC-0004.
// - `xfs-prjquota`: a loop-backed XFS mounted `prjquota` (AC-41, hard mode
//   with Docker userns-remap on, `project_quota_without_userns` without).
// - `ext4-project`: ext4 with the `project` and `quota` features mounted
//   `prjquota` (the second hard-quota filesystem of D37).
// - `ext4-noproject`: ext4 without `project`, mounted without quota options
//   (AC-42, measured mode).
//
// Loop devices exist only in tests (D37). The root cleanup unmounts the data
// filesystem with the other mounts below the run's root. Its image lives
// below the root in the sudo mode (the cleanup detaches its loop device with
// the rest of the run) and on the node container's disk volume in the
// container mode: on the OrbStack VM the XFS superblock of a run with the M3
// flow outlived its unmount until the node container was removed, and an
// image below the root then kept the root busy. This module holds only the
// pure decisions; harness unit tests cover them without a Docker host.

import { join } from "node:path";
import { NODE_DISK_DIR } from "./node.ts";
import type { DaemonDirs, NodeMode } from "./run-state.ts";

export const DATA_FS_ENV = "HALVO_E2E_DATA_FS";

export const DATA_FS_KINDS = ["default", "xfs-prjquota", "ext4-project", "ext4-noproject"] as const;
export type DataFs = (typeof DATA_FS_KINDS)[number];

/** Sparse size of the data filesystem; only written blocks use disk. */
// The daemon admits the disk limits of every server against it (SPEC-0004 § 2),
// and one deterministic run creates about 20 servers.
export const DATA_FS_SIZE = "64G";

/** `SystemInfo.disk_quota_mode` values (contracts/proto, SPEC-0004 D3). */
export type QuotaMode = "project_quota" | "project_quota_without_userns" | "measured";

export function dataFsFromEnv(env: NodeJS.ProcessEnv = process.env): DataFs {
  const value = env[DATA_FS_ENV];
  if (value === undefined || value === "") {
    return "default";
  }
  if (!(DATA_FS_KINDS as readonly string[]).includes(value)) {
    throw new Error(
      `${DATA_FS_ENV} must be one of ${DATA_FS_KINDS.join(", ")}, not ${JSON.stringify(value)}`,
    );
  }
  return value as DataFs;
}

export function dataFsImage(dirs: DaemonDirs, mode: NodeMode): string {
  return mode === "container" ? join(NODE_DISK_DIR, "data-fs.img") : join(dirs.root, "data-fs.img");
}

/** The mkfs argv of a data filesystem kind; never a shell. */
function mkfs(kind: Exclude<DataFs, "default">, image: string): [string, string[]] {
  switch (kind) {
    case "xfs-prjquota":
      return ["mkfs.xfs", ["-q", "-f", "--", image]];
    case "ext4-project":
      return ["mkfs.ext4", ["-q", "-F", "-O", "project,quota", "--", image]];
    case "ext4-noproject":
      // mke2fs enables neither feature by default; "^" states it explicitly.
      return ["mkfs.ext4", ["-q", "-F", "-O", "^project,^quota", "--", image]];
  }
}

function mountOptions(kind: Exclude<DataFs, "default">): string {
  return kind === "ext4-noproject" ? "loop" : "loop,prjquota";
}

/**
 * The root commands that create and mount the data filesystem at
 * `--servers-dir`, after the run's root directory exists. Empty for
 * `default`, where halvod creates `--servers-dir` itself.
 */
export function dataFsSetup(kind: DataFs, dirs: DaemonDirs, mode: NodeMode): [string, string[]][] {
  if (kind === "default") {
    return [];
  }
  const image = dataFsImage(dirs, mode);
  return [
    ["truncate", ["--size", DATA_FS_SIZE, "--", image]],
    mkfs(kind, image),
    ["install", ["-d", "-m", "0700", "-o", "root", "-g", "root", "--", dirs.servers]],
    ["mount", ["-o", mountOptions(kind), "--", image, dirs.servers]],
    // The mounted filesystem's root replaces the directory's mode.
    ["chmod", ["0700", "--", dirs.servers]],
  ];
}

/** Whether `docker info` security options report userns-remap (as internal/daemon/idmap). */
export function usernsRemapFrom(securityOptions: readonly string[]): boolean {
  return securityOptions.some((o) => o.split(",").includes("name=userns"));
}

/**
 * The quota mode SPEC-0004 D3 requires of the daemon for a data filesystem
 * and Docker's userns-remap; undefined for `default`, whose filesystem the
 * harness does not choose.
 */
export function expectedQuotaMode(kind: DataFs, usernsRemap: boolean): QuotaMode | undefined {
  switch (kind) {
    case "default":
      return undefined;
    case "ext4-noproject":
      return "measured";
    case "xfs-prjquota":
    case "ext4-project":
      return usernsRemap ? "project_quota" : "project_quota_without_userns";
  }
}
