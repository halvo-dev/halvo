// The second node of `task e2e:transfers` (SPEC-0011 D40, D43; TASK-0110).
//
// The pure decisions (names, argv, subnet, directories) are in
// harness/node.ts; this module runs them: it builds the linux halvod and
// nodenet, the second node's image (node/dind.Dockerfile), the run's bridge,
// the privileged docker:dind container with its own dockerd and root volume,
// loads the two test images into the inner dockerd, writes the data-path
// certificate, starts the relays and, after the M1 flow, enrolls and starts
// halvod there. Every root command runs in the owned container through
// `docker exec`, never through a shell. The teardown removes the inner
// containers, the volume mounts and loop devices below the second node's
// root, then the container, its bridge and its volume.

import { spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { buildNodeHalvod, TEST_INSTALLER_IMAGE, TEST_SERVER_IMAGE } from "./daemon.ts";
import {
  bridgeOctetFree,
  loopsUnderRoot,
  NODE_BIN_DIR,
  NODENET_NAME,
  type Node2Run,
  node2Exited,
  node2KillArgs,
  rootArgv,
  SECOND_NODE_CERT,
  SECOND_NODE_CONTROL_DIR,
  SECOND_NODE_DATA_PORT,
  SECOND_NODE_DECOY,
  SECOND_NODE_DOCKERFILE,
  SECOND_NODE_IMAGE,
  SECOND_NODE_LISTEN,
  SECOND_NODE_MOUNT_ROOT,
  type SecondNodeNames,
  type SecondNodeNet,
  secondNodeContainerArgv,
  secondNodeDirs,
  secondNodeNames,
  secondNodeNet,
  secondNodeRunArgs,
  secondNodeSetup,
  unmountPlan,
} from "./node.ts";
import { capture, run, start } from "./proc.ts";
import {
  type DaemonDirs,
  E2E_DIR,
  LOGS_DIR,
  type RunState,
  runDir,
  updateState,
} from "./run-state.ts";
import { StopWaiting, waitFor } from "./wait.ts";

export const TRANSFERS_ENV = "HALVO_E2E_TRANSFERS";

/** `task e2e:transfers` sets exactly HALVO_E2E_TRANSFERS=1. */
export function transfersFromEnv(env: NodeJS.ProcessEnv = process.env): boolean {
  return env[TRANSFERS_ENV] === "1";
}

export type RelayName = "link" | "data" | "decoy";

export interface SecondNode {
  names: SecondNodeNames;
  net: SecondNodeNet;
  dirs: DaemonDirs;
  /** Host path of the linux binaries (halvod, nodenet, restic), mounted at /opt/halvo. */
  binDir: string;
  /** The node's data-path base URL the panel stores (D28). */
  publicURL: string;
  /** The relay on the first node: <bridge gateway>:<port> → the panel. */
  hostRelay: { listen: string; control: string };
  /** SHA-256 of the current data-path certificate's SPKI, hex (D40). */
  spki: string;
  nodeId?: string;
}

/** The fixture file the read-only mount exposes (T-X02). */
export const MOUNT_FIXTURE = { dir: `${SECOND_NODE_MOUNT_ROOT}/ro`, name: "hello.txt" };
export const MOUNT_FIXTURE_CONTENT = "halvo read-only mount fixture\n";

const control = (name: RelayName) => `${SECOND_NODE_CONTROL_DIR}/${name}.sock`;
const nodenet = `${NODE_BIN_DIR}/${NODENET_NAME}`;

export function secondNode(state: RunState): SecondNode {
  if (state.secondNode === undefined) {
    throw new Error("the global setup did not prepare the second node (HALVO_E2E_TRANSFERS=1)");
  }
  return state.secondNode;
}

/** `docker exec <second node> <command> <args>` as root; never a shell. */
export function inNode2(
  n: SecondNode,
  command: string,
  args: readonly string[],
  log: string,
  timeoutMs = 60_000,
): Promise<void> {
  return run("docker", ["exec", n.names.container, command, ...args], { log, timeoutMs });
}

export function captureNode2(
  n: SecondNode,
  command: string,
  args: readonly string[],
  log: string,
  timeoutMs = 60_000,
): Promise<string> {
  return capture("docker", ["exec", n.names.container, command, ...args], { log, timeoutMs });
}

/** Exit status and output of a command in the second node (for an expected failure). */
export function tryNode2(
  n: SecondNode,
  command: string,
  args: readonly string[],
): Promise<{ code: number; output: string; stdout: string; stderr: string }> {
  return new Promise((resolve, reject) => {
    const child = spawn("docker", ["exec", n.names.container, command, ...args], {
      stdio: ["ignore", "pipe", "pipe"],
      shell: false,
    });
    let output = "";
    let stdout = "";
    let stderr = "";
    child.stdout.setEncoding("utf8").on("data", (c: string) => {
      output += c;
      stdout += c;
    });
    child.stderr.setEncoding("utf8").on("data", (c: string) => {
      output += c;
      stderr += c;
    });
    const timer = setTimeout(() => child.kill("SIGKILL"), 60_000);
    child.on("error", (err) => {
      clearTimeout(timer);
      reject(err);
    });
    // "close", not "exit": see capture.
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code: code ?? -1, output, stdout, stderr });
    });
  });
}

