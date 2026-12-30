// Where halvod runs as root during an E2E run (TASK-0027).
//
// From SPEC-0002 on, halvod needs root on a Linux host: loop-mounted volumes
// (D20), the nftables table of the Halvo bridge (D14) and volume ownership
// (D37). Two node modes provide that:
//
// - `sudo` (default on Linux, CI): halvod and the root cleanup run natively
//   through `sudo -n`, never through a shell.
// - `container` (default on macOS): Docker runs in a Linux VM (OrbStack), so
//   the harness runs halvod in a privileged container of halvo/e2e-node:local
//   on that VM. The container shares the VM's host network (OrbStack forwards
//   loopback ports both ways, so the panel URL and the daemon listener stay
//   on 127.0.0.1), mounts the Docker socket, and binds the root base
//   (/var/tmp) with shared propagation, so the volume mounts halvod makes are
//   the paths dockerd bind-mounts into server containers. The run's root
//   directory is an ext4 filesystem on a loop image inside a run-specific
//   Docker volume (D35: ext4 or xfs, never tmpfs; the VM's own disk is
//   btrfs). The macOS host never runs sudo.
//
// This module holds only the pure decisions (mode, argv, cleanup order) so
// the harness unit tests cover them without a Docker host.

import { join, resolve, sep } from "node:path";
import type { DaemonDirs, NodeHost, NodeMode } from "./run-state.ts";

export const NODE_MODE_ENV = "HALVO_E2E_NODE";
/** Base directory of the root-owned daemon directories; must not be tmpfs (D35). */
export const ROOT_BASE_ENV = "HALVO_E2E_ROOT_BASE";
export const ROOT_PREFIX = "halvo-e2e-";
export const NODE_IMAGE = "halvo/e2e-node:local";
/** Where the container mode mounts the linux halvod build (read-only). */
export const NODE_BIN_DIR = "/opt/halvo";
/** Native Linux filesystem for gateway sockets and repositories. */
export const NODE_BACKUP_WORK_DIR = "/disk/backup-fixture";
export const NODE_HALVOD = `${NODE_BIN_DIR}/halvod`;
/** The port probe next to halvod in the node container (SPEC-0005 AC-36). */
export const NODE_PORT_PROBE_NAME = "e2e-portprobe";
export const NODE_PORT_PROBE = `${NODE_BIN_DIR}/${NODE_PORT_PROBE_NAME}`;
/** Where the container mode mounts the run's disk volume. */
export const NODE_DISK_DIR = "/disk";
export const NODE_DISK_IMAGE = `${NODE_DISK_DIR}/root.img`;
/** Sparse size of the run's ext4 root; only written blocks use VM disk. */
export const NODE_DISK_SIZE = "32G";

/**
 * Environment variables passed through sudo to halvod (sudo resets the
 * environment). HALVO_PULL_TEST_ORIGINS: the pull test origins of a
 * halvo_e2e daemon (SPEC-0014 D39, `task e2e:parity`); release builds ignore it.
 */
const PASSED_ENV = ["DOCKER_HOST", "DOCKER_CONFIG", "HALVO_PULL_TEST_ORIGINS"];

/**
 * The node mode for this host. `HALVO_E2E_NODE` selects it explicitly; sudo
 * is never the default on macOS and cannot work there (no loop devices, no
 * nftables), so it is refused instead of prompting for a password.
 */
export function nodeMode(
  platform: NodeJS.Platform = process.platform,
  env: NodeJS.ProcessEnv = process.env,
): NodeMode {
  const value = env[NODE_MODE_ENV];
  if (value === undefined || value === "") {
    return platform === "linux" ? "sudo" : "container";
  }
  if (value !== "sudo" && value !== "container") {
    throw new Error(`${NODE_MODE_ENV} must be "sudo" or "container", not ${JSON.stringify(value)}`);
  }
  if (value === "sudo" && platform !== "linux") {
    throw new Error(
      `${NODE_MODE_ENV}=sudo needs a Linux host: halvod runs as root with loop volumes and ` +
        "nftables (SPEC-0002 D20, D14); on macOS use the container mode (the default)",
    );
  }
  return value;
}

export function rootBase(env: NodeJS.ProcessEnv = process.env): string {
  return resolve(env[ROOT_BASE_ENV] ?? "/var/tmp");
}

