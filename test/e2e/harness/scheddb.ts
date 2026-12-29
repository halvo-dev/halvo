// SPEC-0007 (TASK-0066): helpers of the schedule and database flows
// (`task e2e:sched-db`, HALVO_E2E_SCHED_DB=1).
//
// - The schedule clock: the panel of this suite is test/e2e/tools/schedpanel,
//   the shipped `halvo serve` composition whose schedule service reads an
//   offset clock. The harness moves it through a 0600 Unix socket in the
//   run's private directory (AC-16: "injected time", never a sleep).
// - The MariaDB host on the node (AC-17): the pinned MariaDB 10.11 image of
//   SPEC-0007 D57 (the same digest as internal/panel/databases, pulled at test
//   time, never shipped) on the node's host network, at the node's primary
//   address, so a container reaches it through the S-15 INPUT path and the
//   D41 container_access exception.
// - Probes from inside a server container: the test server's `dial` over the
//   console socket, and a MariaDB client that joins the server container's
//   network namespace (`--network container:<id>`); the password reaches the
//   client only on its stdin as an option file, never in argv or the
//   environment (TASK-0011 negative case 1, S-13).
//
// No shell: every command runs through spawn without one (harness/proc.ts).

import { spawn } from "node:child_process";
import { chmodSync, closeSync, mkdirSync, openSync, readFileSync, writeSync } from "node:fs";
import { request } from "node:http";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { capture, run, start, stopPid } from "./proc.ts";
import {
  addPid,
  LOGS_DIR,
  type RunState,
  readState,
  registerSecret,
  runDir,
  secretValue,
  updateState,
} from "./run-state.ts";
import { StopWaiting, waitFor } from "./wait.ts";

/** Selects this suite in the global setup and the Playwright config. */
export const SCHED_DB_ENV = "HALVO_E2E_SCHED_DB";

export const schedDbFromEnv = (env: NodeJS.ProcessEnv = process.env) => env[SCHED_DB_ENV] === "1";

/** The control socket of test/e2e/tools/schedpanel (its `SocketName`). */
export const SCHEDULE_CLOCK_SOCKET = "schedule-clock.sock";

/** Binary of the schedule panel composition, built by the global setup. */
export const SCHED_PANEL_NAME = "e2e-schedpanel";

/**
 * SPEC-0007 D57: exactly the MariaDB 10.11.x fixture of the halvo_dbhost
 * suites (internal/panel/databases/engines_test.go, docs/licenses.md), on the
 * platform its license inventory describes. harness/scheddb.test.ts keeps it
 * equal to the Go constant.
 */
export const MARIADB_IMAGE =
  "mariadb:10.11.19-ubi9@sha256:172acae684beb30ef49e1f3e3cad6dfe989718791f3f0d8e67acdef1a0635cd1";
export const MARIADB_PLATFORM = "linux/amd64";
export const MARIADB_VERSION = "10.11.19";

// --- schedule clock ---------------------------------------------------------

export interface ScheduleClock {
  offset_seconds: number;
  now: string;
}

/** Sets the schedule service's clock to the wall clock plus `seconds`. */
export function setScheduleClock(seconds: number, dir = runDir()): Promise<ScheduleClock> {
  if (!Number.isSafeInteger(seconds)) {
    return Promise.reject(new Error(`schedule clock offset must be an integer: ${seconds}`));
  }
  const body = JSON.stringify({ seconds });
  return new Promise((resolve, reject) => {
    const req = request(
      {
        socketPath: join(dir, SCHEDULE_CLOCK_SOCKET),
        path: "/offset",
        method: "PUT",
        headers: { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(body) },
        timeout: 10_000,
      },
      (res) => {
        let text = "";
        res.setEncoding("utf8");
        res.on("data", (chunk: string) => {
          text += chunk;
        });
        res.on("end", () => {
          if (res.statusCode !== 200) {
            reject(new Error(`schedule clock refused the offset (HTTP ${res.statusCode})`));
            return;
          }
          const view = JSON.parse(text) as ScheduleClock;
          if (view.offset_seconds !== seconds) {
            reject(
              new Error(`schedule clock reports offset ${view.offset_seconds}, not ${seconds}`),
            );
            return;
          }
          resolve(view);
        });
      },
    );
    req.on("timeout", () => req.destroy(new Error("schedule clock socket timed out")));
    req.on("error", reject);
    req.end(body);
  });
}

