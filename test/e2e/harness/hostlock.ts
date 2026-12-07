// One E2E node per Docker host at a time (M5 gate follow-up).
//
// halvod assumes it is the only node on its host: it lists every container
// labelled halvo.server_id as its own (observation, admission recount, the
// resource monitor), owns the `halvo` Docker network, the halvo0 bridge and
// the `inet halvo` nftables table, and its cgroups under halvod.slice. In the
// container mode every run's node shares the VM's host network, cgroups and
// Docker daemon, so two overlapping runs quarantine each other's bridge
// (network_unavailable), count each other's containers, trip over each
// other's restic cgroups, and the first teardown removes the containers the
// other run created after it started (runtime_failed, failed provisioning).
//
// The lock is a Docker network with a fixed name: Docker refuses a second
// network of the same name, so it is a mutex on exactly the shared resource,
// the Docker host, whatever worktree or TMPDIR a run has. Its labels name the
// holder; a holder on this machine whose process is gone is stale and is
// removed by the network's ID, so a lock taken over meanwhile is never hit.

import { appendFileSync, mkdirSync } from "node:fs";
import { hostname } from "node:os";
import { join } from "node:path";
import { capture, run } from "./proc.ts";
import { LOGS_DIR, REPO_ROOT } from "./run-state.ts";

export const HOST_LOCK_NETWORK = "halvo-e2e-host-lock";
export const HOST_LOCK_TIMEOUT_ENV = "HALVO_E2E_HOST_LOCK_TIMEOUT_MS";
/** Several queued runs of up to ~15 min each, or one online run. */
export const HOST_LOCK_TIMEOUT_MS = 90 * 60_000;
const POLL_MS = 5_000;
const LOG = "host-lock.log";
/** Node containers of runs without this lock (older harness revisions). */
const NODE_CONTAINER_PREFIX = "halvo-e2e-node-";

export interface Holder {
  run: string;
  pid: number;
  host: string;
  repo: string;
  since: string;
}

export function holderLabels(h: Holder): string[] {
  return [
    `halvo.e2e.run=${h.run}`,
    `halvo.e2e.pid=${h.pid}`,
    `halvo.e2e.host=${h.host}`,
    `halvo.e2e.repo=${h.repo}`,
    `halvo.e2e.since=${h.since}`,
  ];
}

/** The holder from the lock network's labels, or undefined if they are not a holder's. */
export function parseHolder(labels: unknown): Holder | undefined {
  if (labels === null || typeof labels !== "object") return undefined;
  const l = labels as Record<string, unknown>;
  const pid = Number(l["halvo.e2e.pid"]);
  const text = (k: string) => (typeof l[k] === "string" ? (l[k] as string) : "");
  if (text("halvo.e2e.run") === "" || !Number.isInteger(pid) || pid <= 0) return undefined;
  return {
    run: text("halvo.e2e.run"),
    pid,
    host: text("halvo.e2e.host"),
    repo: text("halvo.e2e.repo"),
    since: text("halvo.e2e.since"),
  };
}

/**
 * Whether a lock is stale: unlabelled, or held by a process of this machine
 * that no longer exists. A holder on another machine is never judged stale.
 */
export function isStale(
  holder: Holder | undefined,
  here: string,
  alive: (pid: number) => boolean,
): boolean {
  if (holder === undefined) return true;
  return holder.host === here && !alive(holder.pid);
}

export function describeHolder(h: Holder | undefined): string {
  if (h === undefined) return "an unlabelled lock";
  return `run ${h.run} (pid ${h.pid} on ${h.host}, ${h.repo}, since ${h.since})`;
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return (err as NodeJS.ErrnoException).code === "EPERM";
  }
}

function note(message: string): void {
  mkdirSync(LOGS_DIR, { recursive: true });
  appendFileSync(join(LOGS_DIR, LOG), `${new Date().toISOString()} ${message}\n`, { mode: 0o600 });
  process.stdout.write(`E2E host lock: ${message}\n`);
}

async function inspectLock(): Promise<{ id: string; holder: Holder | undefined } | undefined> {
  try {
    const out = await capture(
      "docker",
      ["network", "inspect", "--format", "{{.Id}} {{json .Labels}}", HOST_LOCK_NETWORK],
      { log: LOG, timeoutMs: 30_000 },
    );
    const line = out.trim();
    const space = line.indexOf(" ");
    return { id: line.slice(0, space), holder: parseHolder(JSON.parse(line.slice(space + 1))) };
  } catch {
    return undefined; // released meanwhile
  }
}