export function daemonDirs(runId: string, base = rootBase()): DaemonDirs {
  const root = join(base, `${ROOT_PREFIX}${runId}`);
  return {
    root,
    state: join(root, "node"),
    volumes: join(root, "volumes"),
    servers: join(root, "servers"),
    installLogs: join(root, "install-logs"),
  };
}

export function nodeHost(mode: NodeMode, runId: string, hostHalvod: string): NodeHost {
  if (mode === "sudo") {
    return { mode, halvod: hostHalvod };
  }
  return {
    mode,
    halvod: NODE_HALVOD,
    container: `${ROOT_PREFIX}node-${runId}`,
    diskVolume: `${ROOT_PREFIX}disk-${runId}`,
  };
}

/** argv for `sudo -n env [VAR=…] <command> <args>`; no shell, no password prompt. */
export function sudoArgv(
  command: string,
  args: readonly string[],
  env: NodeJS.ProcessEnv = process.env,
): string[] {
  const passed = PASSED_ENV.flatMap((name) => {
    const value = env[name];
    return value === undefined || value === "" ? [] : [`${name}=${value}`];
  });
  return ["-n", "--", "env", ...passed, command, ...args];
}

/**
 * halvod refuses to run as the service of a host in a container (SPEC-0017
 * D14). In both node containers it does so on purpose: the suites test the
 * service. halvod accepts the value only with --dev and warns at every start.
 */
export const NODE_DEPLOYMENT = "HALVOD_DEPLOYMENT=test-host";

function nodeContainer(node: NodeHost): string {
  if (node.container === undefined) {
    throw new Error("the container node mode has no container name");
  }
  return node.container;
}

/** The program and argv that run `command args` as root on the node; never a shell. */
export function rootArgv(
  node: NodeHost,
  command: string,
  args: readonly string[],
  env: NodeJS.ProcessEnv = process.env,
): [string, string[]] {
  if (node.mode === "sudo") {
    return ["sudo", sudoArgv(command, args, env)];
  }
  return ["docker", ["exec", nodeContainer(node), command, ...args]];
}

/** `docker run` argv of the node container (container mode). */
export function nodeContainerArgv(
  node: NodeHost,
  base: string,
  halvodDir: string,
  runId: string,
  backupRunDir?: string,
): string[] {
  return [
    "run",
    "--detach",
    "--name",
    nodeContainer(node),
    "--label",
    `halvo.e2e_run=${runId}`,
    "--env",
    NODE_DEPLOYMENT,
    // Loop devices, mounts, nftables and /sys/block/loop*/queue (D51).
    "--privileged",
    // The VM's PID and cgroup namespaces, as on a real node: halvod reads
    // /proc/<pid>/cgroup of the server container's process (Docker reports
    // the host PID) to apply CPU weight, burst and cpuset (SPEC-0004 D13,
    // D14, TASK-0032). With namespaces of its own the PID is not visible
    // and every start fails with runtime_failed.
    "--pid",
    "host",
    "--cgroupns",
    "host",
    // The VM's network namespace: the nftables table and the halvo bridge are
    // the VM's, and loopback is shared with the panel and the browser.
    "--network",
    "host",
    "--volume",
    "/var/run/docker.sock:/var/run/docker.sock",
    // Docker's names of the network namespaces: halvod compares them before it
    // guards a server on a custom network.
    "--volume",
    "/var/run/docker/netns:/var/run/docker/netns:ro,rslave",
    // Shared propagation: dockerd sees the root mount and the volume mounts.
    "--mount",
    `type=bind,src=${base},dst=${base},bind-propagation=rshared`,
    // The free-space probe of disk admission reads Docker's real root (D21),
    // so no development override is needed.
    "--mount",
    "type=bind,src=/var/lib/docker,dst=/var/lib/docker,readonly",
    "--mount",
    `type=volume,src=${node.diskVolume},dst=${NODE_DISK_DIR}`,
    "--mount",
    `type=bind,src=${halvodDir},dst=${NODE_BIN_DIR},readonly`,
    ...(backupRunDir === undefined
      ? []
      : ["--mount", `type=bind,src=${backupRunDir},dst=${backupRunDir}`]),
    NODE_IMAGE,
  ];
}

/**
 * The root commands that prepare the node container: the loop device nodes
 * its /dev snapshot lacks (devices the kernel adds after the container
 * started have none, so losetup fails for the next volume), then the run's
 * root directory as its own ext4.
 */