/**
 * The clock lag for a save at wall-clock second `nowSeconds` (pure,
 * unit-tested): the injected time is one second past the minute boundary two
 * minutes before the current one. A `*` minute schedule saved then gets
 * next_run_at = that boundary + 1 min, which is at least a minute in the real
 * past, while the injected clock needs 59 s to reach it, so the dispatcher
 * cannot start the slot while the harness still holds the clock back.
 */
export function lagFor(nowSeconds: number): number {
  return (nowSeconds % 60) + 119;
}

/** The largest lag lagFor returns. */
export const MAX_LAG_SECONDS = 178;

/**
 * Runs `save` with the schedule clock held back (lagFor) and returns it to
 * the wall clock afterwards, also when `save` fails. A schedule saved this way
 * gets a next_run_at in the real past, so the real dispatcher finds it due on
 * its next tick once the clock is back.
 */
export async function savedInThePast<T>(save: () => Promise<T>): Promise<T> {
  await setScheduleClock(-lagFor(Math.floor(Date.now() / 1000)));
  try {
    return await save();
  } finally {
    await setScheduleClock(0);
  }
}

// --- the panel process (D72 fail-closed flow) -------------------------------

const panelHealthy = async (state: Pick<RunState, "panelURL">) => {
  try {
    return (await fetch(`${state.panelURL}/api/client/health`)).ok;
  } catch {
    return false;
  }
};

/** Stops the run's panel; resolves once its health endpoint no longer answers. */
export async function stopPanel(): Promise<void> {
  const state = readState();
  if (state.panel === undefined) {
    throw new Error("no panel process in the run state (only e2e:sched-db records it)");
  }
  await stopPid(state.panel.pid);
  await waitFor("the panel to stop answering", async () => !(await panelHealthy(state)), {
    timeoutMs: 30_000,
  });
}

/**
 * Starts the panel again with the global setup's command; the database URL
 * comes from the run's 0600 secrets file into the child's environment only.
 */
export async function startPanel(): Promise<void> {
  const state = readState();
  const panel = state.panel;
  if (panel === undefined) {
    throw new Error("no panel process in the run state (only e2e:sched-db records it)");
  }
  const started = start(panel.program, panel.args, {
    env: {
      ...process.env,
      HALVO_DATABASE_URL: secretValue("database-url"),
      HALVO_PUBLIC_URL: state.panelURL,
    },
    log: "halvo-serve-restart.log",
  });
  const pid = started.child.pid;
  if (pid === undefined) {
    throw new Error("the panel did not start again");
  }
  addPid(pid);
  updateState((s) => {
    s.panel = { ...panel, pid };
  });
  let exited: number | string | undefined;
  void started.exited.then((code) => {
    exited = code;
  });
  await waitFor(
    "the restarted panel's health endpoint",
    async () => {
      if (exited !== undefined) {
        throw new StopWaiting(`the panel exited (${exited}); see logs/halvo-serve-restart.log`);
      }
      return panelHealthy(state);
    },
    { timeoutMs: 60_000 },
  );
}

// --- MariaDB on the node ----------------------------------------------------

/** Name of the run's MariaDB container (removed by the spec and the teardown). */
export const mariadbContainer = (state: Pick<RunState, "composeProject">) =>
  `${state.composeProject}-mariadb`;

/** Where the MariaDB container finds its test certificate (copied in before start). */
export const MARIADB_TLS_DIR = "/etc/halvo-e2e-tls";

/**
 * `docker create` argv of the MariaDB host (pure, unit-tested). Host network:
 * it listens on every node address, so a container reaches it at the node's
 * primary address through the INPUT path (D41), and so does the panel. The
 * root password comes from the CLI's environment (`--env NAME` without a
 * value). TLS with a run-local self-signed certificate: the panel connects
 * with `tls_mode: required` (D47), so container_access can be revoked
 * (plaintext is allowed only for loopback or container-access hosts).
 */