/** `docker save … | docker exec -i <node> docker load`, without a shell. */
function loadImages(container: string, images: readonly string[]): Promise<void> {
  mkdirSync(LOGS_DIR, { recursive: true });
  const fd = openSync(join(LOGS_DIR, "node2-images.log"), "a", 0o600);
  return new Promise((resolve, reject) => {
    const save = spawn("docker", ["save", ...images], { stdio: ["ignore", "pipe", fd] });
    const load = spawn("docker", ["exec", "-i", container, "docker", "load"], {
      stdio: ["pipe", fd, fd],
    });
    if (save.stdout === null || load.stdin === null) {
      closeSync(fd);
      reject(new Error("docker save/load without pipes"));
      return;
    }
    save.stdout.pipe(load.stdin);
    let saved: number | null = null;
    const timer = setTimeout(() => {
      save.kill("SIGKILL");
      load.kill("SIGKILL");
    }, 10 * 60_000);
    save.on("exit", (code) => {
      saved = code;
    });
    load.on("error", reject);
    save.on("error", reject);
    load.on("exit", (code) => {
      clearTimeout(timer);
      closeSync(fd);
      if (code === 0 && saved === 0) resolve();
      else
        reject(new Error("loading the test images into the second node failed (node2-images.log)"));
    });
  });
}

/** A free 192.168.<100–239>.0/24 bridge for the run (retried on a pool overlap). */
async function createBridge(
  state: RunState,
  names: SecondNodeNames,
  runId: string,
): Promise<SecondNodeNet> {
  // The first node's routes (the host's in sudo mode, the Docker VM's in
  // container mode): a bridge must not shadow a LAN the node sits in.
  const [program, argv] = rootArgv(state.node, "ip", ["-4", "route", "show"]);
  const routes = await capture(program, argv, { log: "node2.log", timeoutMs: 30_000 });
  const start = 100 + (Number.parseInt(runId.slice(0, 2), 16) % 140);
  for (let i = 0; i < 140; i++) {
    const octet = 100 + ((start - 100 + i) % 140);
    if (!bridgeOctetFree(octet, routes)) continue;
    const net = secondNodeNet(octet);
    try {
      await run(
        "docker",
        [
          "network",
          "create",
          "--driver",
          "bridge",
          "--subnet",
          net.subnet,
          "--gateway",
          net.gateway,
          "--label",
          `halvo.e2e_run=${runId}`,
          names.network,
        ],
        { log: "node2.log", timeoutMs: 60_000 },
      );
      return net;
    } catch {
      // The subnet overlaps another network or route: try the next one.
    }
  }
  throw new Error("no free 192.168.x.0/24 for the second node's bridge");
}