export function nodeRootSetup(dirs: DaemonDirs): [string, string[]][] {
  return [
    ["halvo-e2e-loop-nodes", []],
    ["truncate", ["--size", NODE_DISK_SIZE, "--", NODE_DISK_IMAGE]],
    ["mkfs.ext4", ["-F", "-q", "--", NODE_DISK_IMAGE]],
    ["install", ["-d", "-m", "0700", "-o", "root", "-g", "root", "--", dirs.root]],
    ["mount", ["-o", "loop", "--", NODE_DISK_IMAGE, dirs.root]],
    ["chmod", ["0700", "--", dirs.root]],
  ];
}

export function underRoot(path: string, dirs: DaemonDirs): boolean {
  return path === dirs.root || path.startsWith(`${dirs.root}${sep}`);
}

/** Mountpoints of a /proc/mounts listing, octal escapes (\040 for a space) decoded. */
export function mountpoints(procMounts: string): string[] {
  return procMounts
    .split("\n")
    .map((line) => line.split(" ")[1])
    .filter((mp): mp is string => mp !== undefined && mp !== "")
    .map((mp) =>
      mp.replace(/\\([0-7]{3})/g, (_, oct: string) => String.fromCharCode(parseInt(oct, 8))),
    );
}

/** Loop devices of a `losetup --list --raw --output NAME,BACK-FILE` listing whose file is below the root. */
export function loopsUnderRoot(losetupList: string, dirs: DaemonDirs): string[] {
  const devices: string[] = [];
  for (const line of losetupList.split("\n")) {
    const [device, backing] = line.trim().split(/\s+/, 2);
    if (device !== undefined && backing !== undefined && underRoot(backing, dirs)) {
      devices.push(device);
    }
  }
  return devices;
}

export interface UnmountPlan {
  /** Mountpoints strictly below the root, deepest first. */
  nested: string[];
  /** Whether the root itself is a mountpoint (the container mode's ext4). */
  root: boolean;
}

/**
 * Unmount order of the cleanup: every volume mount below the root first,
 * then (after the volumes' loop devices are detached) the root itself. A
 * root mount that is unmounted while volume images on it are still attached
 * is busy, and removing the node container then would leave the root
 * mounted in dockerd's namespace.
 */
export function unmountPlan(procMounts: string, dirs: DaemonDirs): UnmountPlan {
  const mounts = mountpoints(procMounts).filter((mp) => underRoot(mp, dirs));
  return {
    nested: [...new Set(mounts.filter((mp) => mp !== dirs.root))].sort(
      (a, b) => b.length - a.length,
    ),
    root: mounts.includes(dirs.root),
  };
}

// ---------------------------------------------------------------------------
// The second node of `task e2e:transfers` (SPEC-0011 D43, TASK-0110).
//
// Two daemons cannot share one dockerd (the `halvo` network, the `inet halvo`
// table and the container identity are per host), so the second node runs
// halvod in a privileged docker:dind container: its own dockerd, its own
// network namespace (nft table, `halvo` network) and its own root below a
// Docker volume. The container sits on a run-specific bridge with a private
// /24, so the first node reaches its data path at <address>:8443 through
// safehttp.PinnedPeer (private addresses only, never loopback, D28, D45).
// halvod keeps `--dev` with a loopback listener and the panel on loopback;
// two nodenet relays (test/e2e/tools/nodenet) carry its NodeLink to the
// panel (inside: 127.0.0.1:<panel port> → <bridge gateway>; on the first
// node: <bridge gateway> → 127.0.0.1:<panel port>) and its data path
// (<address>:8443 → 127.0.0.1:8443). The relays are the test's only levers
// on the network: holding a direction, cutting the link, or pointing the
// data path at a decoy certificate.

/** docker:dind 29.10.0 (Apache-2.0, test-only, never distributed; docs/licenses.md). */
export const DIND_IMAGE =
  "docker@sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c";