export function mariadbRunArgv(name: string, port: number, label: string): string[] {
  if (!Number.isInteger(port) || port < 1024 || port > 65535) {
    throw new Error(`invalid MariaDB port ${port}`);
  }
  return [
    "create",
    "--name",
    name,
    "--label",
    `halvo.e2e.run=${label}`,
    "--platform",
    MARIADB_PLATFORM,
    "--network",
    "host",
    "--env",
    "MARIADB_ROOT_PASSWORD",
    "--env",
    "MARIADB_ROOT_HOST=%",
    MARIADB_IMAGE,
    `--port=${port}`,
    "--bind-address=0.0.0.0",
    `--ssl-cert=${MARIADB_TLS_DIR}/cert.pem`,
    `--ssl-key=${MARIADB_TLS_DIR}/key.pem`,
  ];
}

/**
 * A self-signed certificate for the run's MariaDB in `dir` (openssl, no
 * shell). The key is test material of this run only; it is registered as a
 * secret so no artifact keeps it.
 */
async function testCertificate(dir: string): Promise<void> {
  mkdirSync(dir, { recursive: true, mode: 0o755 });
  await run(
    "openssl",
    [
      "req",
      "-x509",
      "-newkey",
      "rsa:2048",
      "-nodes",
      "-days",
      "2",
      "-subj",
      "/CN=halvo-e2e-mariadb",
      "-keyout",
      join(dir, "key.pem"),
      "-out",
      join(dir, "cert.pem"),
    ],
    { log: "mariadb.log", timeoutMs: 60_000 },
  );
  registerSecret("database-tls-key", readFileSync(join(dir, "key.pem"), "utf8").trim());
  // The server runs as the image's mysql user: the copied files must be readable.
  chmodSync(dir, 0o755);
  chmodSync(join(dir, "key.pem"), 0o644);
  chmodSync(join(dir, "cert.pem"), 0o644);
}

export async function pullMariaDB(): Promise<void> {
  await run("docker", ["pull", "--platform", MARIADB_PLATFORM, MARIADB_IMAGE], {
    log: "mariadb.log",
    timeoutMs: 10 * 60_000,
  });
}

/** A port for the MariaDB host on the node, away from the ephemeral ranges. */
export const randomNodePort = () => 20_000 + Math.floor(Math.random() * 10_000);

/**
 * Starts the MariaDB host on a free node port and returns the port once root
 * can log in over TCP. A port taken on the node ends the container at once
 * (bind failure); the next attempt uses another port.
 */
export async function startMariaDB(state: RunState, rootPassword: string): Promise<number> {
  const name = mariadbContainer(state);
  const tls = join(runDir(), "mariadb-tls");
  await testCertificate(tls);
  for (let attempt = 1; ; attempt++) {
    const port = randomNodePort();
    await run("docker", mariadbRunArgv(name, port, state.composeProject), {
      env: { ...process.env, MARIADB_ROOT_PASSWORD: rootPassword },
      log: "mariadb.log",
      timeoutMs: 120_000,
    });
    for (const argv of [
      ["cp", `${tls}/.`, `${name}:${MARIADB_TLS_DIR}`],
      ["start", name],
    ]) {
      await run("docker", argv, { log: "mariadb.log", timeoutMs: 120_000 });
    }
    let exited = false;
    await waitFor(
      "the MariaDB root login over TCP (logs/mariadb.log)",
      async () => {
        const login = await mariadbClient(
          { network: "host" },
          { host: "127.0.0.1", port, user: "root", password: rootPassword },
          "SELECT VERSION()",
        );
        if (login.exitCode === 0 && login.stdout.trim().startsWith(MARIADB_VERSION)) {
          return true;
        }
        const running = await capture(
          "docker",
          ["inspect", "--format", "{{.State.Running}}", name],
          { log: "mariadb.log", timeoutMs: 30_000 },
        );
        if (running.trim() !== "true") {
          exited = true; // e.g. the port is taken on the node
          throw new StopWaiting("MariaDB exited");
        }
        return false;
      },
      { timeoutMs: 4 * 60_000, intervalMs: 1_000 },
    ).catch((err: unknown) => {
      if (!exited) throw err;
    });
    if (!exited) {
      return port;
    }
    await capture("docker", ["logs", "--tail", "20", name], {
      log: "mariadb.log",
      timeoutMs: 30_000,
    })
      .then(() => undefined)
      .catch(() => undefined);
    await removeMariaDB(state);
    if (attempt >= 3) {
      throw new Error("MariaDB exited on three ports; see logs/mariadb.log");
    }
  }
}

