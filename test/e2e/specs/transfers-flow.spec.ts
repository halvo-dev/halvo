// SPEC-0011 AC-08 (TASK-0110): server transfers between two nodes and an
// admin mount, end to end. The first node is the run's M1 node; the second
// runs halvod in a privileged docker:dind container with its own dockerd,
// `inet halvo` table and `halvo` network (harness/node2.ts, D43). The panel
// is the backup fixture composition (tools/backuppanel), so gateway backups
// are real and its servers clock can be moved past CommitGiveUp (D24).
//
// Every network fault is made with the relays of test/e2e/tools/nodenet,
// never with a sleep: the data relay holds a stream after its first MiB or
// points the data path at a decoy certificate, the host relay holds one
// direction of the second node's NodeLink or cuts it. The flows:
//
//   1. D43, D40: the second node enrolls and reports its data-path pin.
//   2. T-X01: a malicious source holding the real attempt token sends an
//      escaping, an oversized and a wrong-trailer stream; each attempt
//      fails and nothing outside the claimed staging tree changes.
//   3. P-SRV-07, D-TRANS-01/02/04, D30: a running server with files, a
//      gateway backup and a node-local backup moves with equal data, moved
//      allocations and a size measured after it grew; both backups restore
//      on the target; the source's copy is gone.
//      D51: the same with a choice of the node-local backups; the chosen
//      ones restore on the target, the others are deleted there.
//   4. T-X02, D31, D32: a read-only mount is visible and not writable in
//      the server's container on the second node.
//   5. D9: cancel mid-stream leaves the source intact and startable.
//   6. D28, D40: a target behind another certificate gets no request; the
//      certificate rotates between the attempts and the retry uses the
//      fresh pin.
//   7. D24: a commit that cannot reach the target for > 24 h is
//      commit_failed and reverted to the source; the online target confirms
//      its staging purge first (D37).
//   8. D37: a commit that ran on the target but whose result was lost is
//      reverted while the target is offline; when the target reconnects it
//      deletes its published copy and only the source owns the server.

import { randomBytes } from "node:crypto";
import type { components } from "../../../web/api-client/src/schema.ts";
import {
  admitBackupOperation,
  type Backup,
  BackupOperationFailure,
  backupPath,
  gatewayTarget,
  retryBusyOperation,
  waitForBackup,
} from "../harness/backups.ts";
import { startDaemon, stopDaemon } from "../harness/daemon.ts";
import { power, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { filesToken, fsFetch, q } from "../harness/files.ts";
import { expect, login, registerBodySecrets, type Session, test } from "../harness/fixtures.ts";
import { queryRows, serverActivityPath } from "../harness/activity.ts";
import { serverAllocations, userId } from "../harness/network.ts";
import {
  captureNode2,
  enrollArgvNode2,
  enrollNode2,
  hostRelayCtl,
  MOUNT_FIXTURE,
  MOUNT_FIXTURE_CONTENT,
  node2Alive,
  node2Log,
  relay,
  relayStats,
  rotateCertificate,
  type SecondNode,
  secondNode,
  startNode2Daemon,
  tryNode2,
} from "../harness/node2.ts";
import { rootArgv } from "../harness/node.ts";
import { capture } from "../harness/proc.ts";
import { eggIdByName } from "../harness/resources.ts";
import { type RunState, readState, updateState } from "../harness/run-state.ts";
import {
  api,
  apiOK,
  comparable,
  dataDir,
  entriesNode2,
  escapedNames,
  existsNode2,
  type FileFact,
  getTransfer,
  maliciousStream,
  manifestNode1,
  manifestNode2,
  type ProbeCase,
  setServersClock,
  storedPin,
  type Transfer,
  transferPath,
  type TransferRow,
  transferRow,
  waitClaimed,
  waitTransfer,
} from "../harness/transfers.ts";
import { waitFor } from "../harness/wait.ts";

const NATIVE_EGG_NAME = "Halvo test server";
// 256 MiB: each flow holds < 10 MiB; a smaller limit keeps the node disk
// admission (halvod reserves the limit) within the 48 GB test VM.
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 256 };
/** Allocations of the first node (loopback alias) and of the second (its bridge address). */
const NODE1_IP = "127.0.0.2";
const PORTS = { start: 25600, end: 25619 };
/** Past CommitGiveUp (24 h, D24). */
const GIVE_UP_SECONDS = 25 * 60 * 60;
const MIB = 1 << 20;

const ORIGINAL = new Map<string, Buffer>([
  ["world.txt", Buffer.from("halvo transfer fixture\n")],
  ["binary.dat", Buffer.from([0, 1, 2, 255])],
  ["sub/nested.txt", Buffer.from("nested\n")],
]);

function node2ID(state: RunState): string {
  const id = readState().secondNode?.nodeId ?? state.secondNode?.nodeId;
  if (id === undefined) throw new Error("the second node did not enroll (first test)");
  return id;
}

function node1ID(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("M1 did not enroll the first node");
  return id;
}

async function sessions(
  state: RunState,
  name: string,
): Promise<{ admin: Session; owner: Session }> {
  return { admin: await adminSession(state, name), owner: await ownerSession(state, name) };
}

let openSessionRef:
  | ((name: string, opts: { access: "privileged" | "nonPrivileged" }) => Promise<Session>)
  | undefined;

async function adminSession(state: RunState, name: string): Promise<Session> {
  if (openSessionRef === undefined) throw new Error("no session factory");
  const s = await openSessionRef(`${name}-admin`, { access: "privileged" });
  await login(s, state.admin, "admin-password");
  return s;
}

async function ownerSession(state: RunState, name: string): Promise<Session> {
  if (openSessionRef === undefined) throw new Error("no session factory");
  const s = await openSessionRef(`${name}-owner`, { access: "nonPrivileged" });
  await login(s, state.owner, "owner-password");
  return s;
}

test.beforeEach(({ openSession }) => {
  openSessionRef = openSession;
});

