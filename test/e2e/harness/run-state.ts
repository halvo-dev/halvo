// Shared state of one E2E run.
//
// The global setup creates a private run directory (mode 0700) outside the
// repository and passes only its path to the workers (HALVO_E2E_RUN_DIR).
// Secrets live in `secrets.json` (mode 0600) inside it and are never put
// into the environment, argv or the test log (TASK-0011 negative case 1).

import { chmodSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import type { DataFs } from "./datafs.ts";
import type { SecondNode } from "./node2.ts";
import { MIN_SECRET_LENGTH, type Secret } from "./redact.ts";

export const E2E_DIR = resolve(dirname(fileURLToPath(import.meta.url)), "..");
export const REPO_ROOT = resolve(E2E_DIR, "..", "..");
/** Everything a run produces that may be kept or uploaded; scanned for secrets. */
export const ARTIFACTS_DIR = join(E2E_DIR, "artifacts");
export const TEST_RESULTS_DIR = join(ARTIFACTS_DIR, "test-results");
export const LOGS_DIR = join(ARTIFACTS_DIR, "logs");
export const RUNNER_LOG = join(ARTIFACTS_DIR, "runner.log");
export const BIN_DIR = join(REPO_ROOT, "bin");
export const COMPOSE_FILE = join(REPO_ROOT, "deploy", "dev", "compose.yaml");
/** Egg fixtures of the deterministic suite (SPEC-0002 AC-40, AC-42). */
export const EGG_FIXTURES_DIR = join(REPO_ROOT, "test", "eggs");
/** The SFTP client of the M3 suite (tools/sftpclient), built by the global setup for the host. */
export const SFTP_CLIENT = join(BIN_DIR, "e2e-sftpclient");
/**
 * The port probe of the SPEC-0005 network flow (tools/portprobe), built for
 * the host; in the container node mode also for the node (harness/network.ts).
 */
export const PORT_PROBE = join(BIN_DIR, "e2e-portprobe");
/** SPEC-0013 (TASK-0126): the LAN-side listener of the macvlan suite (tools/lanlisten). */
export const LAN_LISTEN = join(BIN_DIR, "e2e-lanlisten");

export const RUN_DIR_ENV = "HALVO_E2E_RUN_DIR";

export interface Account {
  username: string;
  email: string;
}

export interface RunState {
  /** Real run-local restic gateways and private probe socket (TASK-0059). */
  backupsEnabled?: boolean;
  /** The focused backup project plus M1 enrollment, without earlier flow projects. */
  backupsOnly?: boolean;
  /**
   * SPEC-0007 (TASK-0066, `task e2e:sched-db`): the schedule and database
   * projects plus M1 enrollment, on the schedule-clock panel
   * (test/e2e/tools/schedpanel) and a MariaDB host on the node.
   */
  schedDb?: boolean;
  /**
   * `task e2e:sched-db` only: the panel process and how it was started (no
   * secret: the database URL reaches it through its environment).
   */
  panel?: { pid: number; program: string; args: string[] };
  /**
   * SPEC-0008 (TASK-0075, `task e2e:activity`): the mail, auth, webhook and
   * activity projects plus M1 enrollment, on the shipped `halvo serve` with
   * a run-local SMTP sink and webhook receiver (harness/smtpsink.ts,
   * harness/webhookreceiver.ts).
   */
  activity?: boolean;
  /**
   * SPEC-0009 (TASK-0089, `task e2e:auth`): the auth projects plus M1
   * enrollment, on the shipped `halvo serve` with the public URL on
   * `http://localhost:<port>` (passkeys need a host name as RP ID, D6), the
   * accounts of harness/auth.ts and the fake IdP (tools/fakeidp).
   */
  auth?: boolean;
  /**
   * SPEC-0010 (TASK-0096, `task e2e:admin`): the admin projects plus M1
   * enrollment, on the shipped `halvo serve` with `HALVO_LOG_DIR` in the
   * run directory (D50) and the accounts of harness/admin-accounts.ts.
   */
  adminSuite?: boolean;
  /** `task e2e:admin` only: the panel's `HALVO_LOG_DIR` (harness/admin-accounts.ts panelLogDir). */
  panelLogDir?: string;
  /**
   * SPEC-0011 (TASK-0110, `task e2e:transfers`): the transfer and mount
   * projects plus M1 enrollment, on the backup fixture panel with a second
   * node in docker:dind (harness/node2.ts).
   */
  transfers?: boolean;
  /** `task e2e:transfers` only: the second node (harness/node2.ts). */
  secondNode?: SecondNode;
  /**
   * SPEC-0013 (TASK-0126, `task e2e:network`): the macvlan project plus M1
   * enrollment, on the shipped `halvo serve`, in the sudo node mode, with
   * the D29 topology (harness/macvlan.ts) and halvod started with
   * `--macvlan-parent`.
   */
  network?: boolean;
  /**
   * `task e2e:network` only: the topology objects this run created, recorded
   * right after each creating step (harness/macvlan.ts), so a setup that
   * fails before an object carries the run's alias still removes it.
   */
  macvlanCreated?: Array<"lan" | "parent" | "hostOtherIf">;
  /**
   * SPEC-0014 (TASK-0138, `task e2e:parity`): the parity flow plus M1, on
   * the shipped `halvo serve` with the public URL on localhost, a halvo_e2e
   * halvod on the first node and the TASK-0110 second node (harness/parity.ts).
   */
  parity?: boolean;
  /** `task e2e:parity` only: the pull test origin (http://127.0.0.1:<port>, D39, D76). */
  pullOrigin?: string;
  /** `task e2e:parity` only: the parity flow's servers by role (specs/parity-flow.spec.ts). */
  parityServers?: Record<string, string>;
  startedAt: string;
  composeProject: string;
  panelURL: string;
  daemonListen: string;
  daemonURL: string;
  /** `--sftp-listen` of halvod (SPEC-0003 § 5.1): loopback, a free port of the run. */
  sftpListen: string;
  admin: Account;
  user: Account;
  /**
   * SPEC-0005 (TASK-0046): the owner of the core-operations servers and an
   * existing account that the owner invites as a subuser. Own accounts, so
   * the M3 flow's password change of `user` does not reach them.
   */
  owner: Account;
  subuser: Account;
  containerUid: number;
  containerGid: number;
  /** Processes the harness must stop in teardown. */
  pids: number[];
  /** `deterministic` (task e2e) or `online` (task e2e:eggs, SPEC-0002 D22). */
  suite: Suite;
  /** Root-owned daemon directories (SPEC-0002 § CLI), all below `<run dir>/root`. */
  daemonDirs: DaemonDirs;
  /** Set by the M1 flow once the node exists; the egg flows reuse it. */
  nodeId?: string;
  /** Where halvod runs as root (harness/node.ts). */
  node: NodeHost;
  /** PID of the local `sudo` or `docker exec` process that runs `halvod run`. */
  daemonPid?: number;
  /**
   * The operator env file `halvod run` reads (`--env-file`) and its
   * fingerprint before the first start; the teardown requires it unchanged
   * (parity D2-10, SPEC-0014 D52, harness/daemon.ts).
   */
  operatorEnv?: { path: string; facts: OperatorEnvFacts };
  /** The filesystem at `--servers-dir` (harness/datafs.ts, SPEC-0004 D37). */
  dataFs: DataFs;
  /** Whether Docker runs with userns-remap (`docker info` security options, ADR-0028). */
  usernsRemap: boolean;
}

/** `sudo`: halvod natively through sudo (Linux, CI); `container`: in a privileged container on the Docker VM (macOS). */
export type NodeMode = "sudo" | "container";

export interface NodeHost {
  mode: NodeMode;
  /** Path of halvod as the node sees it. */
  halvod: string;
  /** Container mode: the node container and its disk volume. */
  container?: string;
  diskVolume?: string;
}

export type Suite = "deterministic" | "online";

/** SHA-256 and `stat` (mode, owner, size, mtime) of the operator env file. */
export interface OperatorEnvFacts {
  sha256: string;
  stat: string;
}

export interface DaemonDirs {
  root: string;
  state: string;
  volumes: string;
  servers: string;
  installLogs: string;
}

export const SUITE_ENV = "HALVO_E2E_SUITE";

export function suiteFromEnv(): Suite {
  const value = process.env[SUITE_ENV] ?? "deterministic";
  if (value !== "deterministic" && value !== "online") {
    throw new Error(
      `${SUITE_ENV} must be "deterministic" or "online", not ${JSON.stringify(value)}`,
    );
  }
  return value;
}

export function runDir(): string {
  const dir = process.env[RUN_DIR_ENV];
  if (dir === undefined || dir === "") {
    throw new Error(
      `${RUN_DIR_ENV} is not set; run the suite through playwright test (global setup)`,
    );
  }
  return dir;
}

function writePrivate(path: string, content: string): void {
  // Write-then-rename keeps readers from seeing a partial file.
  const tmp = `${path}.${process.pid}.tmp`;
  writeFileSync(tmp, content, { mode: 0o600 });
  chmodSync(tmp, 0o600);
  renameSync(tmp, path);
}

const statePath = (dir: string) => join(dir, "state.json");
const secretsPath = (dir: string) => join(dir, "secrets.json");
const plantedPath = (dir: string) => join(dir, "planted.json");

export function writeState(state: RunState, dir = runDir()): void {
  writePrivate(statePath(dir), JSON.stringify(state, null, 2));
}

export function readState(dir = runDir()): RunState {
  return JSON.parse(readFileSync(statePath(dir), "utf8")) as RunState;
}

export function addPid(pid: number, dir = runDir()): void {
  const state = readState(dir);
  state.pids.push(pid);
  writeState(state, dir);
}

/** Read-modify-write of the run state (one worker, so no lock is needed). */
export function updateState(change: (state: RunState) => void, dir = runDir()): RunState {
  const state = readState(dir);
  change(state);
  writeState(state, dir);
  return state;
}

export function readSecrets(dir: string | undefined = process.env[RUN_DIR_ENV]): Secret[] {
  if (dir === undefined || dir === "" || !existsSync(secretsPath(dir))) {
    return [];
  }
  return JSON.parse(readFileSync(secretsPath(dir), "utf8")) as Secret[];
}

/**
 * Registers a secret value before it can reach any artifact. The label names
 * its kind (e.g. `session-cookie`); a numbered suffix keeps repeated kinds apart.
 */
export function registerSecret(label: string, value: string, dir = runDir()): void {
  if (value.length < MIN_SECRET_LENGTH) {
    throw new Error(`secret ${label} is shorter than ${MIN_SECRET_LENGTH} characters`);
  }
  const secrets = readSecrets(dir);
  if (secrets.some((s) => s.value === value)) {
    return;
  }
  const sameKind = secrets.filter(
    (s) => s.label === label || s.label.startsWith(`${label}#`),
  ).length;
  secrets.push({ label: sameKind === 0 ? label : `${label}#${sameKind + 1}`, value });
  writePrivate(secretsPath(dir), JSON.stringify(secrets));
}

/**
 * Registers a value too short for registerSecret (a one-byte hidden egg
 * variable, SPEC-0002 D41). It is redacted and scanned for only as a token
 * near `anchor`, the variable's environment name (see redact.ts).
 */
export function registerAnchoredSecret(
  label: string,
  value: string,
  anchor: string,
  dir = runDir(),
): void {
  if (value === "" || anchor.length < MIN_SECRET_LENGTH) {
    throw new Error(
      `anchored secret ${label} needs a value and an anchor of ${MIN_SECRET_LENGTH}+ characters`,
    );
  }
  const secrets = readSecrets(dir);
  if (secrets.some((s) => s.label === label)) {
    throw new Error(`anchored secret ${label} is already registered`);
  }
  secrets.push({ label, value, anchor });
  writePrivate(secretsPath(dir), JSON.stringify(secrets));
}

/**
 * SPEC-0008 D39 (TASK-0075): values the harness plants on purpose (a
 * password and a token URL typed into a console) that no product output may
 * carry. Unlike registered secrets they are never redacted, so a copy in a
 * trace, HAR or log is not hidden but found by the artifact scan and the
 * teardown. Kept in their own 0600 file of the run directory.
 */
export function registerPlanted(label: string, value: string, dir = runDir()): void {
  if (value.length < MIN_SECRET_LENGTH) {
    throw new Error(`planted value ${label} is shorter than ${MIN_SECRET_LENGTH} characters`);
  }
  const planted = readPlanted(dir);
  if (planted.some((s) => s.label === label)) {
    throw new Error(`planted value ${label} is already registered`);
  }
  planted.push({ label, value });
  writePrivate(plantedPath(dir), JSON.stringify(planted));
}

export function readPlanted(dir: string | undefined = process.env[RUN_DIR_ENV]): Secret[] {
  if (dir === undefined || dir === "" || !existsSync(plantedPath(dir))) {
    return [];
  }
  return JSON.parse(readFileSync(plantedPath(dir), "utf8")) as Secret[];
}

export function secretValue(label: string, dir = runDir()): string {
  const found = readSecrets(dir).find((s) => s.label === label);
  if (found === undefined) {
    throw new Error(`secret ${label} is not registered`);
  }
  return found.value;
}
