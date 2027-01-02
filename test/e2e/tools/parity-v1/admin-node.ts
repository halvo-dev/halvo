// TASK-0610: what the parity-v1-admin-*.spec.ts files do on the node itself:
// look at a container as Docker sees it, run the `halvo` command line, and
// start the daemon with a listener that the panel may move. Everything about
// servers and sessions is shared with the owner specs (stack.ts).

import { execFile } from "node:child_process";
import { join } from "node:path";
import { daemonRunArgs, stopDaemon } from "../../harness/daemon.ts";
import { expect, type Session } from "../../harness/fixtures.ts";
import { ok } from "../../harness/network.ts";
import { rootArgv } from "../../harness/node.ts";
import { capture, run, start } from "../../harness/proc.ts";
import {
  BIN_DIR,
  E2E_DIR,
  readState,
  runDir,
  secretValue,
  updateState,
} from "../../harness/run-state.ts";
import { runningContainers, SHELL_IMAGE } from "../../harness/v113.ts";
import { nodeId, type Schemas, url } from "./stack.ts";

export const nodePath = () => `/api/application/nodes/${nodeId()}`;

/** The parts of `docker inspect` that the specs compare. */
export interface Inspected {
  Id: string;
  Config: { Labels: Record<string, string> };
  HostConfig: {
    Memory: number;
    MemorySwap: number;
    PidsLimit: number;
    Dns: string[];
    Tmpfs: Record<string, string>;
  };
}

/** The one container of a running server. */
export async function inspectServer(id: string): Promise<Inspected> {
  const containers = await runningContainers(id);
  expect(containers, `running containers of ${id}`).toHaveLength(1);
  const out = await capture("docker", ["inspect", "--type", "container", "--", ...containers], {
    log: "admin-parity-docker.log",
    timeoutMs: 30_000,
  });
  return (JSON.parse(out) as Inspected[])[0] as Inspected;
}

/**
 * `halvo <args>` as the operator runs it next to the panel, with its key file. The exit
 * code belongs to the answer: a refused server is not a harness error. The
 * options of the harness come first, because Go reads none after an argument.
 */
export function halvo(
  args: readonly string[],
): Promise<{ code: number; lines: string[]; errors: string }> {
  const env = {
    ...process.env,
    HALVO_DATABASE_URL: secretValue("database-url"),
    HALVO_PUBLIC_URL: readState().panelURL,
  };
  return new Promise((resolve, reject) => {
    execFile(
      join(BIN_DIR, "halvo"),
      [
        ...args.slice(0, 2),
        "--dev",
        "--master-key-file",
        join(runDir(), "master.key"),
        ...args.slice(2),
      ],
      { env, timeout: 60_000 },
      (err, stdout, stderr) => {
        const code = err === null ? 0 : err.code;
        if (typeof code !== "number") {
          reject(new Error(`halvo ${args.slice(0, 2).join(" ")} did not end by itself`));
          return;
        }
        resolve({ code, lines: stdout.split("\n").filter((l) => l !== ""), errors: stderr });
      },
    );
  });
}

/** The daemon settings of the node as the panel shows them. */
export const daemonSettings = (admin: Session) =>
  ok<Schemas["NodeDaemonSettings"]>(admin.page, url(), "GET", `${nodePath()}/daemon-settings`, 200);

/** The same, once the node answered the last change of its settings with `status`. */
export async function settingsAnswered(
  admin: Session,
  status: Schemas["NodeDaemonSettings"]["status"],
): Promise<Schemas["NodeDaemonSettings"]> {
  let settings: Schemas["NodeDaemonSettings"] | undefined;
  await expect
    .poll(
      async () => {
        settings = await daemonSettings(admin);
        return settings.status;
      },
      { message: `the node answers ${status}`, timeout: 60_000, intervals: [250, 500, 1000] },
    )
    .toBe(status);
  return settings as Schemas["NodeDaemonSettings"];
}