/** Writes `body` at `name` through the File API of the first node (owner token). */
async function writeFile(
  owner: Session,
  state: RunState,
  server: string,
  name: string,
  body: Buffer,
  mode: "create" | "replace" = "create",
) {
  const token = await filesToken(owner.page, state.panelURL, server, "write");
  if (mode === "create" && name.includes("/")) {
    const dir = name.slice(0, name.lastIndexOf("/"));
    const mk = await fsFetch(token, "/directories", {
      method: "POST",
      body: JSON.stringify({ path: dir }),
      headers: { "Content-Type": "application/json" },
    });
    expect([201, 409], `mkdir ${dir}`).toContain(mk.status);
  }
  const res = await fsFetch(token, `/content?path=${q(name)}&mode=${mode}`, {
    method: "PUT",
    body: new Uint8Array(body),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect(res.status, `write ${name}`).toBe(mode === "create" ? 201 : 200);
}

async function bindTarget(
  admin: Session,
  state: RunState,
  node: string,
  kind: "gateway_disk" | "node_local",
) {
  const targets = await apiOK<components["schemas"]["BackupTargetList"]>(
    admin.page,
    state.panelURL,
    "GET",
    "/api/application/backup-targets",
    200,
  );
  const target =
    targets.data.find((t) => t.kind === kind) ??
    (await apiOK<components["schemas"]["BackupTarget"]>(
      admin.page,
      state.panelURL,
      "POST",
      "/api/application/backup-targets",
      201,
      kind === "node_local" ? { name: "E2E transfers local", kind } : gatewayTarget(kind),
    ));
  await apiOK(
    admin.page,
    state.panelURL,
    "PUT",
    `/api/application/nodes/${node}/backup-target`,
    200,
    {
      target_id: target.id,
    },
  );
}

/** A server of the owner on the first node with one allocation, installed. */
async function newServer(admin: Session, state: RunState, name: string): Promise<string> {
  const created = await apiOK<{ id: string }>(
    admin.page,
    state.panelURL,
    "POST",
    "/api/application/servers",
    201,
    {
      name,
      node_id: node1ID(),
      // ServerCreateRequest.egg selects the egg by egg_id (as harness/eggs.ts createServer).
      egg: "egg_id",
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, state.panelURL, state.owner.email),
      limits: LIMITS,
      backup_limit: 10,
      allocations: {
        auto: {
          ip: NODE1_IP,
          port_start: PORTS.start,
          port_end: PORTS.end,
          dedicated_ip: false,
          count: 1,
        },
      },
    },
  );
  const installed = await waitForInstallDone(admin.page, created.id, 180_000);
  expect(installed.server.provisioning, `${name} provisioning`).toBe("ready");
  return created.id;
}

async function backup(
  owner: Session,
  state: RunState,
  server: string,
  name: string,
): Promise<Backup> {
  return retryBusyOperation(async () => {
    // A previous backup's follow-up jobs answer backup_repository_busy for
    // a while; admitBackupOperation waits out exactly that refusal.
    const row = await admitBackupOperation<Backup>(
      owner.page,
      state.panelURL,
      "POST",
      backupPath(server),
      { name },
      202,
      180_000,
    );
    return waitForBackup(owner.page, state.panelURL, server, row.id);
  });
}

interface TransferOptions {
  repository?: boolean;
  /** The node-local backups that move along (D51); all of them without it. */
  take?: string[];
  startOnCompletion?: boolean;
}

function transferBody(state: RunState, opts: TransferOptions) {
  return {
    target_node_id: node2ID(state),
    allocations: {
      auto: {
        ip: secondNode(readState()).net.address,
        port_start: PORTS.start,
        port_end: PORTS.end,
        dedicated_ip: false,
      },
    },
    take_node_local_repository: opts.repository ?? false,
    ...(opts.take === undefined ? {} : { take_backup_ids: opts.take }),
    start_on_completion: opts.startOnCompletion ?? false,
  };
}

async function startTransfer(
  admin: Session,
  state: RunState,
  server: string,
  opts: TransferOptions = {},
): Promise<Transfer> {
  const body = transferBody(state, opts);
  // D26: a backup's follow-up jobs (lease end, prune) still run right after
  // it reported done; only that documented refusal is waited out, bounded.
  let started: Transfer | null = null;
  await expect
    .poll(
      async () => {
        const r = await api<Transfer>(
          admin.page,
          state.panelURL,
          "POST",
          transferPath(server),
          body,
        );
        if (r.status === 202) started = r.body;
        else if (r.code !== "server_busy" && r.code !== "backup_repository_busy")
          throw new Error(`transfer start ${r.status} ${r.code ?? ""}`);
        return r.status;
      },
      { message: `transfer of ${server} admitted`, timeout: 120_000, intervals: [1000, 2000] },
    )
    .toBe(202);
  return started as unknown as Transfer;
}

async function runtime(admin: Session, server: string): Promise<string> {
  const s = await apiOK<{ server: { runtime_state: string; node_id: string } }>(
    admin.page,
    readState().panelURL,
    "GET",
    `/api/application/servers/${server}`,
    200,
  );
  return s.server.runtime_state;
}

async function serverNode(admin: Session, state: RunState, server: string): Promise<string> {
  const s = await apiOK<{ server: { node_id: string } }>(
    admin.page,
    state.panelURL,
    "GET",
    `/api/application/servers/${server}`,
    200,
  );
  return s.server.node_id;
}

/** Whether the first node has the server's data directory. */
async function onNode1(state: RunState, server: string): Promise<boolean> {
  const dir = `${state.daemonDirs.servers}/${server}`;
  const [program, argv] = rootArgv(state.node, "find", [
    state.daemonDirs.servers,
    "-maxdepth",
    "1",
    "-name",
    server,
  ]);
  const out = await capture(program, argv, { log: "manifest.log", timeoutMs: 60_000 });
  return out.split("\n").includes(dir);
}

/** The regular-file bytes of the server's node-local repository on the first node. */
async function node1RepositoryBytes(state: RunState, server: string): Promise<number> {
  const rows = await queryRows(
    state,
    `SELECT r.id FROM backups.repositories r JOIN backups.targets g ON g.id = r.target_id
       WHERE r.server_id = '${server.replace(/[^a-z0-9_]/g, "")}' AND g.kind = 'node_local'`,
  );
  expect(rows.length, "one node-local repository").toBe(1);
  const dir = `${state.daemonDirs.root}/backups/${(rows[0] as string).trim()}`;
  // The panel's snapshot scan after a backup (a read-only backup-management
  // command, internal/panel/backups/node_snapshots.go) may run at any time
  // here, and its restic lock file is part of the tree while it runs
  // (TASK-0310: 152 bytes more than the daemon measured after stop and
  // fence, when no command holds the repository). Locks are left out.
  const [program, argv] = rootArgv(state.node, "find", [
    dir,
    "-path",
    `${dir}/locks`,
    "-prune",
    "-o",
    "-type",
    "f",
    "-printf",
    "%s\\n",
  ]);
  const out = await capture(program, argv, { log: "manifest.log", timeoutMs: 60_000 });
  return out
    .split("\n")
    .filter((l) => /^\d+$/.test(l))
    .reduce((sum, l) => sum + Number(l), 0);
}

async function nodeStatus(admin: Session, state: RunState, node: string): Promise<string> {
  const n = await apiOK<{ status: string }>(
    admin.page,
    state.panelURL,
    "GET",
    `/api/application/nodes/${node}`,
    200,
  );
  return n.status;
}

async function waitNode(
  admin: Session,
  state: RunState,
  node: string,
  status: "online" | "offline",
  n?: SecondNode,
) {
  await expect
    .poll(
      async () => {
        if (n !== undefined && status === "online") await node2Alive(n);
        return nodeStatus(admin, state, node);
      },
      { message: `node ${node} ${status}`, timeout: 120_000, intervals: [250, 500, 1000] },
    )
    .toBe(status);
}

/** The container PID of a server on the second node. */
async function node2ContainerPid(n: SecondNode, server: string): Promise<number> {
  const id = (
    await captureNode2(
      n,
      "docker",
      ["ps", "--quiet", "--filter", `label=halvo.server_id=${server}`],
      "node2-docker.log",
    )
  ).trim();
  expect(id, `container of ${server} on the second node`).toMatch(/^[0-9a-f]{12,64}$/);
  const pid = (
    await captureNode2(
      n,
      "docker",
      ["inspect", "--format", "{{.State.Pid}}", id],
      "node2-docker.log",
    )
  ).trim();
  expect(pid).toMatch(/^[1-9]\d*$/);
  return Number(pid);
}

// Not serial: the flows are independent once the second node enrolled, so
// one failing flow does not hide the others (one worker runs them in order).

// AC: SPEC-0011 AC-08
test("D43, D40: the second node enrolls from docker:dind with its own dockerd and reports its data-path pin", async ({
  run: state,
}) => {
  test.setTimeout(10 * 60_000);
  const n = secondNode(state);
  const admin = await adminSession(state, "node2");
  let nodeId = "";
  await test.step("create the second node with its https data-path URL and enroll it", async () => {
    const res = await admin.page.request.post("/api/application/nodes", {
      headers: { Origin: state.panelURL },
      data: { name: "e2e-node-2", public_url: n.publicURL },
    });
    const body = (await res.json()) as components["schemas"]["NodeCreated"];
    registerBodySecrets(body); // its enrollment token and command
    expect(res.status(), "create the second node").toBe(201);
    nodeId = body.node.id;
    await enrollNode2(n, enrollArgvNode2(body.enrollment.command, state.panelURL, n.dirs.state));
    startNode2Daemon(state, n);
    updateState((s) => {
      if (s.secondNode !== undefined) s.secondNode.nodeId = nodeId;
    });
    await waitNode(admin, state, nodeId, "online", n);
  });

  await test.step("the panel stores the pin of the certificate the node serves (D40)", async () => {
    await expect.poll(() => storedPin(state, nodeId), { timeout: 30_000 }).toBe(n.spki);
  });

  await test.step("its own dockerd, `halvo` network and `inet halvo` table (D43)", async () => {
    const inner = (
      await captureNode2(
        n,
        "docker",
        ["network", "inspect", "--format", "{{.Id}}", "halvo"],
        "node2.log",
      )
    ).trim();
    const outer = (
      await capture("docker", ["network", "inspect", "--format", "{{.Id}}", "halvo"], {
        log: "node2.log",
        timeoutMs: 30_000,
      })
    ).trim();
    expect(inner).toMatch(/^[0-9a-f]{64}$/);
    expect(inner, "the second node's halvo network is its own").not.toBe(outer);
    const table = await tryNode2(n, "nft", ["list", "table", "inet", "halvo"]);
    expect(table.code, "the second node's nft table").toBe(0);
  });

  await test.step("allocations on both nodes", async () => {
    for (const [node, ip] of [
      [node1ID(), NODE1_IP],
      [nodeId, n.net.address],
    ] as const) {
      const created = await api<{ created: number }>(
        admin.page,
        state.panelURL,
        "POST",
        `/api/application/nodes/${node}/allocations`,
        {
          ip,
          ports: [`${PORTS.start}-${PORTS.end}`],
          alias: null,
        },
      );
      expect(created.status, `allocations on ${node} (${created.code ?? ""})`).toBe(201);
    }
  });
});

/** The second node's files below its root, outside its state and a server's claimed tree. */
async function node2Snapshot(n: SecondNode, servers: readonly string[]): Promise<string[]> {
  const root = n.dirs.root;
  const out = await captureNode2(
    n,
    "find",
    [
      root,
      // The daemon's own state (its journal records the claim) and the
      // claimed server's tree are expected to change; nothing else may.
      "(",
      "-path",
      n.dirs.state,
      "-o",
      "-path",
      n.dirs.installLogs,
      ...servers.flatMap((server) => ["-o", "-path", `${n.dirs.servers}/${server}`]),
      ")",
      "-prune",
      "-o",
      "-exec",
      "stat",
      "-c",
      "%n|%F|%a|%s|%Y",
      "--",
      "{}",
      "+",
    ],
    "node2-snapshot.log",
    120_000,
  );
  // A directory's mtime follows its entries: the claimed tree's parent
  // changes with the claim. Entries, types, modes and file times may not.
  return out
    .split("\n")
    .filter((l) => l !== "")
    .map((l) => (l.split("|")[1] === "directory" ? l.replace(/\|\d+$/, "|-") : l))
    .sort();
}

/**
 * T-X01: the refusal each crafted stream gets (contracts/openapi/daemon.yaml
 * streamTransfer; internal/daemon/transfer streamCode is deterministic).
 * Two rounds of four retryable attempts each (D10: attempts 1–4).
 */
const MALICIOUS_ROUNDS: ReadonlyArray<ReadonlyArray<[ProbeCase, string]>> = [
  [
    ["escape-parent", "archive_entry_unsafe"],
    ["escape-absolute", "archive_entry_unsafe"],
    ["escape-dotdot", "archive_entry_unsafe"],
    ["escape-deep", "archive_entry_unsafe"],
  ],
  [
    ["hardlink", "archive_entry_unsafe"],
    ["oversize", "archive_limit_exceeded"],
    ["trailer", "transfer_verification_failed"],
    ["truncated", "archive_invalid"],
  ],
];

// AC: SPEC-0011 AC-08
test("T-X01: a malicious source with the attempt's token changes nothing outside the claimed staging tree", async ({
  run: state,
}) => {
  test.setTimeout(30 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "malicious");
  const servers: string[] = [];
  const before = new Map<string, Record<string, FileFact>>();
  for (const round of MALICIOUS_ROUNDS.keys()) {
    const server = await newServer(admin, state, `e2e-transfer-malicious-${round}`);
    await writeFile(owner, state, server, "world.txt", Buffer.from(`source data ${round}\n`));
    before.set(server, comparable(await manifestNode1(state, server)));
    servers.push(server);
  }
  const snapshot = await node2Snapshot(n, servers);
  expect(await escapedNames(n), "no escape fixture before the probe").toEqual([]);

  // The source node stays offline, so only the malicious source streams:
  // the target's claim and the attempt's token are real (D3, D4).
  await stopDaemon(readState());
  await waitNode(admin, state, node1ID(), "offline");
  const answers: string[] = [];
  // Set when every probe finished: from then on only the panel ends the
  // transfers. The engine fails a transfer after its fourth attempt
  // asynchronously (attemptFailed after the command result), so a cleanup
  // cancel here could overtake it and end the transfer "canceled".
  let probed = false;
  try {
    for (const [round, cases] of MALICIOUS_ROUNDS.entries()) {
      const server = servers[round] as string;
      const transfer = await startTransfer(admin, state, server);
      let previous: TransferRow | undefined;
      for (const [index, [kind, code]] of cases.entries()) {
        const attempt = index + 1;
        await test.step(`${server}, attempt ${attempt}: the ${kind} stream is refused with ${code}`, async () => {
          const row = await waitClaimed(state, transfer.id, attempt);
          if (previous !== undefined && kind === "escape-absolute") {
            // D11, D35(3): an older attempt's token never opens this claim;
            // it is refused before any byte is read and costs no attempt.
            expect(await maliciousStream(n, previous, "valid"), "replayed token").toMatch(
              /^status 401 urn:halvo:problem:token_invalid$/,
            );
            const still = await transferRow(state, transfer.id);
            expect([still.attempt, still.prepare_status], "the claim survives the replay").toEqual([
              attempt,
              "accepted",
            ]);
          }
          const answer = await maliciousStream(n, row, kind);
          answers.push(`${kind}: ${answer}`);
          expect(answer, kind).toBe(`status ${answer.split(" ")[1]} urn:halvo:problem:${code}`);
          expect(answer, `${kind}: a refusal`).toMatch(/^status (4|5)\d\d /);
          // Searched at once, before the attempt fails and its tree is purged.
          expect(await escapedNames(n), `${kind}: no escaped file anywhere on the node`).toEqual(
            [],
          );
          expect(
            await entriesNode2(n, dataDir(n.dirs.servers, server)),
            `${kind}: nothing in the claimed data directory`,
          ).toEqual([]);
          await waitFor(
            `attempt ${attempt} failed`,
            async () => {
              const r = await transferRow(state, transfer.id);
              // attemptFailed clears the attempt's commands (retry) or ends
              // the transfer; the claim's "accepted" never turns "succeeded".
              return (
                r.attempt > attempt ||
                (r.prepare_status !== "accepted" && r.prepare_status !== "succeeded") ||
                ["failed", "canceling", "canceled"].includes(r.state)
              );
            },
            { timeoutMs: 120_000 },
          );
          previous = row;
        });
        const t = await getTransfer(admin.page, state.panelURL, server);
        // Each refusal is retryable (D10): the next case gets the next
        // attempt of the same transfer until the fourth ends it.
        if (attempt < cases.length && ["failed", "canceling", "canceled"].includes(t.state)) {
          throw new Error(
            `the ${kind} stream ended the transfer (${t.state}, ${t.error_code ?? "no code"}) instead of failing one attempt`,
          );
        }
      }
    }
    probed = true;
  } finally {
    // Only a failed probe leaves transfers for the test to cancel.
    for (const server of probed ? [] : servers) {
      const t = await api<Transfer>(admin.page, state.panelURL, "GET", transferPath(server));
      if (
        t.body !== null &&
        !["failed", "canceling", "canceled", "done", "reverted"].includes(t.body.state)
      ) {
        await api(admin.page, state.panelURL, "POST", transferPath(server, "cancel"));
      }
    }
    const svc = startDaemon(readState());
    if (svc.child.pid !== undefined) {
      const pid = svc.child.pid;
      updateState((s) => {
        s.daemonPid = pid;
      });
    }
  }
  expect(answers.length, `every case answered: ${answers.join("; ")}`).toBe(8);

  await waitNode(admin, state, node1ID(), "online");
  for (const server of servers) {
    const end = await waitTransfer(
      admin.page,
      state.panelURL,
      server,
      "ends without success",
      (t) => ["failed", "canceled"].includes(t.state),
    );
    expect(end.state).toBe("failed");
  }
  await test.step("nothing outside the claimed trees changed on the target; no escaped name exists", async () => {
    expect(await node2Snapshot(n, servers), "the second node's files outside the claims").toEqual(
      snapshot,
    );
    expect(await escapedNames(n)).toEqual([]);
    for (const server of servers) {
      expect(await existsNode2(n, `${n.dirs.servers}/${server}`), `${server}: claim purged`).toBe(
        false,
      );
    }
  });
  await test.step("the sources keep their servers: same data, startable", async () => {
    for (const server of servers) {
      expect(await serverNode(admin, state, server)).toBe(node1ID());
      expect(comparable(await manifestNode1(state, server))).toEqual(before.get(server));
      expect((await power(owner.page, state.panelURL, server, "start")).status, "start").toBe(202);
      await waitForRuntime(owner.page, server, "running", 120_000);
      expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
      await waitForRuntime(owner.page, server, "offline", 120_000);
    }
  });
});

/** Restores a backup of a moved server on the second node; its files are exactly `expected`. */
async function restoreOnTarget(
  owner: Session,
  state: RunState,
  n: SecondNode,
  server: string,
  b: Backup,
  kind: string,
  expected: Record<string, FileFact>,
): Promise<void> {
  // D25: the target refuses backups and restores with
  // server_transferring until its repository probe succeeded, and a
  // running exclusive repository operation answers
  // backup_repository_busy (D41(4)); only these documented refusals are
  // waited out, bounded.
  await retryBusyOperation(async () => {
    let admitted = false;
    await expect
      .poll(
        async () => {
          const r = await api<components["schemas"]["Restore"]>(
            owner.page,
            state.panelURL,
            "POST",
            `${backupPath(server, b.id)}/restore`,
            { mode: "replace" },
          );
          if (r.status === 202) admitted = true;
          else if (r.code !== "server_transferring" && r.code !== "backup_repository_busy")
            throw new Error(`restore ${kind}: ${r.status} ${r.code ?? "no code"}`);
          return admitted;
        },
        { message: `restore ${kind} admitted`, timeout: 180_000, intervals: [1000, 2000] },
      )
      .toBe(true);
    await expect
      .poll(
        async () => {
          const s = await apiOK<components["schemas"]["Server"]>(
            owner.page,
            state.panelURL,
            "GET",
            `/api/client/servers/${server}`,
            200,
          );
          const result = s.restore_result;
          if (result?.state === "failed") {
            // D113: an admission that lost to an exclusive repository job
            // before execution began ends busy; retryBusyOperation admits
            // once more. Busy after execution began, or any other code, fails.
            if (
              result.error_type === "urn:halvo:problem:backup_repository_busy" &&
              result.phase_reached == null
            )
              throw new BackupOperationFailure("restore", result.error_type);
            throw new Error(`restore failed: ${result.error_type}`);
          }
          return (
            s.restore_state == null &&
            s.restore_result?.state === "succeeded" &&
            s.provisioning === "ready"
          );
        },
        { message: `restore of ${kind} finished`, timeout: 300_000, intervals: [1000, 2000] },
      )
      .toBe(true);
  });
  // replace: exactly the backup's files with their content.
  const restored = comparable(await manifestNode2(n, server));
  const files = (m: Record<string, FileFact>) =>
    Object.fromEntries(
      Object.entries(m)
        .filter(([, f]) => f.type === "file")
        .map(([name, f]) => [name, f.sha256]),
    );
  expect(files(restored), `${kind}: the restored files`).toEqual(files(expected));
}

/** Shared with the mount test: the server the main flow moved. */
const moved: { server?: string } = {};

// AC: SPEC-0011 AC-08
test("AC-08: a running server with files, a gateway and a node-local backup moves; data equal, allocations moved, backups restorable (D30)", async ({
  run: state,
}) => {
  test.setTimeout(20 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "main");
  const server = await newServer(admin, state, "e2e-transfer-main");
  moved.server = server;
  const random = randomBytes(2 * MIB);
  let gateway: Backup | undefined;
  let local: Backup | undefined;
  const backedUp: Partial<Record<"gateway" | "node_local", Record<string, FileFact>>> = {};
  await test.step("files, a gateway backup and a node-local backup on the first node", async () => {
    for (const [name, body] of ORIGINAL) await writeFile(owner, state, server, name, body);
    await writeFile(owner, state, server, "random.bin", random);
    // SPEC-0006: two backups per 600 s by default, and a busy refusal's
    // retry counts as one; the admin raises the documented setting for
    // this flow and restores the default afterwards.
    await apiOK(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
      values: { "backups.throttle_limit": 10 },
    });
    try {
      await bindTarget(admin, state, node1ID(), "gateway_disk");
      gateway = await backup(owner, state, server, "E2E gateway");
      expect(gateway.target_kind).toBe("gateway_disk");
      backedUp.gateway = comparable(await manifestNode1(state, server));
      // The two backups differ, so each restore below proves its own
      // content (a no-op restore of the second cannot pass).
      await writeFile(
        owner,
        state,
        server,
        "world.txt",
        Buffer.from("between the backups\n"),
        "replace",
      );
      await writeFile(
        owner,
        state,
        server,
        "between.txt",
        Buffer.from("only in the node-local backup\n"),
      );
      await bindTarget(admin, state, node1ID(), "node_local");
      local = await backup(owner, state, server, "E2E node-local");
      expect(local.target_kind).toBe("node_local");
      backedUp.node_local = comparable(await manifestNode1(state, server));
    } finally {
      await apiOK(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
        values: { "backups.throttle_limit": 2 },
      });
    }
  });
  await test.step("the server runs and grows after the backups (D30)", async () => {
    expect((await power(owner.page, state.panelURL, server, "start")).status).toBe(202);
    await waitForRuntime(owner.page, server, "running", 120_000);
    await writeFile(owner, state, server, "grown.bin", randomBytes(3 * MIB));
  });
  const before = comparable(await manifestNode1(state, server));
  // D30: the source measures the regular-file bytes of the data directory
  // and of the node-local repository (fs MeasureTree) right before it streams.
  const repoBytes = await node1RepositoryBytes(state, server);
  const sourceAllocations = await serverAllocations(owner.page, state.panelURL, server);
  expect(sourceAllocations.map((a) => a.ip)).toEqual([NODE1_IP]);

  let done: Transfer | undefined;
  await test.step("transfer with the node-local repository and start_on_completion", async () => {
    await startTransfer(admin, state, server, { repository: true, startOnCompletion: true });
    done = await waitTransfer(
      admin.page,
      state.panelURL,
      server,
      "done",
      (t) => t.state === "done",
      600_000,
    );
    expect(done.attempt).toBe(1);
    expect(done.take_node_local_repository).toBe(true);
    // D30: exactly the measured size, the grown file (written after the
    // last usage report) and the repository included.
    const files = Object.values(before).reduce(
      (sum, f) => sum + (f.type === "file" ? Number(f.size) : 0),
      0,
    );
    expect(repoBytes, "a non-empty node-local repository").toBeGreaterThan(0);
    expect(done.bytes_total, "measured data and repository bytes").toBe(files + repoBytes);
  });

  await test.step("the owner gets exactly one transfer_finished notification, also in the bell (SPEC-0013, TASK-0126 AC-07)", async () => {
    type Notification = components["schemas"]["Notification"];
    const link = `/servers/${server}`;
    const mine = async () =>
      (
        await apiOK<components["schemas"]["NotificationList"]>(
          owner.page,
          state.panelURL,
          "GET",
          "/api/client/notifications?limit=100",
          200,
        )
      ).data.filter((x: Notification) => x.kind === "transfer_finished" && x.link === link);
    // Delivered through the activity outbox after done: bounded, then exact.
    await expect.poll(async () => (await mine()).length, { timeout: 60_000 }).toBeGreaterThan(0);
    const found = await mine();
    expect(found.length, "exactly one transfer_finished for this server").toBe(1);
    expect(found[0]?.params.server_name).toBe("e2e-transfer-main");
    expect(found[0]?.link).toBe(link);
    await owner.page.goto("/");
    await owner.page.getByRole("button", { name: /^Notifications/ }).click();
    await expect(
      owner.page.getByText("e2e-transfer-main was moved to its new node."),
    ).toBeVisible();
    await owner.page.keyboard.press("Escape");
  });

  await test.step("the server lives on the second node with its data and new allocations; the source copy is gone", async () => {
    expect(await serverNode(admin, state, server)).toBe(node2ID(state));
    expect(comparable(await manifestNode2(n, server)), "data equal after the transfer").toEqual(
      before,
    );
    await waitForRuntime(owner.page, server, "running", 180_000);
    const allocations = await serverAllocations(owner.page, state.panelURL, server);
    expect(allocations.length).toBe(sourceAllocations.length);
    expect(
      allocations.every((a) => a.ip === n.net.address),
      "allocations of the target",
    ).toBe(true);
    await expect.poll(() => onNode1(state, server), { timeout: 120_000 }).toBe(false);
  });

  await test.step("both backups restore on the target (D-TRANS-04, D26)", async () => {
    expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
    await waitForRuntime(owner.page, server, "offline", 120_000);
    for (const [b, kind] of [
      [gateway, "gateway"],
      [local, "node_local"],
    ] as const) {
      if (b === undefined) throw new Error("backup missing");
      const expected = backedUp[kind];
      if (expected === undefined) throw new Error("backup manifest missing");
      await restoreOnTarget(owner, state, n, server, b, kind, expected);
    }
    expect(
      backedUp.gateway?.["between.txt"],
      "the gateway backup predates between.txt",
    ).toBeUndefined();
    expect(backedUp.node_local?.["between.txt"]?.type).toBe("file");
  });
});