/** The second node's image: DIND_IMAGE plus the tools halvod calls (node/dind.Dockerfile). */
export const SECOND_NODE_IMAGE = "halvo/e2e-node2:local";
export const SECOND_NODE_DOCKERFILE = "dind.Dockerfile";
/** Base of the second node's root directory: a Docker volume, not overlay, never tmpfs (D35). */
export const SECOND_NODE_BASE = "/srv/halvo-e2e-n2";
/** The mount root of the T-X02 check (--mount-root), outside every Halvo directory (D33). */
export const SECOND_NODE_MOUNT_ROOT = "/srv/halvo-e2e-mounts";
/** halvod's data-path listener in the second node (loopback, as --dev requires). */
export const SECOND_NODE_LISTEN = "127.0.0.1:8443";
export const SECOND_NODE_DATA_PORT = 8443;
/** The decoy TLS endpoint inside the second node (D28). */
export const SECOND_NODE_DECOY = "127.0.0.1:9443";
/** Private control sockets inside the second node. */
export const SECOND_NODE_CONTROL_DIR = "/run/halvo-e2e";
export const NODENET_NAME = "e2e-nodenet";

export interface SecondNodeNames {
  container: string;
  network: string;
  volume: string;
}

export function secondNodeNames(runId: string): SecondNodeNames {
  return {
    container: `${ROOT_PREFIX}node2-${runId}`,
    network: `${ROOT_PREFIX}net2-${runId}`,
    volume: `${ROOT_PREFIX}node2-root-${runId}`,
  };
}

export interface SecondNodeNet {
  subnet: string;
  gateway: string;
  address: string;
}

/**
 * The run's bridge: 192.168.<octet>.0/24, gateway .1, the node .2. The
 * octet stays clear of 192.168.0–99 (home and office LANs) and of halvod's
 * own 172.29.0.0/16 (SPEC-0005 D14), which the first node's and the second
 * node's `halvo` networks both use.
 */
export function secondNodeNet(octet: number): SecondNodeNet {
  if (!Number.isInteger(octet) || octet < 100 || octet > 239) {
    throw new Error(`the second node's subnet octet must be 100–239, not ${octet}`);
  }
  return {
    subnet: `192.168.${octet}.0/24`,
    gateway: `192.168.${octet}.1`,
    address: `192.168.${octet}.2`,
  };
}

/** Octets never used for the bridge: 192.168.178.0/24 is the FRITZ!Box default LAN. */
export const RESERVED_OCTETS = new Set([178]);

/** IPv4 prefixes (a.b.c.d/n) of an `ip -4 route show` listing; `default` is skipped. */
export function routePrefixes(routes: string): Array<[number, number]> {
  const out: Array<[number, number]> = [];
  for (const line of routes.split("\n")) {
    const m = /^(\d+)\.(\d+)\.(\d+)\.(\d+)(?:\/(\d+))?\s/.exec(line.trim() + " ");
    if (m === null) continue;
    const [a, b, c, d] = [m[1], m[2], m[3], m[4]].map(Number) as [number, number, number, number];
    const len = m[5] === undefined ? 32 : Number(m[5]);
    out.push([((a << 24) | (b << 16) | (c << 8) | d) >>> 0, len]);
  }
  return out;
}

/**
 * Whether 192.168.<octet>.0/24 may be the bridge: not reserved and not
 * overlapping any route of the host (a LAN the workstation sits in), which
 * Docker does not check for an explicit --subnet.
 */
export function bridgeOctetFree(octet: number, routes: string): boolean {
  if (RESERVED_OCTETS.has(octet)) return false;
  const base = ((192 << 24) | (168 << 16) | (octet << 8)) >>> 0;
  return routePrefixes(routes).every(([addr, len]) => {
    const common = Math.min(len, 24);
    const mask = common === 0 ? 0 : (0xffffffff << (32 - common)) >>> 0;
    return (addr & mask) >>> 0 !== (base & mask) >>> 0;
  });
}

export const secondNodeDirs = (runId: string): DaemonDirs => daemonDirs(runId, SECOND_NODE_BASE);

/** `docker run` argv of the second node: privileged dind on the run's bridge. */
export function secondNodeContainerArgv(
  names: SecondNodeNames,
  net: SecondNodeNet,
  binDir: string,
  runId: string,
): string[] {
  return [
    "run",
    "--detach",
    "--name",
    names.container,
    "--label",
    `halvo.e2e_run=${runId}`,
    // dockerd, loop devices, mounts and nftables of its own.
    "--privileged",
    "--network",
    names.network,
    "--ip",
    net.address,
    // The inner dockerd listens on its Unix socket only (no TLS port).
    "--env",
    "DOCKER_TLS_CERTDIR=",
    "--env",
    NODE_DEPLOYMENT,
    "--mount",
    `type=volume,src=${names.volume},dst=${SECOND_NODE_BASE}`,
    "--mount",
    `type=bind,src=${binDir},dst=${NODE_BIN_DIR},readonly`,
    SECOND_NODE_IMAGE,
  ];
}

