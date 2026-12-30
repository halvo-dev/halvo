// The daemon as root (SPEC-0002 AC-40, TASK-0020, TASK-0027).
//
// From SPEC-0002 on, halvod needs root on the node: loop-mounted volumes
// (D20), the nftables table of the Halvo bridge (D14) and volume ownership
// (D37). The harness itself stays an unprivileged user (its UID is the
// container UID, SPEC-0001 D15) and runs only halvod and the cleanup as root,
// never through a shell: through `sudo -n` on Linux, or through `docker exec`
// in the privileged node container on macOS (harness/node.ts). Everything
// root creates lives below one run-specific directory, which the teardown
// removes after unmounting the volumes and detaching their loop devices.
//
// No security feature is turned off: the daemon runs with its defaults plus
// the two local test images as exact, local-only images (D15) and `--dev`.

import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { dataFsSetup } from "./datafs.ts";
import {
  loopsUnderRoot,
  NODE_BACKUP_WORK_DIR,
  NODE_BIN_DIR,
  NODE_IMAGE,
  NODE_PORT_PROBE_NAME,
  nodeContainerArgv,
  nodeHost,
  nodeMode,
  nodeRootSetup,
  ROOT_PREFIX,
  rootArgv,
  rootBase,
  unmountPlan,
} from "./node.ts";
import { capture, run, type Service, start } from "./proc.ts";
import {
  BIN_DIR,
  type DaemonDirs,
  E2E_DIR,
  LOGS_DIR,
  type NodeHost,
  REPO_ROOT,
  type RunState,
  runDir,
} from "./run-state.ts";
import { MV } from "./macvlan.ts";
import { removeCustomNetwork, v113Args } from "./v113.ts";
import { waitFor } from "./wait.ts";

export { daemonDirs, ROOT_BASE_ENV } from "./node.ts";

export const TEST_SERVER_IMAGE = "halvo/test-server:m1";
export const TEST_INSTALLER_IMAGE = "halvo/test-installer:m2";

export const HALVOD = join(BIN_DIR, "halvod");

/** The node of this run: mode from the host (harness/node.ts), names from the run ID. */
export function newNode(runId: string): NodeHost {
  return nodeHost(nodeMode(), runId, HALVOD);
}

/** Runs `command args` as root on the node (sudo or the node container). */
export function asRoot(
  node: NodeHost,
  command: string,
  args: readonly string[],
  log: string,
  timeoutMs = 60_000,
): Promise<void> {
  const [program, argv] = rootArgv(node, command, args);
  return run(program, argv, { log, timeoutMs });
}

function asRootCapture(
  node: NodeHost,
  command: string,
  args: readonly string[],
  log: string,
): Promise<string> {
  const [program, argv] = rootArgv(node, command, args);
  return capture(program, argv, { log, timeoutMs: 60_000 });
}

/** Fails early, with the reason, on a host that cannot run the SPEC-0002 suites. */
export async function checkRootHost(node: NodeHost): Promise<void> {
  if (node.mode === "container") {
    const info = await capture("docker", ["info", "--format", "{{.OSType}}|{{.OperatingSystem}}"], {
      log: "node-check.log",
      timeoutMs: 30_000,
    }).catch(() => "");
    const [osType, operatingSystem = ""] = info.trim().split("|", 2);
    if (osType !== "linux") {
      throw new Error(
        "the container node mode needs a Linux Docker engine (`docker info` failed or is not Linux)",
      );
    }
    // OrbStack forwards loopback ports between macOS and host-network
    // containers in both directions; the panel URL and the daemon listener
    // depend on that.
    if (process.platform === "darwin" && !/orbstack/i.test(operatingSystem)) {
      throw new Error(
        `the container node mode on macOS needs OrbStack as the Docker engine, not ${JSON.stringify(operatingSystem)}`,
      );
    }
    return;
  }
  if (process.platform !== "linux") {
    throw new Error(
      "the SPEC-0002 E2E suites need a Linux host: halvod runs as root with loop volumes and " +
        "nftables (SPEC-0002 D20, D14, § Setup); run them on Linux or in CI",
    );
  }
  try {
    await run("sudo", ["-n", "true"], { log: "sudo-check.log", timeoutMs: 15_000 });
  } catch {
    throw new Error(
      "`sudo -n true` failed: the harness runs halvod as root through passwordless sudo " +
        "(SPEC-0002 AC-40); allow it for this user or run in CI",
    );
  }
}