/** The snapshot files of `ids` in the node-local repositories of the second node. */
async function snapshotsOnNode2(n: SecondNode, ids: readonly string[]): Promise<string[]> {
  const files = await entriesNode2(n, `${n.dirs.root}/backups`);
  const names = new Set(
    files.filter((f) => f.includes("/snapshots/")).map((f) => f.slice(f.lastIndexOf("/") + 1)),
  );
  return ids.filter((id) => names.has(id));
}

// D51: the repository travels whole, and the panel deletes what was not
// chosen after the commit. The flow above has the transfer without a choice.
//
// Task: TASK-0771 AC-01
// AC: SPEC-0011 AC-12
test("D51: a server moves with a choice of its node-local backups; the chosen ones restore on the target, the others are deleted there", async ({
  run: state,
}) => {
  test.setTimeout(20 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "selection");
  const server = await newServer(admin, state, "e2e-transfer-selection");
  const saved = new Map<string, { backup: Backup; files: Record<string, FileFact> }>();
  const of = (name: string) => {
    const found = saved.get(name);
    if (found === undefined) throw new Error(`no backup ${name}`);
    return found;
  };
  const idOf = (name: string) => of(name).backup.id;
  const snapshotOf = (name: string) => {
    const id = of(name).backup.snapshot_id;
    if (id === null) throw new Error(`backup ${name} has no snapshot`);
    return id;
  };
  const list = async () =>
    (
      await apiOK<components["schemas"]["BackupList"]>(
        owner.page,
        state.panelURL,
        "GET",
        backupPath(server),
        200,
      )
    ).data;

  await test.step("a gateway backup and four node-local ones, each with its own content", async () => {
    await apiOK(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
      values: { "backups.throttle_limit": 10 },
    });
    try {
      for (const name of ["gateway", "chosen", "left", "locked", "left too"]) {
        const kind = name === "gateway" ? "gateway_disk" : "node_local";
        await bindTarget(admin, state, node1ID(), kind);
        const first = saved.size === 0;
        const body = Buffer.from(`the world of the backup ${name}\n`);
        await writeFile(owner, state, server, "world.txt", body, first ? "create" : "replace");
        const made = await backup(owner, state, server, name);
        expect(made.target_kind, name).toBe(kind);
        saved.set(name, { backup: made, files: comparable(await manifestNode1(state, server)) });
      }
    } finally {
      await apiOK(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
        values: { "backups.throttle_limit": 2 },
      });
    }
    await apiOK(owner.page, state.panelURL, "PATCH", backupPath(server, idOf("locked")), 200, {
      locked: true,
    });
  });

  await test.step("a choice without the locked backup is refused and nothing starts", async () => {
    await expect
      .poll(
        async () => {
          const r = await api<Transfer>(
            admin.page,
            state.panelURL,
            "POST",
            transferPath(server),
            transferBody(state, { repository: true, take: [idOf("chosen")] }),
          );
          return `${r.status} ${r.code ?? ""}`;
        },
        { message: "the locked backup refuses", timeout: 120_000, intervals: [1000, 2000] },
      )
      .toBe("409 backup_locked");
    expect((await api(admin.page, state.panelURL, "GET", transferPath(server))).status).toBe(404);
    expect((await list()).map((b) => b.deletion_state)).toEqual([null, null, null, null, null]);
  });

  await test.step("the server moves with the chosen and the locked backup", async () => {
    const take = [idOf("chosen"), idOf("locked")];
    await startTransfer(admin, state, server, { repository: true, take });
    const done = await waitTransfer(
      admin.page,
      state.panelURL,
      server,
      "done",
      (t) => t.state === "done",
      600_000,
    );
    expect(done.take_node_local_repository).toBe(true);
    expect([...(done.take_backup_ids ?? [])].sort()).toEqual([...take].sort());
    expect(await serverNode(admin, state, server)).toBe(node2ID(state));
  });

  const kept = ["gateway", "chosen", "locked"];
  const left = ["left", "left too"];
  await test.step("the others are deleted on the target: from the list and from its disk", async () => {
    await expect
      .poll(
        async () => {
          const now = await list();
          for (const b of now) {
            // D51(3): never dropped silently, and nothing else is deleted.
            if (kept.some((name) => idOf(name) === b.id))
              expect(b.deletion_state, `${b.name} stays`).toBeNull();
            else expect(["pending", "failed"], b.name).toContain(b.deletion_state);
          }
          return now.map((b) => b.name).sort();
        },
        {
          message: "only the kept backups are left",
          timeout: 300_000,
          intervals: [500, 1000, 2000],
        },
      )
      .toEqual([...kept].sort());
    const local = ["chosen", "locked", ...left].map(snapshotOf);
    expect(await snapshotsOnNode2(n, local), "the snapshots on the second node").toEqual(
      ["chosen", "locked"].map(snapshotOf),
    );
    const events = (
      await apiOK<components["schemas"]["ServerActivityList"]>(
        owner.page,
        state.panelURL,
        "GET",
        serverActivityPath(server, "server:backup.delete"),
        200,
      )
    ).data;
    expect(events.map((e) => e.properties.reason)).toEqual(["transfer", "transfer"]);
  });

  // A server gets two restores in ten minutes; the flow above restores a gateway backup.
  await test.step("the chosen and the locked backup restore on the target", async () => {
    for (const name of ["chosen", "locked"]) {
      await restoreOnTarget(owner, state, n, server, of(name).backup, name, of(name).files);
    }
  });
});