/**
 * Everything of the second node that needs no panel API: binaries, image,
 * bridge, container, inner dockerd, test images, certificate, mount fixture
 * and relays. Runs in the global setup once the panel port is known.
 */
export async function prepareSecondNode(
  state: RunState,
  runId: string,
  panelPort: number,
  hostRelayPort: number,
): Promise<SecondNode> {
  const names = secondNodeNames(runId);
  const binDir = await buildNodeHalvod(state.backupsEnabled, [
    [NODENET_NAME, "./test/e2e/tools/nodenet"],
  ]);
  await run(
    "docker",
    [
      "build",
      "--file",
      join(E2E_DIR, "node", SECOND_NODE_DOCKERFILE),
      "--tag",
      SECOND_NODE_IMAGE,
      join(E2E_DIR, "node"),
    ],
    { log: "build.log", timeoutMs: 15 * 60_000 },
  );
  const net = await createBridge(state, names, runId);
  const dirs = secondNodeDirs(runId);
  const hostRelay = {
    listen: `${net.gateway}:${hostRelayPort}`,
    control:
      state.node.mode === "sudo"
        ? join(runDir(), "node2-link.sock")
        : `/tmp/${names.container}-link.sock`,
  };
  const n: SecondNode = {
    names,
    net,
    dirs,
    binDir,
    publicURL: `https://${net.address}:${SECOND_NODE_DATA_PORT}`,
    hostRelay,
    spki: "",
  };
  // Recorded before the container starts, so the teardown removes whatever
  // of it exists.
  updateState((s) => {
    s.secondNode = n;
  });
  await run("docker", ["volume", "create", "--label", `halvo.e2e_run=${runId}`, names.volume], {
    log: "node2.log",
    timeoutMs: 60_000,
  });
  await run("docker", secondNodeContainerArgv(names, net, binDir, runId), {
    log: "node2.log",
    timeoutMs: 120_000,
  });
  await waitFor(
    "the second node's dockerd",
    async () => {
      await captureNode2(n, "docker", ["info", "--format", "{{.ServerVersion}}"], "node2.log");
      return true;
    },
    { timeoutMs: 120_000, intervalMs: 1000 },
  );
  for (const [command, args] of secondNodeSetup(dirs)) {
    await inNode2(n, command, args, "node2.log");
  }
  await loadImages(names.container, [TEST_SERVER_IMAGE, TEST_INSTALLER_IMAGE]);
  // T-X02: a root-owned file below the mount root, parents root 0755.
  const fixture = join(runDir(), MOUNT_FIXTURE.name);
  writeFileSync(fixture, MOUNT_FIXTURE_CONTENT, { mode: 0o644 });
  await run("docker", ["cp", "--", fixture, `${names.container}:${MOUNT_FIXTURE.dir}/`], {
    log: "node2.log",
    timeoutMs: 60_000,
  });
  await inNode2(
    n,
    "chown",
    ["0:0", "--", `${MOUNT_FIXTURE.dir}/${MOUNT_FIXTURE.name}`],
    "node2.log",
  );
  await inNode2(
    n,
    "chmod",
    ["0644", "--", `${MOUNT_FIXTURE.dir}/${MOUNT_FIXTURE.name}`],
    "node2.log",
  );
  n.spki = await rotateCertificate(n);
  // Relays: the link (inside → bridge gateway → panel), the data path and
  // the decoy, each a long-running `docker exec`; their PIDs are stopped by
  // the teardown, the processes themselves end with the container.
  const background = (args: string[], log: string) => {
    const svc = start("docker", ["exec", names.container, nodenet, ...args], { log });
    if (svc.child.pid !== undefined) {
      const pid = svc.child.pid;
      updateState((s) => s.pids.push(pid));
    }
  };
  background(
    [
      "relay",
      "-listen",
      `127.0.0.1:${panelPort}`,
      "-connect",
      hostRelay.listen,
      "-control",
      control("link"),
    ],
    "node2-relay-link.log",
  );
  background(
    [
      "relay",
      "-listen",
      `${net.address}:${SECOND_NODE_DATA_PORT}`,
      "-connect",
      SECOND_NODE_LISTEN,
      "-control",
      control("data"),
    ],
    "node2-relay-data.log",
  );
  background(
    ["decoy", "-listen", SECOND_NODE_DECOY, "-control", control("decoy")],
    "node2-decoy.log",
  );
  const [program, argv] =
    state.node.mode === "sudo"
      ? [
          join(binDir, NODENET_NAME),
          [
            "relay",
            "-listen",
            hostRelay.listen,
            "-connect",
            `127.0.0.1:${panelPort}`,
            "-control",
            hostRelay.control,
          ],
        ]
      : rootArgv(state.node, nodenet, [
          "relay",
          "-listen",
          hostRelay.listen,
          "-connect",
          `127.0.0.1:${panelPort}`,
          "-control",
          hostRelay.control,
        ]);
  const host = start(program, argv, { log: "node2-relay-host.log" });
  if (host.child.pid !== undefined) {
    const pid = host.child.pid;
    updateState((s) => s.pids.push(pid));
  }
  for (const name of ["link", "data", "decoy"] as const) {
    await waitFor(
      `the ${name} relay`,
      async () => (await relay(n, name, "stats")).startsWith("ok"),
      {
        timeoutMs: 30_000,
      },
    );
  }
  await waitFor(
    "the host relay",
    async () => (await hostRelayCtl(state, n, "stats")).startsWith("ok"),
    {
      timeoutMs: 30_000,
    },
  );
  updateState((s) => {
    s.secondNode = n;
  });
  return n;
}