/**
 * The linux halvod for the node container, built for the Docker engine's
 * architecture; `extra` adds binaries to the same directory (SPEC-0011
 * D43: nodenet for the second node of `task e2e:transfers`).
 */
export async function buildNodeHalvod(
  backupsEnabled = false,
  extra: ReadonlyArray<readonly [string, string]> = [],
): Promise<string> {
  const arch = (
    await capture("docker", ["version", "--format", "{{.Server.Arch}}"], {
      log: "build.log",
      timeoutMs: 30_000,
    })
  ).trim();
  if (!/^[a-z0-9]+$/.test(arch)) {
    throw new Error(`unexpected Docker server architecture ${JSON.stringify(arch)}`);
  }
  const dir = join(BIN_DIR, `linux-${arch}`);
  mkdirSync(dir, { recursive: true });
  const builds: Array<readonly [string, string]> = [
    ["halvod", "./cmd/halvod"],
    // SPEC-0005 AC-36: the port probe runs in the node container, where the
    // published loopback allocations are (harness/network.ts).
    [NODE_PORT_PROBE_NAME, "./test/e2e/tools/portprobe"],
  ];
  if (backupsEnabled)
    builds.push(["halvo", "./cmd/halvo"], ["e2e-backuppanel", "./test/e2e/tools/backuppanel"]);
  builds.push(...extra);
  for (const [out, pkg] of builds) {
    await run("go", ["build", "-trimpath", "-o", join(dir, out), pkg], {
      cwd: REPO_ROOT,
      env: { ...process.env, GOOS: "linux", GOARCH: arch, CGO_ENABLED: "0" },
      log: "build.log",
      timeoutMs: 15 * 60_000,
    });
  }
  // Every daemon startup verifies restic, including suites without backups.
  await run("go", ["run", "./tools/binaries", "fetch", "-platform", `linux/${arch}`, "-dir", dir], {
    cwd: REPO_ROOT,
    log: "backup-binaries.log",
    timeoutMs: 15 * 60_000,
  });
  return dir;
}

/**
 * Prepares the node before the daemon runs. sudo: only the run's root
 * directory (halvod creates and checks its own directories). Container: the
 * linux halvod, the node image, the node container and the run's ext4 root.
 */
export async function prepareNode(state: RunState, runId: string): Promise<void> {
  const node = state.node;
  const dirs = state.daemonDirs;
  if (node.mode === "sudo") {
    await run("go", ["run", "./tools/binaries", "fetch"], {
      cwd: REPO_ROOT,
      log: "backup-binaries.log",
      timeoutMs: 15 * 60_000,
    });
    await asRoot(
      node,
      "install",
      ["-d", "-m", "0700", "-o", "root", "-g", "root", "--", dirs.root],
      "daemon-dirs.log",
    );
    // halvod (root) runs only a pinned binary that root owns in a directory
    // root owns (internal/shared/binaries trustedOwnerMode); the fetched
    // copy belongs to the runner, so root installs its own below the root.
    await asRoot(
      node,
      "install",
      ["-d", "-m", "0755", "-o", "root", "-g", "root", "--", sudoResticDir(dirs)],
      "daemon-dirs.log",
    );
    await asRoot(
      node,
      "install",
      [
        "-m",
        "0755",
        "-o",
        "root",
        "-g",
        "root",
        "--",
        join(REPO_ROOT, ".cache/binaries/restic"),
        join(sudoResticDir(dirs), "restic"),
      ],
      "daemon-dirs.log",
    );
    await prepareDataFs(state);
    return;
  }
  const halvodDir = await buildNodeHalvod(state.backupsEnabled);
  await run("docker", ["build", "--tag", NODE_IMAGE, join(E2E_DIR, "node")], {
    log: "build.log",
    timeoutMs: 15 * 60_000,
  });
  await run(
    "docker",
    ["volume", "create", "--label", `halvo.e2e_run=${runId}`, node.diskVolume ?? ""],
    {
      log: "node.log",
      timeoutMs: 60_000,
    },
  );
  await run(
    "docker",
    nodeContainerArgv(
      node,
      rootBase(),
      halvodDir,
      runId,
      state.backupsEnabled ? runDir() : undefined,
    ),
    {
      log: "node.log",
      timeoutMs: 120_000,
    },
  );
  for (const [command, args] of nodeRootSetup(dirs)) {
    await asRoot(node, command, args, "daemon-dirs.log", 120_000);
  }
  if (state.backupsEnabled) {
    await asRoot(
      node,
      "install",
      [
        "-d",
        "-m",
        "0700",
        "-o",
        String(state.containerUid),
        "-g",
        String(state.containerGid),
        "--",
        NODE_BACKUP_WORK_DIR,
      ],
      "backup-fixture.log",
    );
  }
  await prepareDataFs(state);
}