// AC: SPEC-0011 AC-08
test("T-X02: a read-only mount is visible and not writable in the container on the second node (D31, D32)", async ({
  run: state,
}) => {
  test.setTimeout(10 * 60_000);
  const n = secondNode(readState());
  const server = moved.server;
  if (server === undefined) throw new Error("the main transfer flow did not run");
  const { admin, owner } = await sessions(state, "mount");
  const target = "/mnt/e2e-ro";
  const mount = await apiOK<{ id: string }>(
    admin.page,
    state.panelURL,
    "POST",
    "/api/application/mounts",
    201,
    {
      name: "e2e-ro",
      source_path: MOUNT_FIXTURE.dir,
      target_path: target,
      read_only: true,
      user_mountable: false,
      node_ids: [node2ID(state)],
    },
  );
  await apiOK(admin.page, state.panelURL, "PUT", `/api/application/servers/${server}/mounts`, 200, {
    mount_ids: [mount.id],
  });
  // F3: admitted at once; a refusal right after a terminal state is a finding.
  expect((await power(owner.page, state.panelURL, server, "start")).status, "start").toBe(202);
  await waitForRuntime(owner.page, server, "running", 180_000);
  const pid = await node2ContainerPid(n, server);
  const seen = await captureNode2(
    n,
    "cat",
    [`/proc/${pid}/root${target}/${MOUNT_FIXTURE.name}`],
    "node2-mount.log",
  );
  expect(seen, "the file below the mount root is visible in the container").toBe(
    MOUNT_FIXTURE_CONTENT,
  );
  const mountinfo = await captureNode2(n, "cat", [`/proc/${pid}/mountinfo`], "node2-mount.log");
  const line = mountinfo.split("\n").find((l) => l.split(" ")[4] === target);
  expect(line, `${target} in the container's mountinfo`).toBeDefined();
  const options = (line ?? "").split(" ")[5]?.split(",") ?? [];
  expect(options).toEqual(expect.arrayContaining(["ro", "nosuid", "nodev"]));
  const write = await tryNode2(n, "touch", [`/proc/${pid}/root${target}/written-from-the-node`]);
  expect(write.code, "a write below the mount fails").not.toBe(0);
  expect(write.output).toMatch(/Read-only file system/);
  expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
  await waitForRuntime(owner.page, server, "offline", 120_000);
});