/**
 * Removes the run's MariaDB container and any client container a killed
 * harness left behind (both carry the run label); none is not an error.
 */
export async function removeMariaDB(state: Pick<RunState, "composeProject">): Promise<void> {
  const listed = await capture(
    "docker",
    ["ps", "--all", "--quiet", "--filter", `label=halvo.e2e.run=${state.composeProject}`],
    { log: "mariadb.log", timeoutMs: 30_000 },
  );
  const ids = listed.split("\n").filter((l) => l.trim() !== "");
  if (ids.length === 0) {
    return;
  }
  await run("docker", ["rm", "--force", "--volumes", ...ids], {
    log: "mariadb.log",
    timeoutMs: 60_000,
  });
}

// --- MariaDB client -----------------------------------------------------------

export interface Login {
  host: string;
  port: number;
  user: string;
  password: string;
  schema?: string;
}

/** Where the client runs: the node's host network or a server container's namespace. */
export type ClientNetwork = { network: "host" | typeof HALVO_NETWORK } | { container: string };

/**
 * halvod's Docker network (internal/daemon/network, SPEC-0002 D14): a client
 * attached to it sends from the bridge, like a server container, so its
 * traffic to a node address takes the same S-15 INPUT path.
 */
export const HALVO_NETWORK = "halvo";

/**
 * The client's option file, given on its stdin (pure, unit-tested). A
 * password with a line break or a quote could change the file's meaning; the
 * panel generates `[A-Za-z0-9]` only (SPEC-0007 D17), anything else is refused.
 */
export function optionFile(password: string): string {
  if (!/^[A-Za-z0-9]{8,128}$/.test(password)) {
    throw new Error("refusing a password outside [A-Za-z0-9]{8,128} for the option file");
  }
  return `[client]\npassword=${password}\n`;
}

/**
 * `docker run` argv of one client statement (pure, unit-tested); no password
 * in it. `label` is the run's compose project: a client a killed harness
 * leaves behind is removed with the MariaDB host (removeMariaDB).
 */
export function mariadbClientArgv(
  where: ClientNetwork,
  login: Omit<Login, "password">,
  sql: string,
  label: string,
): string[] {
  for (const [what, value] of [
    ["host", login.host],
    ["user", login.user],
    ["schema", login.schema ?? "x"],
  ] as const) {
    if (!/^[A-Za-z0-9._:%-]{1,64}$/.test(value)) {
      throw new Error(`invalid client ${what} ${JSON.stringify(value)}`);
    }
  }
  if (!Number.isInteger(login.port) || login.port < 1 || login.port > 65535) {
    throw new Error(`invalid client port ${login.port}`);
  }
  const network = "network" in where ? where.network : `container:${where.container}`;
  return [
    "run",
    "--rm",
    "--interactive",
    "--label",
    `halvo.e2e.run=${label}`,
    "--platform",
    MARIADB_PLATFORM,
    "--network",
    network,
    "--entrypoint",
    "mariadb",
    MARIADB_IMAGE,
    // The first option: the option file arrives on stdin.
    "--defaults-extra-file=/dev/stdin",
    "--protocol=tcp",
    "--connect-timeout=5",
    "--batch",
    "--skip-column-names",
    "--host",
    login.host,
    "--port",
    String(login.port),
    "--user",
    login.user,
    "--execute",
    sql,
    ...(login.schema === undefined ? [] : ["--", login.schema]),
  ];
}

