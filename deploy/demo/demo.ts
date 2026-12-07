// TASK-0208: persistent local demo. Runtime files are private, ignored build output.
import { spawn } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import {
  chmodSync,
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { request } from "node:https";
import { userInfo } from "node:os";
import { dirname, join, resolve } from "node:path";
import { createInterface } from "node:readline/promises";
import { fileURLToPath } from "node:url";
import {
  loopsUnderRoot,
  relayArgv,
  secondNodeRunArgs,
  unmountPlan,
} from "../../test/e2e/harness/node.ts";
import { waitFor } from "../../test/e2e/harness/wait.ts";

export const REPO = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
export const PROJECT = `halvo-demo-${createHash("sha256").update(REPO).digest("hex").slice(0, 10)}`;
export const RUN = join(REPO, "bin/demo/run");
const BIN = join(REPO, "bin/demo/linux");
export const PANEL = "https://127.0.0.1:28480";
export const NODE = "https://127.0.0.1:28443";
const ROOT = "/srv/halvo-demo";
const DIRS = {
  root: ROOT,
  state: `${ROOT}/node`,
  volumes: `${ROOT}/volumes`,
  servers: `${ROOT}/servers`,
  installLogs: `${ROOT}/install-logs`,
};
interface State {
  postgres: string;
  nodeId?: string;
}
interface Options {
  input?: string;
  terminal?: boolean;
  env?: NodeJS.ProcessEnv;
  log?: string;
}

// Commands never include credentials. Their stdout can contain an enrollment
// token, so capture by default, never echo commands/output on failure.
export function command(program: string, args: string[], opts: Options = {}): Promise<string> {
  return new Promise((accept, reject) => {
    const fd = opts.log === undefined ? undefined : openSync(join(RUN, opts.log), "a", 0o600);
    const child = spawn(program, args, {
      cwd: REPO,
      env: opts.env ?? process.env,
      stdio: opts.terminal ? "inherit" : ["pipe", fd ?? "pipe", fd ?? "pipe"],
    });
    let out = "";
    child.stdout?.on("data", (b: Buffer) => {
      out += b.toString();
    });
    // stderr can carry configuration values: keep it private in a file.
    child.stderr?.on("data", (b: Buffer) => {
      const log = openSync(join(RUN, "commands.log"), "a", 0o600);
      try {
        writeFileSync(log, b);
      } finally {
        closeSync(log);
      }
    });
    child.stdin?.end(opts.input);
    const timer = setTimeout(() => {
      child.kill("SIGTERM");
    }, 20 * 60_000);
    child.on("error", (err) => {
      clearTimeout(timer);
      if (fd !== undefined) closeSync(fd);
      reject(err);
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      if (fd !== undefined) closeSync(fd);
      if (code === 0) accept(out.trim());
      else {
        const log = openSync(join(RUN, "commands.log"), "a", 0o600);
        try {
          writeFileSync(log, out);
        } finally {
          closeSync(log);
        }
        reject(new Error(`${program} failed (${code}); see ${RUN}/commands.log and build.log`));
      }
    });
  });
}

function save(state: State) {
  writeFileSync(join(RUN, "state.json"), JSON.stringify(state), { mode: 0o600 });
}
function state(): State {
  return JSON.parse(readFileSync(join(RUN, "state.json"), "utf8")) as State;
}
function environment(): NodeJS.ProcessEnv {
  return {
    ...process.env,
    HALVO_DEV_POSTGRES_PASSWORD: state().postgres,
    HALVO_DEMO_PROJECT: PROJECT,
    HALVO_DEMO_RUN: RUN,
    HALVO_DEMO_BIN: BIN,
    HALVO_DEMO_SCRIPTS: join(REPO, "deploy/demo"),
  };
}
function compose(args: string[], terminal = false) {
  return command(
    "docker",
    [
      "compose",
      "--project-name",
      PROJECT,
      "--file",
      join(REPO, "deploy/demo/compose.yaml"),
      ...args,
    ],
    { env: environment(), terminal },
  );
}

/** Refuse foreign resources even when their names happen to match. */
export function assertOwned(labels: Record<string, string> | null, project = PROJECT) {
  if (labels?.["com.docker.compose.project"] !== project || labels["halvo.demo"] !== project) {
    throw new Error("refusing resource without both demo ownership labels");
  }
}
async function inventory(): Promise<string[]> {
  const ids = (
    await command("docker", [
      "ps",
      "-aq",
      "--filter",
      `label=com.docker.compose.project=${PROJECT}`,
    ])
  )
    .split(/\s+/)
    .filter(Boolean);
  for (const id of ids) {
    const labels = JSON.parse(
      await command("docker", ["inspect", "--format", "{{json .Config.Labels}}", id]),
    ) as Record<string, string> | null;
    assertOwned(labels);
  }
  const networks = (
    await command("docker", [
      "network",
      "ls",
      "-q",
      "--filter",
      `label=com.docker.compose.project=${PROJECT}`,
    ])
  )
    .split(/\s+/)
    .filter(Boolean);
  for (const network of networks) {
    const labels = JSON.parse(
      await command("docker", ["network", "inspect", "--format", "{{json .Labels}}", network]),
    ) as Record<string, string> | null;
    assertOwned(labels);
  }
  return ids;
}
async function nodeContainer(): Promise<string> {
  await inventory();
  const id = await compose(["ps", "--quiet", "node"]);
  if (!id) throw new Error("demo node is stopped; run task demo:up");
  return id;
}
async function inside(args: string[], opts: Options = {}) {
  return command(
    "docker",
    [
      "exec",
      "-i",
      "--env",
      "HALVO_DATABASE_URL",
      "--env",
      "HALVO_PUBLIC_URL",
      "--env",
      "HALVO_MASTER_KEY_FILE",
      await nodeContainer(),
      ...args,
    ],
    {
      ...opts,
      env: {
        ...process.env,
        HALVO_DATABASE_URL: `postgres://halvo:${state().postgres}@postgres:5432/halvo?sslmode=disable`,
        HALVO_PUBLIC_URL: PANEL,
        HALVO_MASTER_KEY_FILE: "/demo/master.key",
      },
    },
  );
}
export async function halvo(args: string[], opts: Options = {}) {
  const { uid, gid } = userInfo();
  // Go's flag parser stops at the first positional argument (node token ID).
  const offset = ["node", "setup", "server"].includes(args[0] ?? "") ? 2 : 1;
  const cliArgs = [...args.slice(0, offset), "--dev", ...args.slice(offset)];
  return inside(
    [
      "setpriv",
      "--reuid",
      String(uid),
      "--regid",
      String(gid),
      "--clear-groups",
      "/opt/halvo/halvo",
      ...cliArgs,
    ],
    opts,
  );
}

export function healthy(): Promise<boolean> {
  if (!existsSync(join(RUN, "tls/ca.crt"))) return Promise.resolve(false);
  return new Promise((accept) => {
    const req = request(
      `${PANEL}/api/client/health`,
      {
        ca: readFileSync(join(RUN, "tls/ca.crt")),
        timeout: 2000,
      },
      (res) => {
        res.resume();
        accept(res.statusCode === 200);
      },
    );
    req.on("error", () => accept(false));
    req.on("timeout", () => req.destroy());
    req.end();
  });
}

async function certificates() {
  if (existsSync(join(RUN, "tls/server.crt"))) return;
  mkdirSync(join(RUN, "tls"), { recursive: true, mode: 0o700 });
  const tls = (name: string) => join(RUN, "tls", name);
  const cfg = join(REPO, "deploy/demo/tls.cnf");
  await command("openssl", [
    "req",
    "-x509",
    "-newkey",
    "rsa:2048",
    "-nodes",
    "-days",
    "365",
    "-config",
    cfg,
    "-subj",
    `/CN=Halvo demo CA ${PROJECT}`,
    "-extensions",
    "ca",
    "-keyout",
    tls("ca.key"),
    "-out",
    tls("ca.crt"),
  ]);
  await command("openssl", [
    "req",
    "-new",
    "-newkey",
    "rsa:2048",
    "-nodes",
    "-config",
    cfg,
    "-keyout",
    tls("server.key"),
    "-out",
    tls("server.csr"),
  ]);
  await command("openssl", [
    "x509",
    "-req",
    "-in",
    tls("server.csr"),
    "-CA",
    tls("ca.crt"),
    "-CAkey",
    tls("ca.key"),
    "-CAcreateserial",
    "-days",
    "365",
    "-extfile",
    cfg,
    "-extensions",
    "server",
    "-out",
    tls("server.crt"),
  ]);
  for (const name of ["ca.key", "server.key", "ca.crt", "server.crt"]) chmodSync(tls(name), 0o600);
}

async function build() {
  const arch = await command("docker", ["version", "--format", "{{.Server.Arch}}"]);
  if (arch !== "arm64" && arch !== "amd64") throw new Error("unsupported Docker architecture");
  mkdirSync(BIN, { recursive: true });
  for (const [name, pkg] of [
    ["halvo", "./cmd/halvo"],
    ["halvod", "./cmd/halvod"],
    ["nodenet", "./test/e2e/tools/nodenet"],
  ]) {
    await command("go", ["build", "-trimpath", "-o", join(BIN, name), pkg], {
      env: { ...process.env, GOOS: "linux", GOARCH: arch, CGO_ENABLED: "0" },
      log: "build.log",
    });
  }
  await command(
    "go",
    ["run", "./tools/binaries", "fetch", "-platform", `linux/${arch}`, "-dir", BIN],
    { log: "build.log" },
  );
  // Reuse the pinned E2E dind image and device helper, with a demo-only tag.
  await command(
    "docker",
    [
      "build",
      "--tag",
      "halvo/demo-node:local",
      "--file",
      "test/e2e/node/dind.Dockerfile",
      "test/e2e/node",
    ],
    { log: "build.log" },
  );
}

async function startService(name: string, args: string[], user = "root") {
  const { uid, gid } = userInfo();
  await inside(["sh", "-c", 'mkdir -p /demo/logs; chown "$1" /demo/logs', "sh", `${uid}:${gid}`]);
  const id = await nodeContainer();
  await command(
    "docker",
    [
      "exec",
      "-d",
      "--user",
      user,
      "--env",
      "HALVO_DATABASE_URL",
      "--env",
      "HALVO_PUBLIC_URL",
      "--env",
      "HALVO_MASTER_KEY_FILE",
      id,
      "sh",
      "-c",
      'log=$1; shift; exec "$@" >>"$log" 2>&1',
      "sh",
      `/demo/logs/${name}.log`,
      ...args,
    ],
    {
      env: {
        ...process.env,
        HALVO_DATABASE_URL: `postgres://halvo:${state().postgres}@postgres:5432/halvo?sslmode=disable`,
        HALVO_PUBLIC_URL: PANEL,
        HALVO_MASTER_KEY_FILE: "/demo/master.key",
      },
    },
  );
}

async function online() {
  const listing = await halvo(["node", "list"]);
  return listing
    .split("\n")
    .some((line) => line.startsWith(`${state().nodeId} `) && /\bonline\b/.test(line));
}
function summary() {
  console.log(
    `Panel: ${PANEL}\nSetup: ${PANEL}/setup\nFirst admin: run task demo:code (halvo setup code), then choose your own password in the wizard.`,
  );
  console.log(
    `Node ${state().nodeId}: enrolled and online\nMinecraft: 127.0.0.1:28565 (allocation 0.0.0.0:28565 inside the isolated node)`,
  );
  console.log(
    `Daemon: ${NODE} (same demo certificate; accept it for console/files if the browser asks)`,
  );
  console.log(
    `Demo CA: ${RUN}/tls/ca.crt — compare the certificate fingerprint before accepting the browser warning.\nStop: task demo:down\nDelete demo data: task demo:reset`,
  );
}
async function up() {
  const info = await command("docker", ["info", "--format", "{{.OperatingSystem}}"]);
  if (process.platform !== "darwin" || !/orbstack/i.test(info))
    throw new Error("this local demo requires macOS with OrbStack");
  if (userInfo().uid === 0 || userInfo().gid === 0)
    throw new Error("run the demo as a non-root user");
  if (await healthy()) {
    if (!(await online()))
      throw new Error("panel is up but node is offline; inspect demo logs, then demo:down/up");
    summary();
    return;
  }
  console.log("Building demo binaries and the isolated Linux node...");
  const wrapper = process.env.HALVO_DEMO_BUILD_RUNNER;
  await command(wrapper ?? "task", wrapper ? ["task", "demo:build"] : ["demo:build"], {
    log: "build.log",
  });
  await certificates();
  await inventory();
  await compose(["up", "--detach", "--wait", "postgres", "node"]);
  await waitFor(
    "the demo's private dockerd",
    async () => (await inside(["docker", "info", "--format", "{{.ServerVersion}}"])).length > 0,
    { timeoutMs: 120_000 },
  );
  await halvo(["migrate", "--master-key-file", "/demo/master.key"]);
  const { uid, gid } = userInfo();
  await startService(
    "panel",
    [
      "/opt/halvo/halvo",
      "serve",
      "--listen",
      "127.0.0.1:28481",
      "--tls-cert",
      "/demo/tls/server.crt",
      "--tls-key",
      "/demo/tls/server.key",
      "--master-key-file",
      "/demo/master.key",
      "--restic-path",
      "/opt/halvo/restic",
      "--dev",
    ],
    `${uid}:${gid}`,
  );
  for (const [name, port, target] of [
    ["panel", 28480, 28481],
    ["data", 28443, 28444],
    ["sftp", 28022, 28023],
  ] as const) {
    const [program, args] = relayArgv(
      "/opt/halvo/nodenet",
      `0.0.0.0:${port}`,
      `127.0.0.1:${target}`,
      `/run/halvo-demo/${name}.sock`,
    );
    await startService(`relay-${name}`, [program, ...args]);
  }
  await waitFor("the TLS panel", healthy, { timeoutMs: 90_000 });
  const nodes = await halvo(["node", "list"]);
  const current = state();
  if (!current.nodeId) {
    // A retry after an interrupted create recovers the existing named node.
    current.nodeId = nodes
      .split("\n")
      .find((line) => /\sDemo node\s/.test(line))
      ?.split(/\s+/)[0];
    if (!current.nodeId) {
      const created = await halvo(["node", "create", "--name", "Demo node", "--public-url", NODE]);
      current.nodeId = /^node_id: (\S+)$/m.exec(created)?.[1];
      if (!current.nodeId) throw new Error("node create returned no node ID");
    }
    save(current);
  }
  const enrolled = await inside([
    "sh",
    "-c",
    "test -f /srv/halvo-demo/node/node.json && printf yes || true",
  ]);
  if (enrolled !== "yes") {
    const issued = await halvo(["node", "token", current.nodeId]);
    const token = /^enrollment_token: (\S+)$/m.exec(issued)?.[1];
    if (!token) throw new Error("no enrollment token returned");
    // Token goes over stdin, never in argv or terminal output.
    await inside(["sh", "-c", "umask 077; cat > /run/halvo-demo/enroll.token"], {
      input: `${token}\n`,
    });
    const fp = await command("openssl", [
      "x509",
      "-in",
      join(RUN, "tls/server.crt"),
      "-noout",
      "-fingerprint",
      "-sha256",
    ]);
    const fingerprint = fp.split("=")[1]?.trim();
    if (!fingerprint) throw new Error("no certificate fingerprint");
    await inside([
      "/opt/halvo/halvod",
      "enroll",
      "--panel",
      PANEL,
      "--fingerprint",
      fingerprint,
      "--token-file",
      "/run/halvo-demo/enroll.token",
      "--state-dir",
      DIRS.state,
      "--dev",
    ]);
    await inside(["rm", "--", "/run/halvo-demo/enroll.token"]);
  }
  const args = secondNodeRunArgs(DIRS, uid, gid, []);
  // Shared harness flags with only demo paths/listeners/certificate changed.
  const changes: Record<string, string> = {
    "--listen": "127.0.0.1:28444",
    "--sftp-listen": "127.0.0.1:28023",
    "--tls-cert": "/demo/tls/server.crt",
    "--tls-key": "/demo/tls/server.key",
    "--restic-path": `${ROOT}/bin/restic`,
    "--mount-root": `${ROOT}/mounts`,
  };
  for (let i = 0; i < args.length; i++)
    if (changes[args[i]] !== undefined) args[i + 1] = changes[args[i]];
  await inside(["mkdir", "-p", `${ROOT}/mounts`]);
  await startService("daemon", ["/opt/halvo/halvod", ...args]);
  await waitFor("the enrolled demo node", online, { timeoutMs: 120_000 });
  summary();
}

async function down() {
  if ((await inventory()).length === 0) return;
  const id = await compose(["ps", "--quiet", "node"]);
  if (id) {
    // This dockerd belongs only to the demo. Never query/reap host servers.
    const pids = await inside(["ps", "-eo", "pid,comm"]);
    for (const line of pids.split("\n")) {
      const m = /^\s*(\d+)\s+(halvod|halvo|nodenet)\s*$/.exec(line);
      if (m?.[1]) await inside(["kill", "-TERM", m[1]]);
    }
    await waitFor(
      "demo services to exit",
      async () => {
        const processes = await inside(["ps", "-eo", "pid,comm"]);
        return !/^\s*\d+\s+(halvod|halvo|nodenet)\s*$/m.test(processes);
      },
      { timeoutMs: 30_000 },
    );
    // Stop the daemon first so its crash policy cannot restart a server.
    const servers = (await inside(["docker", "ps", "-aq"])).split(/\s+/).filter(Boolean);
    if (servers.length) await inside(["docker", "stop", "--time", "60", ...servers]);
    if (servers.length) await inside(["docker", "rm", ...servers]);
    const plan = unmountPlan(await inside(["cat", "/proc/mounts"]), DIRS);
    for (const path of plan.nested) await inside(["umount", "--", path]);
    for (const device of loopsUnderRoot(
      await inside(["losetup", "--list", "--noheadings", "--raw", "--output", "NAME,BACK-FILE"]),
      DIRS,
    )) {
      await inside(["losetup", "--detach", device]);
    }
    if (plan.root) await inside(["umount", "--", ROOT]);
    const rootLoop = await inside([
      "losetup",
      "--associated",
      "/disk/root.img",
      "--noheadings",
      "--output",
      "NAME",
    ]);
    for (const device of rootLoop.split(/\s+/).filter(Boolean))
      await inside(["losetup", "--detach", device]);
  }
  // `down` removes containers and network, named volumes stay intact.
  await compose(["down", "--timeout", "60"]);
  console.log("Demo stopped; PostgreSQL, node identity and server files retained.");
}
async function reset() {
  if (process.env.HALVO_DEMO_FORCE !== "1") {
    if (!process.stdin.isTTY) throw new Error("reset needs a terminal confirmation or FORCE=1");
    const rl = createInterface({ input: process.stdin, output: process.stdout });
    try {
      if ((await rl.question(`Delete ALL data of ${PROJECT}? Type ${PROJECT}: `)) !== PROJECT)
        throw new Error("reset canceled");
    } finally {
      rl.close();
    }
  }
  await down();
  // Verify every named volume before allowing Compose to delete it.
  const volumes = (
    await command("docker", [
      "volume",
      "ls",
      "-q",
      "--filter",
      `label=com.docker.compose.project=${PROJECT}`,
    ])
  )
    .split(/\s+/)
    .filter(Boolean);
  for (const volume of volumes) {
    const labels = JSON.parse(
      await command("docker", ["volume", "inspect", "--format", "{{json .Labels}}", volume]),
    ) as Record<string, string> | null;
    assertOwned(labels);
  }
  await compose(["down", "--volumes"]);
  rmSync(RUN, { recursive: true });
  console.log(`Deleted only ${PROJECT}'s data.`);
}
async function main() {
  process.umask(0o077);
  const action = process.argv[2];
  if (!["up", "down", "reset", "build", "code"].includes(action ?? ""))
    throw new Error("usage: demo.ts up|down|reset|build|code");
  if (!existsSync(RUN) && (action === "down" || action === "reset")) {
    console.log("No demo data exists.");
    return;
  }
  mkdirSync(RUN, { recursive: true, mode: 0o700 });
  const lock = join(REPO, "bin/demo/control.lock");
  // Only CLI operations serialize. No lock is held by the running stack;
  // the nested build command is covered by its parent operation.
  if (action !== "build") {
    try {
      mkdirSync(lock, { mode: 0o700 });
    } catch {
      throw new Error(
        "another demo command is active; after a crash, remove bin/demo/control.lock only after confirming that command exited",
      );
    }
  }
  try {
    if (!existsSync(join(RUN, "state.json"))) save({ postgres: randomBytes(32).toString("hex") });
    if (action === "build") await build();
    else if (action === "up") await up();
    else if (action === "down") await down();
    else if (action === "reset") await reset();
    else if (action === "code")
      await halvo(["setup", "code", ...process.argv.slice(3)], { terminal: true });
  } finally {
    if (action !== "build") rmSync(lock, { recursive: true });
  }
}
if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err: unknown) => {
    console.error(err instanceof Error ? err.message : "demo failed");
    process.exitCode = 1;
  });
}