// AC: SPEC-0011 AC-08
test("D9: cancel mid-stream leaves the source intact and startable", async ({ run: state }) => {
  test.setTimeout(10 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "cancel");
  const server = await newServer(admin, state, "e2e-transfer-cancel");
  await writeFile(owner, state, server, "random.bin", randomBytes(4 * MIB));
  const before = comparable(await manifestNode1(state, server));
  // The data relay holds every new stream after its first MiB.
  expect(await relay(n, "data", "hold-after", String(MIB))).toBe("ok");
  try {
    await startTransfer(admin, state, server);
    await waitFor(
      "the stream held mid-way",
      async () => (relayStats(await relay(n, "data", "stats")).held ?? 0) > 0,
      {
        timeoutMs: 180_000,
      },
    );
    const t = await getTransfer(admin.page, state.panelURL, server);
    expect(["claimed", "source_stopped", "streaming"]).toContain(t.state);
    await apiOK(admin.page, state.panelURL, "POST", transferPath(server, "cancel"), 202);
  } finally {
    expect(await relay(n, "data", "pass")).toBe("ok");
  }
  const end = await waitTransfer(
    admin.page,
    state.panelURL,
    server,
    "canceled",
    (t) => t.state === "canceled",
  );
  expect(end.state).toBe("canceled");
  expect(await serverNode(admin, state, server)).toBe(node1ID());
  expect(comparable(await manifestNode1(state, server)), "the source data").toEqual(before);
  await expect
    .poll(() => existsNode2(n, `${n.dirs.root}/servers/${server}`), { timeout: 120_000 })
    .toBe(false);
  // F3: admitted at once; a refusal right after a terminal state is a finding.
  expect((await power(owner.page, state.panelURL, server, "start")).status, "start").toBe(202);
  await waitForRuntime(owner.page, server, "running", 120_000);
  expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
});