export interface ClientResult {
  exitCode: number;
  stdout: string;
  /** The client's error lines: they name the account, never the password. */
  stderr: string;
}

/** MariaDB client error numbers the flows tell apart (pure, unit-tested). */
export const ACCESS_DENIED = 1045;
/** ERROR 2002/2003: no TCP connection (dropped or refused). */
export const CANNOT_CONNECT = [2002, 2003];

/**
 * How long one client may take, and its exit code after that. The client has a
 * limit for the connect only: when the firewall cuts it off right after it, it
 * waits for an answer that never comes.
 */
const CLIENT_LIMIT_MS = 20_000;
export const CLIENT_TIMED_OUT = 124;

/** The error number of the client's first `ERROR <n>` line, or null. */
export function clientError(stderr: string): number | null {
  const n = /^ERROR (\d{4})\b/m.exec(stderr)?.[1];
  return n === undefined ? null : Number(n);
}

function openLog(name: string): number {
  mkdirSync(LOGS_DIR, { recursive: true });
  return openSync(join(LOGS_DIR, name), "a", 0o600);
}

/**
 * Runs one statement with the MariaDB client; resolves with its exit code
 * (1 = refused, e.g. a wrong password; CLIENT_TIMED_OUT = no answer, which says
 * nothing about the access), stdout and stderr. stderr is also
 * written to the log (the server's error lines name the account, never the
 * password).
 */
export function mariadbClient(
  where: ClientNetwork,
  login: Login,
  sql: string,
): Promise<ClientResult> {
  const argv = mariadbClientArgv(where, login, sql, readState().composeProject);
  const input = optionFile(login.password);
  const fd = openLog("mariadb-client.log");
  return new Promise((resolve, reject) => {
    const child = spawn("docker", argv, { stdio: ["pipe", "pipe", "pipe"], shell: false });
    let stdout = "";
    let stderr = "";
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk: string) => {
      stdout += chunk;
    });
    child.stderr?.setEncoding("utf8");
    child.stderr?.on("data", (chunk: string) => {
      stderr += chunk;
      writeSync(fd, chunk);
    });
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      writeSync(fd, `no answer in ${CLIENT_LIMIT_MS} ms\n`);
      child.kill("SIGKILL");
    }, CLIENT_LIMIT_MS);
    child.on("error", (err) => {
      clearTimeout(timer);
      closeSync(fd);
      reject(new Error(`docker could not be started: ${err.message}`));
    });
    // "close": after stdout and stderr are drained, unlike "exit".
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      closeSync(fd);
      if (timedOut) {
        resolve({ exitCode: CLIENT_TIMED_OUT, stdout, stderr });
        return;
      }
      if (code === null) {
        reject(new Error(`MariaDB client ended by ${signal ?? "unknown"}`));
        return;
      }
      resolve({ exitCode: code, stdout, stderr });
    });
    child.stdin?.end(input);
  });
}

/** The one running container of a server (its game process), by its halvod label. */
export async function runningServerContainer(serverId: string): Promise<string> {
  const out = await capture(
    "docker",
    [
      "ps",
      "--quiet",
      "--filter",
      `label=halvo.server_id=${serverId}`,
      "--filter",
      "status=running",
    ],
    { log: "mariadb.log", timeoutMs: 30_000 },
  );
  const ids = out.split("\n").filter((l) => l.trim() !== "");
  if (ids.length !== 1) {
    throw new Error(`expected one running container of ${serverId}, found ${ids.length}`);
  }
  return ids[0] as string;
}

// --- node addresses -----------------------------------------------------------

/** The source address of `ip -4 -o route get` (pure, unit-tested). */
export function parseRouteSource(out: string): string {
  const src = / src (\d{1,3}(?:\.\d{1,3}){3})( |$)/m.exec(out)?.[1];
  if (src === undefined || src.startsWith("127.") || src.startsWith("169.254.")) {
    throw new Error(`no usable node address in ${JSON.stringify(out.trim())}`);
  }
  return src;
}