/** A new data-path key and certificate in place; returns its pin (hex). */
export async function rotateCertificate(n: SecondNode): Promise<string> {
  const pin = (
    await captureNode2(
      n,
      nodenet,
      [
        "cert",
        "-dir",
        SECOND_NODE_CERT.slice(0, SECOND_NODE_CERT.lastIndexOf("/")),
        "-name",
        "data",
        "-ip",
        n.net.address,
      ],
      "node2.log",
    )
  ).trim();
  if (!/^[0-9a-f]{64}$/.test(pin)) throw new Error("nodenet cert printed no pin");
  return pin;
}

/** One control command of a relay inside the second node; returns its answer. */
export async function relay(n: SecondNode, name: RelayName, ...command: string[]): Promise<string> {
  return (
    await captureNode2(n, nodenet, ["ctl", "-control", control(name), ...command], "node2-ctl.log")
  ).trim();
}

/** One control command of the host relay on the first node. */
export async function hostRelayCtl(
  state: RunState,
  n: SecondNode,
  ...command: string[]
): Promise<string> {
  const args = ["ctl", "-control", n.hostRelay.control, ...command];
  const [program, argv] =
    state.node.mode === "sudo"
      ? [join(n.binDir, NODENET_NAME), args]
      : rootArgv(state.node, nodenet, args);
  return (await capture(program, argv, { log: "node2-ctl.log", timeoutMs: 30_000 })).trim();
}

/** `key=value` fields of a relay's `stats` answer. */
export function relayStats(answer: string): Record<string, number> {
  const out: Record<string, number> = {};
  for (const field of answer.split(/\s+/).slice(1)) {
    const [k, v] = field.split("=", 2);
    if (k !== undefined && v !== undefined && /^\d+$/.test(v)) out[k] = Number(v);
  }
  return out;
}

/** argv of `halvod enroll` in the second node, from the command the panel issued. */
export function enrollArgvNode2(command: string, panelURL: string, stateDir: string): string[] {
  const words = command.trim().split(/\s+/);
  const token = words[words.indexOf("--token") + 1];
  const panel = words[words.indexOf("--panel") + 1];
  if (
    words[1] !== "enroll" ||
    panel !== panelURL ||
    token === undefined ||
    !/^[A-Za-z0-9_:/.-]+$/.test(token)
  ) {
    throw new Error(
      "the enrollment command is not `halvod enroll --panel <this panel> --token <token>`",
    );
  }
  return ["enroll", "--panel", panelURL, "--token", token, "--state-dir", stateDir, "--dev"];
}