/** Changes settings of the node; the four of its resources have to go along. */
export async function changeNode(
  admin: Session,
  change: Partial<Schemas["NodeSettingsUpdate"]>,
): Promise<void> {
  const s = (await node(admin)).settings as Schemas["NodeSettings"];
  await ok(admin.page, url(), "PATCH", nodePath(), 200, {
    disk_overallocation_percent: s.disk_overallocation_percent,
    memory_overallocation_percent: s.memory_overallocation_percent,
    reserved_shared_cores: s.reserved_shared_cores,
    memory_reserve_mib: s.memory_reserve_mib,
    ...change,
  });
}

export const node = (admin: Session) =>
  ok<Schemas["Node"]>(admin.page, url(), "GET", nodePath(), 200);

/** The image of the shell mode servers, which only `restartDaemon` with `shellImage` allows. */
export const buildShellImage = () =>
  run("docker", ["build", "--tag", SHELL_IMAGE, join(E2E_DIR, "images", "shell")], {
    log: "build.log",
    timeoutMs: 5 * 60_000,
  });

export interface DaemonChange {
  /** Leaves --sftp-listen out: the flag locks the setting for the panel. */
  sftpByPanel?: boolean;
  /** The operator also allows the image of the shell mode servers. */
  shellImage?: boolean;
  /** The data path with this certificate (node-address.ts). */
  tls?: { cert: string; key: string };
  /** Certificates the daemon trusts like those of the system, a PEM file on the node. */
  trust?: string;
}

/** The build tags of the run's halvod, as the Go toolchain recorded them in the binary. */
export async function daemonBuildTags(): Promise<string[]> {
  const { node } = readState();
  const opts = { log: "admin-parity-build.log", timeoutMs: 60_000 };
  let path = node.halvod;
  if (node.container !== undefined) {
    path = join(runDir(), "halvod-of-the-node");
    await run("docker", ["cp", `${node.container}:${node.halvod}`, path], opts);
  }
  const info = await capture("go", ["version", "-m", path], opts);
  expect(info, "the build information of halvod").toMatch(/^\tpath\t\S+\/cmd\/halvod$/m);
  return /^\tbuild\t-tags=(.*)$/m.exec(info)?.[1]?.split(",") ?? [];
}

/**
 * Starts the daemon of the run again, by default as the suite started it, and
 * resolves once the panel hears from the new process.
 */
export async function restartDaemon(admin: Session, change: DaemonChange = {}): Promise<void> {
  const state = readState();
  await stopDaemon(state);
  const args = daemonRunArgs(state);
  if (change.sftpByPanel === true) {
    const at = args.indexOf("--sftp-listen");
    if (at < 0) throw new Error("the run's daemon has no --sftp-listen");
    args.splice(at, 2);
  }
  if (change.shellImage === true) args.push("--allowed-image", SHELL_IMAGE);
  if (change.tls !== undefined) {
    args.push("--tls-cert", change.tls.cert, "--tls-key", change.tls.key);
  }
  const since = Date.now();
  // Go's own variable for the system's certificates; the daemon has no setting for them.
  const [program, argv] =
    change.trust === undefined
      ? rootArgv(state.node, state.node.halvod, args)
      : rootArgv(state.node, "env", [`SSL_CERT_FILE=${change.trust}`, state.node.halvod, ...args]);
  const { child } = start(program, argv, { log: "halvod-run.log" });
  const { pid } = child;
  if (pid === undefined) throw new Error("halvod run did not start");
  updateState((s) => {
    s.daemonPid = pid;
  });
  await expect
    .poll(
      async () => {
        if (child.exitCode !== null) throw new Error("halvod ended, see halvod-run.log");
        const { status, last_seen_at: seen } = await node(admin);
        return status === "online" && Date.parse(seen ?? "") >= since;
      },
      { message: "the node is online again", timeout: 60_000, intervals: [250, 500, 1000] },
    )
    .toBe(true);
}