// AC: SPEC-0011 AC-08
test("D28, D40: a target behind another certificate gets no request; the retry after a rotation uses the fresh pin", async ({
  run: state,
}) => {
  test.setTimeout(15 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "pin");
  const node2 = node2ID(state);
  const server = await newServer(admin, state, "e2e-transfer-pin");
  await writeFile(owner, state, server, "world.txt", Buffer.from("pinned\n"));
  const before = comparable(await manifestNode1(state, server));
  const oldPin = await storedPin(state, node2);
  const decoyBefore = relayStats(await relay(n, "decoy", "stats"));
  expect(await relay(n, "data", "upstream", "127.0.0.1:9443")).toBe("ok");
  let rotated = "";
  try {
    await startTransfer(admin, state, server);
    await test.step("attempt 1 reaches a decoy with another key: refused before any request (D28)", async () => {
      const t = await waitTransfer(
        admin.page,
        state.panelURL,
        server,
        "attempt 1 failed",
        (x) => x.error_code !== null && x.attempt >= 1,
      );
      expect(t.error_code).toBe("transfer_target_unavailable");
      const decoy = relayStats(await relay(n, "decoy", "stats"));
      expect(
        (decoy.connections ?? 0) - (decoyBefore.connections ?? 0),
        "the source connected",
      ).toBeGreaterThan(0);
      expect(decoy.requests ?? 0, "no HTTP request reached the decoy").toBe(
        decoyBefore.requests ?? 0,
      );
    });
    await test.step("the target rotates its certificate while it is offline", async () => {
      expect(await hostRelayCtl(state, n, "cut")).toBe("ok");
      await waitNode(admin, state, node2, "offline");
      const changes = (node2Log().match(/data-path TLS certificate changed/g) ?? []).length;
      rotated = await rotateCertificate(n);
      expect(rotated).not.toBe(oldPin);
      expect(await relay(n, "data", "upstream", "127.0.0.1:8443")).toBe("ok");
      // The daemon's poll (≤ 30 s) loads the new key and reconnects to report it.
      await waitFor(
        "the second node to load the new certificate",
        async () => (node2Log().match(/data-path TLS certificate changed/g) ?? []).length > changes,
        { timeoutMs: 90_000, intervalMs: 500 },
      );
    });
  } finally {
    expect(await relay(n, "data", "upstream", "127.0.0.1:8443")).toBe("ok");
    expect(await hostRelayCtl(state, n, "pass")).toBe("ok");
  }
  await waitNode(admin, state, node2, "online", n);
  await expect.poll(() => storedPin(state, node2), { timeout: 60_000 }).toBe(rotated);
  updateState((s) => {
    if (s.secondNode !== undefined) s.secondNode.spki = rotated;
  });
  const done = await waitTransfer(
    admin.page,
    state.panelURL,
    server,
    "done with the fresh pin",
    (t) => t.state === "done",
    600_000,
  );
  expect(done.attempt, "the retry succeeded").toBeGreaterThanOrEqual(2);
  expect(await serverNode(admin, state, server)).toBe(node2);
  expect(comparable(await manifestNode2(n, server))).toEqual(before);
});