export function enrollNode2(n: SecondNode, enrollArgs: readonly string[]): Promise<void> {
  return inNode2(n, `${NODE_BIN_DIR}/halvod`, enrollArgs, "halvod-node2-enroll.log");
}

export function startNode2Daemon(state: RunState, n: SecondNode): void {
  const svc = start(
    "docker",
    [
      "exec",
      n.names.container,
      `${NODE_BIN_DIR}/halvod`,
      ...secondNodeRunArgs(n.dirs, state.containerUid, state.containerGid, [
        TEST_SERVER_IMAGE,
        TEST_INSTALLER_IMAGE,
      ]),
    ],
    { log: "halvod-node2.log" },
  );
  if (svc.child.pid !== undefined) {
    const pid = svc.child.pid;
    updateState((s) => s.pids.push(pid));
  }
  // docker exec returns with halvod's exit status: until then halvod is
  // starting or running (node2Alive); the status goes into a failure
  // message (the daemon's own last words are in halvod-node2.log). Each
  // start has its own record, so a late exit of an earlier run cannot
  // mark a newer one as exited.
  const current: Node2Run = {};
  node2Run = current;
  void svc.exited.then((code) => {
    current.exit = code;
    mkdirSync(LOGS_DIR, { recursive: true });
    writeFileSync(join(LOGS_DIR, "halvod-node2-exit.log"), `halvod run exited: ${code}\n`, {
      flag: "a",
    });
  });
}

/** This process's latest `halvod run` in the second node (undefined in a worker that did not start it). */
let node2Run: Node2Run | undefined;

/** The PID of halvod inside the second node, if it runs (one process, owned container). */
export async function node2DaemonPid(n: SecondNode): Promise<number | undefined> {
  const r = await tryNode2(n, "pidof", ["halvod"]);
  const pids = r.output
    .trim()
    .split(/\s+/)
    .filter((p) => /^\d+$/.test(p));
  if (r.code !== 0 || pids.length === 0) return undefined;
  if (pids.length > 1) throw new Error("more than one halvod in the second node");
  return Number(pids[0]);
}

export async function stopNode2Daemon(n: SecondNode): Promise<void> {
  const pid = await node2DaemonPid(n);
  if (pid === undefined) return;
  await inNode2(n, "kill", node2KillArgs("TERM", pid), "node2-stop.log").catch(() => undefined);
  await waitFor(
    "halvod in the second node to stop",
    async () => (await node2DaemonPid(n)) === undefined,
    {
      timeoutMs: 45_000,
    },
  ).catch(async () => {
    await inNode2(n, "kill", node2KillArgs("KILL", pid), "node2-stop.log").catch(() => undefined);
  });
}

/** The second node's daemon log so far (for waits on its own messages). */
export function node2Log(): string {
  try {
    return readFileSync(join(LOGS_DIR, "halvod-node2.log"), "utf8");
  } catch {
    return "";
  }
}

/** Fails a wait at once if halvod in the second node exited. */
export async function node2Alive(n: SecondNode): Promise<void> {
  // This process's own `docker exec` decides without a process lookup.
  const run = node2Run;
  const state = node2Exited(run, run === undefined ? await node2DaemonPid(n) : undefined);
  if (state.exited) {
    const ps = await tryNode2(n, "ps", ["-o", "pid,comm,args"]).catch(() => ({ output: "" }));
    writeFileSync(
      join(LOGS_DIR, "halvod-node2-exit.log"),
      `processes when halvod was missing:\n${ps.output}\n`,
      {
        flag: "a",
      },
    );
    throw new StopWaiting(
      `halvod in the second node exited (${state.status}); see artifacts/logs/halvod-node2.log and halvod-node2-exit.log`,
    );
  }
}

