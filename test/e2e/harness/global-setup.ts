// Playwright global setup: brings up the real stack (TASK-0011 criterion 3,
// TASK-0020).
//
//   node check (Linux + passwordless sudo, or the OrbStack node container on
//   macOS, harness/node.ts) → PostgreSQL 18 (deploy/dev/compose.yaml)
//   → binaries and both test images → `halvo migrate` → root admin + normal
//   user (passwords on stdin) → `halvo serve` on loopback (in
//   `task e2e:sched-db`, SPEC-0007/TASK-0066: test/e2e/tools/schedpanel,
//   the same composition with a harness-controlled schedule clock; in
//   `task e2e:auth`, SPEC-0009/TASK-0089: the public URL on localhost, the
//   accounts of harness/auth.ts and the fake IdP binary; in
//   `task e2e:admin`, SPEC-0010/TASK-0096: HALVO_LOG_DIR in the run
//   directory and the accounts of harness/admin-accounts.ts).
//
// The daemon is enrolled and started as root by the M1 flow spec, from the
// command the UI shows (harness/daemon.ts); the node (its root directory,
// and on macOS its container) is prepared here. The returned function tears
// everything down, including the containers, volumes, loop devices and the
// bridge the daemon created, and runs the final secret scan over all
// artifacts.

import { randomBytes } from "node:crypto";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir, userInfo } from "node:os";
import { join } from "node:path";
import { activityFromEnv } from "./activity.ts";
import {
  ADMIN_ACCOUNTS,
  ADMIN_ROOT_ACCOUNTS,
  adminAccount,
  adminPasswordLabel,
  adminSuiteFromEnv,
  PANEL_LOG_COPY,
  panelLogDir,
} from "./admin-accounts.ts";
import {
  AUTH_ACCOUNTS,
  AUTH_ROOT_ACCOUNTS,
  authAccount,
  authFromEnv,
  authPasswordLabel,
} from "./auth-accounts.ts";
import {
  asRoot,
  checkOperatorEnv,
  checkRootHost,
  cleanupRoot,
  daemonDirs,
  newNode,
  ownedContainerPid,
  prepareNode,
  stopDaemon,
} from "./daemon.ts";
import { dataFsFromEnv } from "./datafs.ts";
import {
  dockerUsernsRemap,
  removeServerContainers,
  startPostgres,
  stopPostgres,
} from "./docker.ts";
import { acquireHostLock, releaseHostLock, reportOverlaps } from "./hostlock.ts";
import {
  checkNetworkHost,
  cleanupTopology,
  networkSuiteFromEnv,
  setupTopology,
} from "./macvlan.ts";
import { NODE_BACKUP_WORK_DIR, NODE_BIN_DIR, nodeHost, nodeMode } from "./node.ts";
import { cleanupSecondNode, prepareSecondNode, transfersFromEnv } from "./node2.ts";
import { FAKE_IDP } from "./oidc.ts";
import { PARITY_HALVOD, PULL_ORIGINS_ENV, parityFromEnv, pullOriginURL } from "./parity.ts";
import { capture, run, type Service, start, stopPid } from "./proc.ts";
import { redactTree, scanTree } from "./redact.ts";
import {
  ARTIFACTS_DIR,
  BIN_DIR,
  LAN_LISTEN,
  LOGS_DIR,
  PORT_PROBE,
  REPO_ROOT,
  RUN_DIR_ENV,
  type RunState,
  readPlanted,
  readSecrets,
  readState,
  registerSecret,
  SFTP_CLIENT,
  suiteFromEnv,
  TEST_RESULTS_DIR,
  updateState,
  writeState,
} from "./run-state.ts";
import { removeMariaDB, SCHED_PANEL_NAME, schedDbFromEnv } from "./scheddb.ts";
import { StopWaiting, waitFor } from "./wait.ts";

const ADMIN = { username: "e2e-admin", email: "e2e-admin@example.test" };
const USER = { username: "e2e-user", email: "e2e-user@example.test" };
// SPEC-0005 (TASK-0046): owner and invited subuser of the core-operations flows.
const OWNER = { username: "e2e-owner", email: "e2e-owner@example.test" };
const SUBUSER = { username: "e2e-subuser", email: "e2e-subuser@example.test" };

/** 32 random bytes, base64url: 43 characters, inside the 15–256 code point password limit. */
const randomSecret = () => randomBytes(32).toString("base64url");