/**
 * Holds the stream after its first MiB, holds the panel's messages to the
 * second node, lets the stream finish (the target reports verified, D5)
 * and waits for the commit command the panel then sends (held).
 */
async function heldCommit(
  admin: Session,
  state: RunState,
  n: SecondNode,
  server: string,
): Promise<Transfer> {
  expect(await relay(n, "data", "hold-after", String(MIB))).toBe("ok");
  await startTransfer(admin, state, server);
  await waitFor(
    "the stream held mid-way",
    async () => (relayStats(await relay(n, "data", "stats")).held ?? 0) > 0,
    {
      timeoutMs: 180_000,
    },
  );
  expect(await hostRelayCtl(state, n, "hold", "down")).toBe("ok");
  // hold-after off first, so a reconnect in between is not held again;
  // pass then releases the held stream (and clears hold-after too).
  expect(await relay(n, "data", "hold-after", "0")).toBe("ok");
  expect(await relay(n, "data", "pass")).toBe("ok");
  return waitTransfer(
    admin.page,
    state.panelURL,
    server,
    "committing",
    (t) => t.state === "committing",
    180_000,
  );
}

/** Moves the servers clock past CommitGiveUp until the transfer is commit_failed (D24). */
async function giveUp(admin: Session, state: RunState, server: string): Promise<Transfer> {
  await setServersClock(state, GIVE_UP_SECONDS);
  try {
    return await waitTransfer(
      admin.page,
      state.panelURL,
      server,
      "commit_failed",
      (t) => t.state === "commit_failed",
      420_000,
    );
  } finally {
    await setServersClock(state, 0);
  }
}