/**
 * Removes the second node: halvod, the inner containers, the mounts and
 * loop devices below its root (its loop devices are the host kernel's), then
 * the container with its anonymous volumes, the bridge and the root volume.
 * Every step runs even if an earlier one failed.
 */
export async function cleanupSecondNode(state: RunState): Promise<string[]> {
  const n = state.secondNode;
  if (n === undefined) return [];
  const errors: string[] = [];
  const attempt = async (what: string, fn: () => Promise<unknown>) => {
    try {
      await fn();
    } catch (err) {
      errors.push(`second node: ${what}: ${err instanceof Error ? err.message : String(err)}`);
    }
  };
  const log = "node2-cleanup.log";
  let exists = true; // when docker ps fails, try every in-container step anyway
  await attempt("find the container", async () => {
    exists =
      (
        await capture(
          "docker",
          ["ps", "--all", "--quiet", "--filter", `name=^${n.names.container}$`],
          { log, timeoutMs: 30_000 },
        )
      ).trim() !== "";
  });
  if (exists) {
    // The inner dockerd's own log, for a failed run's artifact.
    await attempt("save the second node's dockerd log", () =>
      run("docker", ["logs", "--timestamps", n.names.container], {
        log: "node2-dockerd.log",
        timeoutMs: 60_000,
      }),
    );
    await attempt("stop halvod", () => stopNode2Daemon(n));
    await attempt("remove the inner containers", async () => {
      const ids = (await captureNode2(n, "docker", ["ps", "--all", "--quiet"], log))
        .split("\n")
        .filter((l) => /^[0-9a-f]+$/.test(l.trim()));
      if (ids.length > 0)
        await inNode2(n, "docker", ["rm", "--force", "--volumes", ...ids], log, 120_000);
    });
    let plan = unmountPlan("", n.dirs);
    await attempt("read the mount table", async () => {
      plan = unmountPlan(await captureNode2(n, "cat", ["/proc/mounts"], log), n.dirs);
    });
    for (const mp of plan.nested) {
      await attempt(`unmount ${mp}`, () => inNode2(n, "umount", ["--", mp], log));
    }
    await attempt("unmount the staging mounts", async () => {
      const staging = (await captureNode2(n, "cat", ["/proc/mounts"], log))
        .split("\n")
        .map((l) => l.split(" ")[1] ?? "")
        .filter((mp) => mp.startsWith("/var/lib/halvod/mounts/"))
        .sort((a, b) => b.length - a.length);
      for (const mp of staging) await inNode2(n, "umount", ["--", mp], log);
    });
    await attempt("detach loop devices", async () => {
      const out = await captureNode2(
        n,
        "losetup",
        ["--list", "--noheadings", "--raw", "--output", "NAME,BACK-FILE"],
        log,
      );
      for (const device of loopsUnderRoot(out, n.dirs)) {
        await inNode2(n, "losetup", ["--detach", device], log);
      }
    });
    await attempt("remove the container", () =>
      run("docker", ["rm", "--force", "--volumes", "--", n.names.container], {
        log,
        timeoutMs: 120_000,
      }),
    );
  }
  await attempt("remove the bridge", () =>
    run("docker", ["network", "rm", "--", n.names.network], { log, timeoutMs: 60_000 }).catch(
      async (err: unknown) => {
        const left = await capture(
          "docker",
          ["network", "ls", "--quiet", "--filter", `name=^${n.names.network}$`],
          {
            log,
            timeoutMs: 30_000,
          },
        ).catch(() => "x");
        if (left.trim() !== "") throw err;
      },
    ),
  );
  await attempt("remove the root volume", () =>
    run("docker", ["volume", "rm", "--force", "--", n.names.volume], { log, timeoutMs: 60_000 }),
  );
  if (state.node.mode === "container") {
    await attempt("remove the host relay socket", () =>
      run(...rootArgv(state.node, "rm", ["-f", "--", n.hostRelay.control]), {
        log,
        timeoutMs: 30_000,
      }),
    );
  }
  return errors;
}