function freePort(): Promise<number> {
  return new Promise((resolvePort, reject) => {
    const server = createServer();
    server.unref();
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      server.close(() => {
        if (address !== null && typeof address === "object") {
          resolvePort(address.port);
        } else {
          reject(new Error("no port"));
        }
      });
    });
  });
}

async function build(): Promise<void> {
  if (process.env.HALVO_E2E_SKIP_BUILD === "1") {
    return; // `task e2e` has built bin/ and the test image already.
  }
  const task = process.env.TASK_BIN ?? "task";
  await run(task, ["build"], { cwd: REPO_ROOT, log: "build.log", timeoutMs: 15 * 60_000 });
  // Builds halvo/test-server:m1 and halvo/test-installer:m2.
  await run(task, ["test:image"], { cwd: REPO_ROOT, log: "build.log", timeoutMs: 15 * 60_000 });
}

/** The SPEC-0003 SFTP client (tools/sftpclient) for the host the runner is on. */
async function buildSftpClient(): Promise<void> {
  await run("go", ["build", "-trimpath", "-o", SFTP_CLIENT, "./test/e2e/tools/sftpclient"], {
    cwd: REPO_ROOT,
    log: "build.log",
    timeoutMs: 10 * 60_000,
  });
  // SPEC-0005 AC-36: the port probe for the host (the node build is in
  // prepareNode, next to the node's halvod).
  await run("go", ["build", "-trimpath", "-o", PORT_PROBE, "./test/e2e/tools/portprobe"], {
    cwd: REPO_ROOT,
    log: "build.log",
    timeoutMs: 10 * 60_000,
  });
}