/** Root commands that prepare the second node before halvod runs. */
export function secondNodeSetup(dirs: DaemonDirs): [string, string[]][] {
  return [
    ["halvo-e2e-loop-nodes", []],
    ["install", ["-d", "-m", "0700", "-o", "root", "-g", "root", "--", dirs.root]],
    ["install", ["-d", "-m", "0700", "--", `${SECOND_NODE_BASE}/tls`]],
    // halvod runs only a pinned binary root owns in a root-owned directory;
    // the mounted build belongs to the runner.
    ["install", ["-d", "-m", "0755", "-o", "root", "-g", "root", "--", `${SECOND_NODE_BASE}/bin`]],
    [
      "install",
      [
        "-m",
        "0755",
        "-o",
        "root",
        "-g",
        "root",
        "--",
        `${NODE_BIN_DIR}/restic`,
        SECOND_NODE_RESTIC,
      ],
    ],
    ["install", ["-d", "-m", "0700", "--", SECOND_NODE_CONTROL_DIR]],
    ["install", ["-d", "-m", "0755", "-o", "root", "-g", "root", "--", SECOND_NODE_MOUNT_ROOT]],
    [
      "install",
      ["-d", "-m", "0755", "-o", "root", "-g", "root", "--", `${SECOND_NODE_MOUNT_ROOT}/ro`],
    ],
  ];
}

export const SECOND_NODE_RESTIC = `${SECOND_NODE_BASE}/bin/restic`;
export const SECOND_NODE_CERT = `${SECOND_NODE_BASE}/tls/data.crt`;
export const SECOND_NODE_KEY = `${SECOND_NODE_BASE}/tls/data.key`;

/** Flags of the second node's `halvod run`. */
export function secondNodeRunArgs(
  dirs: DaemonDirs,
  uid: number,
  gid: number,
  images: readonly string[],
): string[] {
  return [
    "run",
    "--state-dir",
    dirs.state,
    "--listen",
    SECOND_NODE_LISTEN,
    "--tls-cert",
    SECOND_NODE_CERT,
    "--tls-key",
    SECOND_NODE_KEY,
    "--sftp-listen",
    "127.0.0.1:2022",
    "--container-uid",
    String(uid),
    "--container-gid",
    String(gid),
    "--volume-dir",
    dirs.volumes,
    "--servers-dir",
    dirs.servers,
    "--install-log-dir",
    dirs.installLogs,
    "--restic-path",
    SECOND_NODE_RESTIC,
    "--backups-dir",
    join(dirs.root, "backups"),
    "--mount-root",
    SECOND_NODE_MOUNT_ROOT,
    ...images.flatMap((image) => ["--allowed-image", image]),
    "--dev",
  ];
}

/**
 * The `halvod run` this process started in the second node: `docker exec`
 * stays attached while halvod runs and returns with its exit status.
 */
export interface Node2Run {
  exit?: number | string;
}

/**
 * Whether halvod in the second node exited (TASK-0431). The `docker exec`
 * this process started decides: while it is attached, halvod is starting
 * or running, even if its process is not visible yet (`docker exec` starts
 * it a moment later, so an early `pidof` finds nothing). Only a process
 * that did not start halvod (a retried worker) asks the process table.
 */
export function node2Exited(
  run: Node2Run | undefined,
  pid: number | undefined,
): { exited: false } | { exited: true; status: number | string } {
  if (run !== undefined) {
    return run.exit === undefined ? { exited: false } : { exited: true, status: run.exit };
  }
  return pid === undefined ? { exited: true, status: "status unknown" } : { exited: false };
}

/** `kill` arguments for halvod in the second node: BusyBox `kill` takes no `--`. */
export function node2KillArgs(signal: "TERM" | "KILL", pid: number): string[] {
  if (!Number.isSafeInteger(pid) || pid < 1) throw new Error(`not a process ID: ${pid}`);
  return [`-${signal}`, String(pid)];
}

/** `nodenet relay` argv; `program` is the nodenet binary as the caller sees it. */
export function relayArgv(
  program: string,
  listen: string,
  connect: string,
  control: string,
): [string, string[]] {
  return [program, ["relay", "-listen", listen, "-connect", connect, "-control", control]];
}