// AC: SPEC-0011 AC-08
test("D24: a commit the target cannot get for > 24 h is commit_failed and reverted to the source", async ({
  run: state,
}) => {
  test.setTimeout(20 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "revert");
  const node2 = node2ID(state);
  const server = await newServer(admin, state, "e2e-transfer-revert");
  await writeFile(owner, state, server, "random.bin", randomBytes(2 * MIB));
  const before = comparable(await manifestNode1(state, server));
  try {
    await heldCommit(admin, state, n, server);
    // The commit never reaches the target: the link is cut with it held.
    expect(await hostRelayCtl(state, n, "cut")).toBe("ok");
    await waitNode(admin, state, node2, "offline");
    const failed = await giveUp(admin, state, server);
    expect(failed.state).toBe("commit_failed");
  } finally {
    expect(await hostRelayCtl(state, n, "pass")).toBe("ok");
  }
  await waitNode(admin, state, node2, "online", n);
  await test.step("revert with the target online: it confirms its purge first (D37)", async () => {
    const r = await api<Transfer>(
      admin.page,
      state.panelURL,
      "POST",
      transferPath(server, "revert"),
    );
    expect(r.status, `revert (${r.code ?? ""})`).toBe(202);
    await waitTransfer(
      admin.page,
      state.panelURL,
      server,
      "reverted",
      (t) => t.state === "reverted",
      300_000,
    );
  });
  await test.step("the target's purge came first: gone at reverted, its CancelTransfer done before (D37)", async () => {
    // Checked once, right after reverted: no wait that a late purge could pass.
    expect(await existsNode2(n, `${n.dirs.servers}/${server}`), "the target's copy").toBe(false);
    const t = await getTransfer(admin.page, state.panelURL, server);
    const rows = await queryRows(
      state,
      `SELECT row_to_json(r)::text FROM (SELECT c.status, c.completed_at <= t.finished_at AS before_reverted
         FROM servers.commands c JOIN servers.transfers t ON t.id = '${t.id.replace(/[^a-z0-9_]/g, "")}'
        WHERE c.server_id = t.server_id AND c.node_id = t.target_node_id AND c.action = 'transfer_cancel'
          AND c.created_at >= t.created_at ORDER BY c.created_at) r`,
    );
    const cancels = rows.map(
      (r) => JSON.parse(r) as { status: string; before_reverted: boolean | null },
    );
    expect(cancels.length, "a CancelTransfer to the target").toBeGreaterThan(0);
    expect(cancels.at(-1), "succeeded before the transfer turned reverted").toEqual({
      status: "succeeded",
      before_reverted: true,
    });
  });
  expect(await serverNode(admin, state, server)).toBe(node1ID());
  expect(comparable(await manifestNode1(state, server)), "the source data").toEqual(before);
  // F3: admitted at once; a refusal right after a terminal state is a finding.
  expect((await power(owner.page, state.panelURL, server, "start")).status, "start").toBe(202);
  await waitForRuntime(owner.page, server, "running", 120_000);
  expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
});

// AC: SPEC-0011 AC-08
test("D37: a lost commit result, a revert while the target is offline and its reconnect leave exactly one owner", async ({
  run: state,
}) => {
  test.setTimeout(20 * 60_000);
  const n = secondNode(readState());
  const { admin, owner } = await sessions(state, "lost");
  const node2 = node2ID(state);
  const server = await newServer(admin, state, "e2e-transfer-lost");
  const marker = "published-marker.txt";
  await writeFile(owner, state, server, marker, Buffer.from("published on the target\n"));
  // More than the MiB after which the data relay holds the stream.
  await writeFile(owner, state, server, "random.bin", randomBytes(2 * MIB));
  const before = comparable(await manifestNode1(state, server));
  try {
    await heldCommit(admin, state, n, server);
    await test.step("the target commits; its result is held and the link cut", async () => {
      expect(await hostRelayCtl(state, n, "hold", "up")).toBe("ok");
      expect(await hostRelayCtl(state, n, "release", "down")).toBe("ok");
      // CommitTransferIn publishes the staging tree as the live directory.
      await expect
        .poll(() => existsNode2(n, `${dataDir(n.dirs.servers, server)}/${marker}`), {
          timeout: 120_000,
        })
        .toBe(true);
      expect(await hostRelayCtl(state, n, "cut")).toBe("ok");
    });
    await waitNode(admin, state, node2, "offline");
    const failed = await giveUp(admin, state, server);
    expect(failed.state).toBe("commit_failed");
    await test.step("revert while the target is offline: a deletion record (D37)", async () => {
      const r = await api<Transfer>(
        admin.page,
        state.panelURL,
        "POST",
        transferPath(server, "revert"),
      );
      expect(r.status, `revert (${r.code ?? ""})`).toBe(202);
      await waitTransfer(
        admin.page,
        state.panelURL,
        server,
        "reverted",
        (t) => t.state === "reverted",
        300_000,
      );
      expect(await serverNode(admin, state, server)).toBe(node1ID());
      // F3: admitted at once; a refusal right after a terminal state is a finding.
      expect((await power(owner.page, state.panelURL, server, "start")).status, "start").toBe(202);
      await waitForRuntime(owner.page, server, "running", 120_000);
    });
  } finally {
    expect(await hostRelayCtl(state, n, "pass")).toBe("ok");
  }
  await test.step("the target reconnects with the published server and deletes it", async () => {
    await waitNode(admin, state, node2, "online", n);
    await expect
      .poll(() => existsNode2(n, `${n.dirs.servers}/${server}`), {
        message: "the target's copy",
        timeout: 300_000,
      })
      .toBe(false);
    const containers = await captureNode2(
      n,
      "docker",
      ["ps", "--all", "--quiet", "--filter", `label=halvo.server_id=${server}`],
      "node2-docker.log",
    );
    expect(containers.trim(), "no container of the server on the target").toBe("");
  });
  await test.step("exactly one owner: the source, running, with its data", async () => {
    expect(await serverNode(admin, state, server)).toBe(node1ID());
    expect(await runtime(admin, server)).toBe("running");
    const t = await getTransfer(admin.page, state.panelURL, server);
    expect(t.state).toBe("reverted");
    expect((await power(owner.page, state.panelURL, server, "stop")).status).toBe(202);
    await waitForRuntime(owner.page, server, "offline", 120_000);
    // The run on the source wrote the egg's config file (server.properties);
    // every file from before the transfer is unchanged.
    expect(comparable(await manifestNode1(state, server)), "the source data").toMatchObject(before);
  });
});