/**
 * Creates and mounts the run's data filesystem at `--servers-dir` (SPEC-0004
 * D37, harness/datafs.ts); nothing for the default tier. The root cleanup
 * removes it: a nested mountpoint, a loop device backed below the root.
 */
async function prepareDataFs(state: RunState): Promise<void> {
  for (const [command, args] of dataFsSetup(state.dataFs, state.daemonDirs, state.node.mode)) {
    await asRoot(state.node, command, args, "daemon-dirs.log", 120_000);
  }
}

/** Sudo mode: the root-owned directory of the daemon's verified restic copy. */
export const sudoResticDir = (dirs: DaemonDirs): string => join(dirs.root, "bin");

/** Flags of `halvod run` for the run (SPEC-0002 § CLI). */
export function daemonRunArgs(state: RunState): string[] {
  const d = state.daemonDirs;
  return [
    "run",
    "--state-dir",
    d.state,
    "--listen",
    state.daemonListen,
    // SPEC-0003 § 5.1: SFTP on loopback only, like the data path in --dev.
    // Without the flag that is the default of --dev, and the panel may change it.
    ...(state.v113 === undefined ? ["--sftp-listen", state.sftpListen] : []),
    "--container-uid",
    String(state.containerUid),
    "--container-gid",
    String(state.containerGid),
    "--volume-dir",
    d.volumes,
    "--servers-dir",
    d.servers,
    "--install-log-dir",
    d.installLogs,
    "--restic-path",
    state.node.mode === "container" ? `${NODE_BIN_DIR}/restic` : join(sudoResticDir(d), "restic"),
    "--backups-dir",
    join(d.root, "backups"),
    // D15: exact images are local-only and never pulled; the online suite
    // additionally pulls through the default prefixes of D46.
    "--allowed-image",
    TEST_SERVER_IMAGE,
    "--allowed-image",
    TEST_INSTALLER_IMAGE,
    // SPEC-0013 D1 (TASK-0126): macvlan exists only with this daemon flag;
    // only the network suite sets it, on the D29 veth parent.
    ...(state.network === true ? ["--macvlan-parent", MV.parent] : []),
    ...(state.v113 === undefined ? [] : v113Args(state, state.v113)),
    "--dev",
  ];
}

export function startDaemon(state: RunState): Service {
  // SPEC-0014 D39 (TASK-0138): the parity suite's pull test origin comes
  // from the run state, not from whatever environment the worker inherited.
  const env =
    state.pullOrigin === undefined
      ? process.env
      : { ...process.env, HALVO_PULL_TEST_ORIGINS: state.pullOrigin };
  const [program, argv] = rootArgv(state.node, state.node.halvod, daemonRunArgs(state), env);
  return start(program, argv, { log: "halvod-run.log" });
}

export function enrollDaemon(state: RunState, enrollArgs: readonly string[]): Promise<void> {
  return asRoot(state.node, state.node.halvod, enrollArgs, "halvod-enroll.log");
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    // EPERM: the process exists but belongs to root.
    return (err as NodeJS.ErrnoException).code === "EPERM";
  }
}

/**
 * Parse only the process inventory of this run's owned node container and
 * return the single process whose command is exactly `command`.
 */
export function ownedContainerPid(inventory: string, command: string): number | undefined {
  const matches = inventory
    .split("\n")
    .map((line) => /^\s*(\d+)\s+(\S+)\s*$/.exec(line))
    .filter((match) => match !== null && match[2] === command);
  if (matches.length > 1) throw new Error(`ambiguous owned ${command} process inventory`);
  if (matches.length === 0) return undefined;
  const pid = Number(matches[0]?.[1]);
  if (!Number.isSafeInteger(pid) || pid < 1) throw new Error(`invalid owned ${command} PID`);
  return pid;
}

export const daemonContainerPid = (inventory: string) => ownedContainerPid(inventory, "halvod");

/**
 * Stops only the owned daemon PID; docker exec does not relay signals.
 * Re-read the owned container inventory before escalation after 30 seconds.
 */