export default async function globalSetup(): Promise<() => Promise<void>> {
  const { uid, gid } = userInfo();
  if (uid === 0 || gid === 0) {
    // D15: the daemon rejects UID/GID 0 for containers; the runner UID is used for them.
    throw new Error("run the E2E suite as a non-root user (SPEC-0001 D15)");
  }

  const suite = suiteFromEnv();
  const backupsEnabled = process.env.HALVO_E2E_BACKUP_FIXTURE === "1";
  const schedDb = schedDbFromEnv();
  if (backupsEnabled && schedDb) {
    throw new Error("the backup fixture panel and the schedule-clock panel are separate suites");
  }
  // SPEC-0008 (TASK-0075): its own suite on the shipped `halvo serve`.
  const activity = activityFromEnv();
  if (activity && (backupsEnabled || schedDb)) {
    throw new Error(
      "the activity suite runs on halvo serve, apart from the backup and schedule suites",
    );
  }
  // SPEC-0009 (TASK-0089): its own suite on the shipped `halvo serve`.
  const auth = authFromEnv();
  if (auth && (backupsEnabled || schedDb || activity)) {
    throw new Error(
      "the auth suite runs on halvo serve, apart from the backup, schedule and activity suites",
    );
  }
  // SPEC-0010 (TASK-0096): its own suite on the shipped `halvo serve`.
  const adminSuite = adminSuiteFromEnv();
  if (adminSuite && (backupsEnabled || schedDb || activity || auth)) {
    throw new Error(
      "the admin suite runs on halvo serve, apart from the backup, schedule, activity and auth suites",
    );
  }
  // SPEC-0011 (TASK-0110): its own suite on the backup fixture panel (the
  // gateway backups move with the server) with a second node in docker:dind.
  const transfers = transfersFromEnv();
  if (transfers && (!backupsEnabled || schedDb || activity || auth || adminSuite)) {
    throw new Error(
      "the transfer suite runs on the backup fixture panel, apart from the schedule, activity, auth and admin suites",
    );
  }
  // SPEC-0013 (TASK-0126): its own suite on the shipped `halvo serve`.
  const network = networkSuiteFromEnv();
  if (network && (backupsEnabled || schedDb || activity || auth || adminSuite || transfers)) {
    throw new Error(
      "the network suite runs on halvo serve, apart from the backup, schedule, activity, auth, admin and transfer suites",
    );
  }
  // SPEC-0014 (TASK-0138): its own suite on the shipped `halvo serve`, with
  // the halvo_e2e halvod (D39) and the TASK-0110 second node, so only in
  // the sudo node mode (two nodes cannot share one dockerd, SPEC-0011 D43).
  const parity = parityFromEnv();
  if (parity && (backupsEnabled || schedDb || activity || auth || adminSuite || network)) {
    throw new Error(
      "the parity suite runs on halvo serve, apart from the backup, schedule, activity, auth, admin and network suites",
    );
  }
  if (parity && nodeMode() !== "sudo") {
    throw new Error(
      "task e2e:parity needs the sudo node mode (a Linux host with passwordless sudo; two nodes, SPEC-0011 D43)",
    );
  }
  rmSync(ARTIFACTS_DIR, { recursive: true, force: true });
  mkdirSync(LOGS_DIR, { recursive: true });
  const runId = randomBytes(4).toString("hex");
  // One node per Docker host: overlapping runs break each other's daemon.
  await acquireHostLock(runId);
  const node = parity ? nodeHost("sudo", runId, PARITY_HALVOD) : newNode(runId);
  const dataFs = dataFsFromEnv();
  await checkRootHost(node);
  const usernsRemap = await dockerUsernsRemap();

  // This explicit private bind shares metadata with the Linux panel. Gateway
  // sockets and repositories stay on its native Linux disk volume.
  const dir = mkdtempSync(
    join(backupsEnabled && node.mode === "container" ? BIN_DIR : tmpdir(), "halvo-e2e-"),
  );
  process.env[RUN_DIR_ENV] = dir; // inherited by the workers; holds no secret itself
  const startedAt = new Date();
  const composeProject = `halvo-e2e-${runId}`;
  const [panelPort, daemonPort, sftpPort] = [await freePort(), await freePort(), await freePort()];
  // SPEC-0009 D6: a passkey's RP ID is a host name, so the auth suite's
  // public URL is localhost (a secure context over HTTP); the panel still
  // listens on 127.0.0.1 only. SPEC-0014 D61: the parity suite's panel is on
  // localhost too, so its download from the node (127.0.0.1) is cross-site.
  const panelURL =
    auth || parity ? `http://localhost:${panelPort}` : `http://127.0.0.1:${panelPort}`;
  // SPEC-0014 D39, D76: the only origin the halvo_e2e daemon's pulls reach;
  // workers inherit it, harness/node.ts passes it through sudo.
  const pullOrigin = parity ? pullOriginURL(await freePort()) : undefined;
  if (pullOrigin !== undefined) process.env[PULL_ORIGINS_ENV] = pullOrigin;
  const state: RunState = {
    startedAt: startedAt.toISOString(),
    composeProject,
    panelURL,
    daemonListen: `127.0.0.1:${daemonPort}`,
    daemonURL: `http://127.0.0.1:${daemonPort}`,
    sftpListen: `127.0.0.1:${sftpPort}`,
    admin: ADMIN,
    user: USER,
    owner: OWNER,
    subuser: SUBUSER,
    containerUid: uid,
    containerGid: gid,
    pids: [],
    suite,
    daemonDirs: daemonDirs(runId),
    node,
    dataFs,
    usernsRemap,
    backupsEnabled,
    backupsOnly: process.env.HALVO_E2E_ONLY_BACKUPS === "1",
    schedDb,
    activity,
    auth,
    adminSuite,
    ...(adminSuite ? { panelLogDir: panelLogDir(dir) } : {}),
    ...(transfers ? { transfers } : {}),
    network,
    ...(parity ? { parity, pullOrigin } : {}),
  };
  writeState(state, dir);
  if (network) {
    // Before anything is changed: the sudo node mode and a free topology.
    await checkNetworkHost(state).catch(async (err: unknown) => {
      await releaseHostLock(runId).catch(() => undefined);
      throw err;
    });
  }

  const pgPassword = randomSecret();
  registerSecret("postgres-password", pgPassword, dir);
  const adminPassword = randomSecret();
  registerSecret("admin-password", adminPassword, dir);
  const userPassword = randomSecret();
  registerSecret("user-password", userPassword, dir);
  const ownerPassword = randomSecret();
  registerSecret("owner-password", ownerPassword, dir);
  const subuserPassword = randomSecret();
  registerSecret("subuser-password", subuserPassword, dir);
  if (auth) {
    for (const name of AUTH_ACCOUNTS) {
      registerSecret(authPasswordLabel(name), randomSecret(), dir);
    }
  }
  if (adminSuite) {
    for (const name of ADMIN_ACCOUNTS) {
      registerSecret(adminPasswordLabel(name), randomSecret(), dir);
    }
  }

  let panel: Service | undefined;
  const teardown = async () => {
    const errors: string[] = [];
    const attempt = async (what: string, fn: () => Promise<unknown>) => {
      try {
        await fn();
      } catch (err) {
        errors.push(`${what}: ${err instanceof Error ? err.message : String(err)}`);
      }
    };
    const final = readState(dir);
    // SPEC-0011 (TASK-0110): the second node first; it needs nothing else.
    await attempt("clean up the second node", async () => {
      errors.push(...(await cleanupSecondNode(final)));
    });
    await attempt("stop halvod", () => stopDaemon(final));
    // After every start and stop of the run, before the root is unmounted.
    await attempt("operator env file unchanged (parity D2-10)", () => checkOperatorEnv(final));
    for (const pid of final.pids) {
      await attempt(`stop process ${pid}`, () => stopPid(pid));
    }
    if (panel?.child.pid !== undefined) {
      if (
        backupsEnabled &&
        node.mode === "container" &&
        panel.child.exitCode === null &&
        panel.child.signalCode === null &&
        existsSync(join(dir, "backup-panel.pid"))
      ) {
        const pid = readFileSync(join(dir, "backup-panel.pid"), "utf8").trim();
        if (!/^[1-9]\d*$/.test(pid)) throw new Error("invalid owned backup panel PID");
        await attempt("stop container panel", async () => {
          // --pid host: signal only the PID the owned container's own
          // inventory confirms, never a value the file alone asserts.
          if (node.container === undefined) throw new Error("missing owned node container");
          const owned = ownedContainerPid(
            await capture("docker", ["top", node.container, "-eo", "pid,comm"], {
              log: "backup-panel-stop.log",
              timeoutMs: 15_000,
            }),
            "e2e-backuppanel",
          );
          if (owned === undefined || String(owned) !== pid)
            throw new Error("backup panel PID is not owned by this run's node container");
          await asRoot(node, "kill", ["-TERM", "--", pid], "backup-panel-stop.log");
        });
        await attempt("wait for container panel", () =>
          waitFor(
            "container panel exit",
            async () => {
              return panel?.child.exitCode !== null || panel?.child.signalCode !== null;
            },
            { timeoutMs: 20_000 },
          ),
        );
      }
      await attempt("stop panel", () => stopPid(panel?.child.pid as number));
    }
    // Server, installer and fixup containers all carry halvo.server_id.
    await attempt("remove server containers", () => removeServerContainers(startedAt));
    if (network) {
      // SPEC-0013 D29: the sandboxes, halvo-macvlan, the parent filter and
      // the veth topology, after the servers that used them.
      await attempt("remove the macvlan topology", async () => {
        errors.push(...(await cleanupTopology(final, startedAt)));
      });
    }
    if (schedDb) {
      // The run's MariaDB host (db-flow.spec.ts removes it too).
      await attempt("remove the MariaDB host", () => removeMariaDB(final));
    }
    await attempt("clean up the daemon's root state", async () => {
      errors.push(...(await cleanupRoot(final)));
    });
    await attempt("stop PostgreSQL", () => stopPostgres(composeProject));
    await attempt("report overlapping runs", () => reportOverlaps(runId, startedAt));
    await attempt("release the Docker host", () => releaseHostLock(runId));

    // SPEC-0010 D50 (TASK-0096): the panel's log files, unredacted, into the
    // scanned artifacts before the run directory goes (artifacts.spec.ts
    // copies them too; a failed run is scanned here).
    if (final.panelLogDir !== undefined) {
      const logDir = final.panelLogDir;
      await attempt("copy the panel logs", async () => {
        if (!existsSync(logDir)) return;
        const target = join(LOGS_DIR, PANEL_LOG_COPY);
        mkdirSync(target, { recursive: true });
        cpSync(logDir, target, { recursive: true });
      });
    }
    // Final pass over everything a run leaves behind, also after a failure
    // (e.g. Playwright's error-context files), then the scan (criterion 7).
    const secrets = readSecrets(dir);
    await attempt("redact test results", async () => redactTree(TEST_RESULTS_DIR, secrets));
    // SPEC-0008 D39 (TASK-0075): planted values are scanned for, never redacted.
    const findings = scanTree(ARTIFACTS_DIR, [...secrets, ...readPlanted(dir)]);
    rmSync(dir, { recursive: true, force: true });
    for (const f of findings) {
      errors.push(`secret ${f.label} found in artifacts/${f.where}`);
    }
    if (errors.length > 0) {
      throw new Error(`E2E teardown failed:\n  ${errors.join("\n  ")}`);
    }
  };

  try {
    if (network) await setupTopology(state);
    await prepareNode(state, runId);
    // Parity D2-10: the specs read the run state from disk, so the operator
    // env file reaches every `halvod run` (harness/daemon.ts).
    updateState((s) => {
      s.operatorEnv = state.operatorEnv;
    }, dir);
    const pgAddress = await startPostgres(composeProject, pgPassword);
    const databaseURL = `postgres://halvo:${pgPassword}@${pgAddress}/halvo?sslmode=disable`;
    registerSecret("database-url", databaseURL, dir);

    await build();
    await buildSftpClient();
    if (backupsEnabled && node.mode !== "container") {
      await run(
        "go",
        [
          "build",
          "-trimpath",
          "-o",
          join(BIN_DIR, "e2e-backuppanel"),
          "./test/e2e/tools/backuppanel",
        ],
        {
          cwd: REPO_ROOT,
          log: "build.log",
          timeoutMs: 10 * 60_000,
        },
      );
    }

    if (transfers) {
      // SPEC-0011 D43 (TASK-0110): the malicious source of T-X01 runs on
      // the runner's host; the second node needs the panel's port only.
      await run(
        "go",
        [
          "build",
          "-trimpath",
          "-o",
          join(BIN_DIR, "e2e-transferprobe"),
          "./test/e2e/tools/transferprobe",
        ],
        { cwd: REPO_ROOT, log: "build.log", timeoutMs: 10 * 60_000 },
      );
      await prepareSecondNode(state, runId, panelPort, await freePort());
    }
    if (parity) {
      // SPEC-0014 AC-11 (TASK-0138): auto-deploy by tags needs a second
      // node; it is the TASK-0110 docker:dind node (harness/node2.ts), which
      // the M1-dependent parity flow enrolls. Its teardown is
      // cleanupSecondNode above.
      await prepareSecondNode(state, runId, panelPort, await freePort());
    }

    if (network) {
      // SPEC-0013 (TASK-0126): the LAN-side listener of the macvlan flow.
      await run("go", ["build", "-trimpath", "-o", LAN_LISTEN, "./test/e2e/tools/lanlisten"], {
        cwd: REPO_ROOT,
        log: "build.log",
        timeoutMs: 10 * 60_000,
      });
    }

    if (auth) {
      // SPEC-0009 AC-16 (D78): the fake OIDC provider on loopback.
      await run("go", ["build", "-trimpath", "-o", FAKE_IDP, "./test/e2e/tools/fakeidp"], {
        cwd: REPO_ROOT,
        log: "build.log",
        timeoutMs: 10 * 60_000,
      });
    }

    if (schedDb) {
      await run(
        "go",
        [
          "build",
          "-trimpath",
          "-o",
          join(BIN_DIR, SCHED_PANEL_NAME),
          "./test/e2e/tools/schedpanel",
        ],
        { cwd: REPO_ROOT, log: "build.log", timeoutMs: 10 * 60_000 },
      );
    }

    const masterKey = join(dir, "master.key");
    const panelEnv = {
      ...process.env,
      HALVO_DATABASE_URL: databaseURL,
      HALVO_PUBLIC_URL: panelURL,
      // SPEC-0010 D50 (TASK-0096): panel logs in the run directory; serve
      // creates the directory 0700. Only the admin suite sets it, so the
      // other suites keep the default (stderr only for a non-root panel).
      ...(state.panelLogDir === undefined ? {} : { HALVO_LOG_DIR: state.panelLogDir }),
    };
    const halvo = join(BIN_DIR, "halvo");
    await run(halvo, ["migrate", "--master-key-file", masterKey, "--dev"], {
      env: panelEnv,
      log: "halvo-migrate.log",
      timeoutMs: 120_000,
    });
    await run(
      halvo,
      [
        "user",
        "create",
        "--username",
        ADMIN.username,
        "--email",
        ADMIN.email,
        "--root-admin",
        "--dev",
      ],
      {
        env: panelEnv,
        stdin: `${adminPassword}\n`,
        log: "halvo-user-create.log",
        timeoutMs: 60_000,
      },
    );
    for (const [account, password] of [
      [USER, userPassword],
      [OWNER, ownerPassword],
      [SUBUSER, subuserPassword],
    ] as const) {
      await run(
        halvo,
        ["user", "create", "--username", account.username, "--email", account.email, "--dev"],
        {
          env: panelEnv,
          stdin: `${password}\n`,
          log: "halvo-user-create.log",
          timeoutMs: 60_000,
        },
      );
    }

    if (auth) {
      const secrets = readSecrets(dir);
      for (const name of AUTH_ACCOUNTS) {
        const account = authAccount(name);
        const password = secrets.find((x) => x.label === authPasswordLabel(name))?.value;
        await run(
          halvo,
          [
            "user",
            "create",
            "--username",
            account.username,
            "--email",
            account.email,
            ...(AUTH_ROOT_ACCOUNTS.includes(name) ? ["--root-admin"] : []),
            "--dev",
          ],
          {
            env: panelEnv,
            stdin: `${password}\n`,
            log: "halvo-user-create.log",
            timeoutMs: 60_000,
          },
        );
      }
    }

    if (adminSuite) {
      const secrets = readSecrets(dir);
      for (const name of ADMIN_ACCOUNTS) {
        const account = adminAccount(name);
        const password = secrets.find((x) => x.label === adminPasswordLabel(name))?.value;
        await run(
          halvo,
          [
            "user",
            "create",
            "--username",
            account.username,
            "--email",
            account.email,
            ...(ADMIN_ROOT_ACCOUNTS.includes(name) ? ["--root-admin"] : []),
            "--dev",
          ],
          {
            env: panelEnv,
            stdin: `${password}\n`,
            log: "halvo-user-create.log",
            timeoutMs: 60_000,
          },
        );
      }
    }

    const panelArgs = [
      "serve",
      "--listen",
      `127.0.0.1:${panelPort}`,
      "--master-key-file",
      masterKey,
      "--dev",
      ...(backupsEnabled
        ? [
            "--restic-path",
            node.mode === "container"
              ? `${NODE_BIN_DIR}/restic`
              : join(REPO_ROOT, ".cache/binaries/restic"),
          ]
        : []),
    ];
    const inContainer = backupsEnabled && node.mode === "container";
    panel = start(
      inContainer
        ? "docker"
        : backupsEnabled
          ? join(BIN_DIR, "e2e-backuppanel")
          : schedDb
            ? join(BIN_DIR, SCHED_PANEL_NAME)
            : halvo,
      inContainer
        ? [
            "exec",
            "--user",
            `${uid}:${gid}`,
            "--env",
            "HALVO_DATABASE_URL",
            "--env",
            "HALVO_PUBLIC_URL",
            "--env",
            RUN_DIR_ENV,
            "--env",
            `HALVO_E2E_BACKUP_WORK_DIR=${NODE_BACKUP_WORK_DIR}`,
            node.container ?? "",
            `${NODE_BIN_DIR}/e2e-backuppanel`,
            ...panelArgs,
          ]
        : panelArgs,
      { env: panelEnv, log: "halvo-serve.log" },
    );
    let panelExit: number | string | undefined;
    void panel.exited.then((code) => {
      panelExit = code;
    });
    await waitFor(
      "the panel health endpoint",
      async () => {
        if (panelExit !== undefined) {
          throw new StopWaiting(
            `halvo serve exited (${panelExit}); see artifacts/logs/halvo-serve.log`,
          );
        }
        const res = await fetch(`${panelURL}/api/client/health`);
        return res.ok;
      },
      { timeoutMs: 60_000 },
    );
    if (schedDb && panel.child.pid !== undefined) {
      // The D72 fail-closed flow stops and restarts the panel
      // (harness/scheddb.ts stopPanel/startPanel); a restarted panel's PID
      // joins `pids`, so the teardown stops it too.
      const pid = panel.child.pid;
      updateState((s) => {
        s.panel = { pid, program: join(BIN_DIR, SCHED_PANEL_NAME), args: panelArgs };
      }, dir);
    }
    if (backupsEnabled) {
      registerSecret(
        "backup-recovery-words",
        readFileSync(join(dir, "backup-recovery-words"), "utf8").trim(),
      );
    }
  } catch (err) {
    await teardown().catch(() => undefined);
    throw err;
  }
  return teardown;
}