/**
 * The node's primary IPv4 address (the source of its default route), read in
 * the MariaDB container, which shares the node's network namespace. It is a
 * local address of the node that both the panel (on macOS through OrbStack's
 * VM network, in CI on the same host) and the containers reach; a container
 * reaches it through the S-15 INPUT path. The bridge address would not do:
 * the panel validates that every container_access entry is the host's own
 * address and port, and macOS cannot reach the VM's bridges.
 */
export async function nodeAddress(state: Pick<RunState, "composeProject">): Promise<string> {
  const out = await capture(
    "docker",
    ["exec", mariadbContainer(state), "ip", "-4", "-o", "route", "get", "192.0.2.1"],
    { log: "mariadb.log", timeoutMs: 30_000 },
  );
  return parseRouteSource(out);
}

// --- console probes -----------------------------------------------------------

/**
 * The output line that answers a probe sent after the nonce line `marker`
 * (pure, unit-tested): the test server echoes every input line in order, so
 * the first match after the marker's echo belongs to this probe.
 */
export function answerAfter(
  lines: readonly string[],
  marker: string,
  answer: RegExp,
): string | null {
  const start = lines.indexOf(`echo: ${marker}`);
  if (start < 0) {
    return null;
  }
  return lines.slice(start + 1).find((line) => answer.test(line)) ?? null;
}

export const DIAL_ANSWER = /^dial (ok|failed: connection unavailable)$/;

/**
 * Sends `line` to the test server over an authenticated console socket of
 * `page` (needs `server.console.command`) and returns the first output line
 * matching `answer` that follows it.
 */
export async function consoleProbe(
  page: Page,
  serverId: string,
  line: string,
  answer: RegExp,
): Promise<string> {
  const marker = `probe-${Math.random().toString(36).slice(2, 12)}`;
  const lines = await page.evaluate(
    async ({ id, marker, line, pattern, flags }) => {
      const res = await fetch(`/api/client/servers/${id}/console-token`, { method: "POST" });
      if (!res.ok) {
        throw new Error(`console-token: HTTP ${res.status}`);
      }
      const { token, socket_url: url } = (await res.json()) as {
        token: string;
        socket_url: string;
      };
      const answer = new RegExp(pattern, flags);
      return await new Promise<string[]>((resolve, reject) => {
        const ws = new WebSocket(url);
        const seen: string[] = [];
        let sent = false;
        const guard = setTimeout(() => {
          ws.close();
          reject(new Error(`no answer to the probe within 20 s (${seen.length} lines)`));
        }, 20_000);
        const done = () => {
          clearTimeout(guard);
          ws.close();
          resolve(seen);
        };
        ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
        ws.onerror = () => {
          clearTimeout(guard);
          reject(new Error("console socket error"));
        };
        ws.onmessage = (e) => {
          const msg = JSON.parse(String(e.data)) as {
            type: string;
            lines?: string[];
            code?: string;
          };
          if (msg.type === "auth_ok" && !sent) {
            sent = true;
            ws.send(JSON.stringify({ type: "command", line: marker }));
            ws.send(JSON.stringify({ type: "command", line }));
          } else if (msg.type === "error") {
            clearTimeout(guard);
            ws.close();
            reject(new Error(`console error ${msg.code ?? "unknown"}`));
          } else if (msg.type === "output") {
            seen.push(...(msg.lines ?? []));
            const start = seen.indexOf(`echo: ${marker}`);
            if (start >= 0 && seen.slice(start + 1).some((l) => answer.test(l))) {
              done();
            }
          }
        };
      });
    },
    { id: serverId, marker, line, pattern: answer.source, flags: answer.flags },
  );
  const found = answerAfter(
    lines.map((l) => l.replace(/\r?\n$/, "")),
    marker,
    answer,
  );
  if (found === null) {
    throw new Error(`no answer to ${JSON.stringify(line)} after the probe marker`);
  }
  return found;
}

/** One `dial <address>` from inside the server container: true if it connected. */
export async function dialFromServer(
  page: Page,
  serverId: string,
  address: string,
): Promise<boolean> {
  const out = await consoleProbe(page, serverId, `dial ${address}`, DIAL_ANSWER);
  return out === "dial ok";
}