export async function stopDaemon(state: RunState): Promise<void> {
  const pid = state.daemonPid;
  if (pid === undefined || !alive(pid)) return;
  const node = state.node;
  async function signalOwned(signal: "TERM" | "KILL") {
    let target = pid;
    if (node.mode === "container") {
      if (node.container === undefined) throw new Error("missing owned node container");
      target = daemonContainerPid(
        await capture("docker", ["top", node.container, "-eo", "pid,comm"], {
          log: "daemon-stop.log",
          timeoutMs: 15_000,
        }),
      );
    }
    if (target !== undefined)
      await asRoot(node, "kill", ["-s", signal, "--", String(target)], "daemon-stop.log");
  }
  await signalOwned("TERM").catch(() => undefined);
  try {
    await waitFor("halvod to stop", async () => !alive(pid), { timeoutMs: 30_000 });
  } catch {
    await signalOwned("KILL").catch(() => undefined);
    if (node.mode === "container" && alive(pid)) process.kill(pid, "SIGKILL");
  }
}

/**
 * The daemon's warnings and errors about one server (or one of its
 * commands) so far, for a failure message: the panel only sees a problem
 * type such as runtime_failed, the cause is in the daemon log (SPEC-0001,
 * Docker errors only in the daemon log).
 */
export function daemonProblems(...ids: string[]): string {
  let log: string;
  try {
    log = readFileSync(join(LOGS_DIR, "halvod-run.log"), "utf8");
  } catch {
    return "(no daemon log)";
  }
  const lines = log
    .split("\n")
    .filter((l) => /"level":"(WARN|ERROR)"/.test(l) && ids.some((id) => l.includes(`"${id}"`)))
    .slice(-5);
  return lines.length === 0 ? "(no daemon warnings)" : lines.join("\n");
}

export const INSTALL_LOGS_COPY = join(LOGS_DIR, "install-logs");

/**
 * Copies the daemon's install logs (root, 0600, D13) into artifacts/logs so
 * the artifact scan reads them unredacted by the harness: a hidden value the
 * daemon failed to redact fails the run (D41, AC-43). Returns the file count.
 */
export async function copyInstallLogs(state: RunState): Promise<number> {
  const log = "install-logs-copy.log";
  const node = state.node;
  const listing = await asRootCapture(
    node,
    "find",
    [state.daemonDirs.root, "-maxdepth", "1", "-name", "install-logs"],
    log,
  );
  if (listing.trim() === "") {
    return 0;
  }
  if (node.mode === "sudo") {
    await asRoot(
      node,
      "cp",
      ["-R", "-T", "--", state.daemonDirs.installLogs, INSTALL_LOGS_COPY],
      log,
    );
    await asRoot(
      node,
      "chown",
      ["-R", `${state.containerUid}:${state.containerGid}`, "--", INSTALL_LOGS_COPY],
      log,
    );
  } else {
    // docker cp writes the copy as the harness user.
    mkdirSync(INSTALL_LOGS_COPY, { recursive: true });
    await run(
      "docker",
      ["cp", "--", `${node.container}:${state.daemonDirs.installLogs}/.`, INSTALL_LOGS_COPY],
      { log, timeoutMs: 60_000 },
    );
  }
  const files = await capture("find", [INSTALL_LOGS_COPY, "-type", "f"], {
    log,
    timeoutMs: 30_000,
  });
  return files.split("\n").filter((l) => l.trim() !== "").length;
}

/** The node's mount table: the host's under sudo, the node container's in container mode. */
function nodeMounts(node: NodeHost, log: string): Promise<string> {
  if (node.mode === "sudo") {
    return Promise.resolve(readFileSync("/proc/mounts", "utf8"));
  }
  return asRootCapture(node, "cat", ["/proc/mounts"], log);
}

/**
 * Removes what root created for the run: volume mounts, loop devices, the
 * nftables table and Docker network of the Halvo bridge, the root directory
 * and, in container mode, the run's ext4 root, the node container and its
 * disk volume. Install logs are copied into artifacts/logs first (scanned
 * for hidden values, AC-43). Every step runs even if an earlier one failed.
 */