async function foreignNodes(): Promise<string[]> {
  const out = await capture(
    "docker",
    ["ps", "--filter", `name=^${NODE_CONTAINER_PREFIX}`, "--format", "{{.Names}}"],
    { log: LOG, timeoutMs: 30_000 },
  );
  return out
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s.startsWith(NODE_CONTAINER_PREFIX));
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/**
 * Takes the Docker host for this run, waiting while another run holds it,
 * then waits until no node container of a run without the lock is left.
 * Call before the run's node and containers exist; release in the teardown.
 */
export async function acquireHostLock(runId: string): Promise<void> {
  const timeoutMs = Number(process.env[HOST_LOCK_TIMEOUT_ENV] ?? HOST_LOCK_TIMEOUT_MS);
  const deadline = Date.now() + timeoutMs;
  const here = hostname();
  const me: Holder = {
    run: runId,
    pid: process.pid,
    host: here,
    repo: REPO_ROOT,
    since: new Date().toISOString(),
  };
  let waitingFor = "";
  const wait = async (what: string) => {
    if (Date.now() >= deadline) {
      throw new Error(
        `the Docker host is still in use by ${what} after ${Math.round(timeoutMs / 60_000)} min; ` +
          "halvod is the only node of its host (its containers, the halvo network and bridge, " +
          "the inet halvo table, halvod.slice), so E2E runs on one Docker host cannot overlap",
      );
    }
    if (what !== waitingFor) {
      note(`waiting for ${what}`);
      waitingFor = what;
    }
    await sleep(POLL_MS);
  };
  for (;;) {
    try {
      await run(
        "docker",
        [
          "network",
          "create",
          "--internal",
          ...holderLabels(me).flatMap((l) => ["--label", l]),
          HOST_LOCK_NETWORK,
        ],
        { log: LOG, timeoutMs: 30_000 },
      );
      break;
    } catch {
      const lock = await inspectLock();
      if (lock === undefined) continue;
      if (isStale(lock.holder, here, alive)) {
        note(`removing the stale lock of ${describeHolder(lock.holder)}`);
        // By ID: a lock another waiter took over meanwhile has a new one.
        await run("docker", ["network", "rm", lock.id], { log: LOG, timeoutMs: 30_000 }).catch(
          () => undefined,
        );
        continue;
      }
      await wait(describeHolder(lock.holder));
    }
  }
  note(`run ${runId} holds the Docker host`);
  for (;;) {
    const nodes = await foreignNodes();
    if (nodes.length === 0) return;
    try {
      await wait(`the node container(s) ${nodes.join(", ")} of a run without the host lock`);
    } catch (err) {
      await releaseHostLock(runId);
      throw err;
    }
  }
}

/**
 * Warns about node containers of other runs that started while this run
 * held the host (runs without the lock): their daemon shared this run's
 * network, nftables table and containers, so this run's failures are no
 * evidence. Called by the teardown before the lock is released.
 */
export async function reportOverlaps(runId: string, since: Date): Promise<void> {
  const own = `${NODE_CONTAINER_PREFIX}${runId}`;
  const nodes = (await foreignNodes()).filter((n) => n !== own);
  if (nodes.length === 0) return;
  const started = await capture(
    "docker",
    ["inspect", "--format", "{{.Name}} {{.State.StartedAt}}", ...nodes],
    { log: LOG, timeoutMs: 30_000 },
  ).catch(() => ""); // a node that stopped meanwhile
  const overlapping = started
    .split("\n")
    .map((line) => line.trim().replace(/^\//, "").split(" "))
    .filter(([name, at]) => name !== undefined && at !== undefined && new Date(at) >= since)
    .map(([name, at]) => `${name} (started ${at})`);
  if (overlapping.length > 0) {
    note(
      `WARNING: run ${runId} overlapped with ${overlapping.join(", ")}, started without the ` +
        "host lock; both daemons shared the halvo network, the inet halvo table and the " +
        "containers, so failures of this run are no evidence",
    );
  }
}

/** Releases the lock if this run still holds it. */
export async function releaseHostLock(runId: string): Promise<void> {
  const lock = await inspectLock();
  if (lock?.holder?.run !== runId) return;
  await run("docker", ["network", "rm", lock.id], { log: LOG, timeoutMs: 30_000 });
}