export async function cleanupRoot(state: RunState): Promise<string[]> {
  const dirs = state.daemonDirs;
  const node = state.node;
  if (!dirs.root.includes(ROOT_PREFIX)) {
    return [`refusing to clean up ${dirs.root}: not a harness directory`];
  }
  const errors: string[] = [];
  const attempt = async (what: string, fn: () => Promise<unknown>) => {
    try {
      await fn();
    } catch (err) {
      errors.push(`${what}: ${err instanceof Error ? err.message : String(err)}`);
    }
  };
  const log = "root-cleanup.log";

  if (node.mode === "container") {
    const exists = await capture(
      "docker",
      ["ps", "--quiet", "--filter", `name=^${node.container ?? ""}$`],
      { log, timeoutMs: 30_000 },
    ).catch(() => "");
    if (exists.trim() === "") {
      // The node container never started: nothing of the run is mounted.
      await run("docker", ["volume", "rm", "--force", node.diskVolume ?? ""], {
        log,
        timeoutMs: 60_000,
      }).catch(() => undefined);
      return errors;
    }
  }

  await attempt("copy install logs", () => copyInstallLogs(state));

  let plan = unmountPlan("", dirs);
  await attempt("read the mount table", async () => {
    plan = unmountPlan(await nodeMounts(node, log), dirs);
  });
  for (const mp of plan.nested) {
    await attempt(`unmount ${mp}`, () => asRoot(node, "umount", ["--", mp], log));
  }

  await attempt("detach loop devices", async () => {
    const out = await asRootCapture(
      node,
      "losetup",
      ["--list", "--noheadings", "--raw", "--output", "NAME,BACK-FILE"],
      log,
    );
    for (const device of loopsUnderRoot(out, dirs)) {
      await asRoot(node, "losetup", ["--detach", device], log);
    }
  });

  if (plan.root) {
    // After the volumes' loop devices are gone; their release is asynchronous.
    await attempt(`unmount ${dirs.root}`, () =>
      waitFor(
        `${dirs.root} to unmount`,
        () =>
          asRoot(node, "umount", ["--", dirs.root], log).then(
            () => true,
            () => false,
          ),
        { timeoutMs: 30_000 },
      ).catch(async (err: unknown) => {
        // What still holds the root, for the log: mounts and loop devices.
        await asRoot(node, "grep", ["-F", "--", dirs.root, "/proc/mounts"], log).catch(
          () => undefined,
        );
        await asRoot(node, "losetup", ["--list"], log).catch(() => undefined);
        // Open files and working directories below the root, by process.
        await asRoot(
          node,
          "find",
          ["/proc", "-maxdepth", "3", "-lname", `${dirs.root}*`, "-print"],
          log,
        ).catch(() => undefined);
        // Processes whose mount namespace still holds a mount below the root.
        const pids = (await asRootCapture(node, "ls", ["/proc"], log).catch(() => ""))
          .split("\n")
          .filter((p) => /^\d+$/.test(p));
        if (pids.length > 0) {
          const holders = await asRootCapture(
            node,
            "grep",
            ["-l", "-s", "-F", "--", `${dirs.root}/`, ...pids.map((p) => `/proc/${p}/mountinfo`)],
            log,
          ).catch(() => "");
          const held = holders
            .split("\n")
            .map((l) => /^\/proc\/(\d+)\//.exec(l)?.[1])
            .filter((p): p is string => p !== undefined);
          if (held.length > 0) {
            await asRoot(node, "ps", ["-o", "pid,ppid,args", "-p", held.join(",")], log).catch(
              () => undefined,
            );
          }
        }
        throw err;
      }),
    );
  }

  // The bridge and its table are per host; a later run recreates them.
  await asRoot(node, "nft", ["delete", "table", "inet", "halvo"], log).catch(() => undefined);
  await run("docker", ["network", "rm", "halvo"], { log, timeoutMs: 60_000 }).catch(
    () => undefined,
  );
  if (state.v113 !== undefined) {
    await attempt("remove the operator's Docker network", () => removeCustomNetwork(state));
  }

  await attempt(`remove ${dirs.root}`, () =>
    asRoot(node, "rm", ["-rf", "--one-file-system", "--", dirs.root], log),
  );
  if (node.mode === "container") {
    await attempt("remove the node container", () =>
      run("docker", ["rm", "--force", "--", node.container ?? ""], { log, timeoutMs: 60_000 }),
    );
    await attempt("remove the node disk volume", () =>
      run("docker", ["volume", "rm", "--force", "--", node.diskVolume ?? ""], {
        log,
        timeoutMs: 60_000,
      }),
    );
  }
  return errors;
}
