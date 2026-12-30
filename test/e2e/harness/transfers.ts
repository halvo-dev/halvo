// SPEC-0011 E2E helpers (TASK-0110): transfer and mount API calls, the
// transfer rows the flows wait on, data manifests of a server on either
// node, the fixture panel's servers clock and the malicious source.
//
// Reads of the panel database are read-only SELECTs through psql in the
// run's PostgreSQL container (harness/activity.ts queryRows); the one value
// of a secret kind they return (the sealed attempt token) goes to the
// malicious source's stdin and nowhere else.

import { execFile, spawn } from "node:child_process";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import { queryRows } from "./activity.ts";
import { NODE_BACKUP_WORK_DIR, NODE_BIN_DIR, rootArgv } from "./node.ts";
import { captureNode2, type SecondNode, tryNode2 } from "./node2.ts";
import { capture } from "./proc.ts";
import { BIN_DIR, RUN_DIR_ENV, type RunState, runDir } from "./run-state.ts";
import { waitFor } from "./wait.ts";

export type Transfer = components["schemas"]["Transfer"];
export type TransferState = components["schemas"]["TransferState"];

/** Secret kinds the transfer suite must have registered (artifacts.spec.ts). */
export const TRANSFER_SECRET_KINDS = ["enrollment-token", "files-token"];

export interface Answer<T> {
  status: number;
  body: T | null;
  code?: string;
}

/** One panel API call (any method) without a status assertion. */
export async function api<T>(
  page: Page,
  panelURL: string,
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  data?: unknown,
): Promise<Answer<T>> {
  const res = await page.request.fetch(path, {
    method,
    headers: { Origin: panelURL },
    ...(data === undefined ? {} : { data }),
  });
  const text = await res.text();
  let body: unknown = null;
  try {
    body = text === "" ? null : JSON.parse(text);
  } catch {
    body = null;
  }
  const code = (body as { code?: string } | null)?.code;
  return { status: res.status(), body: res.ok() ? (body as T) : null, code };
}

/** A call whose status must be `want`. */
export async function apiOK<T>(
  page: Page,
  panelURL: string,
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  want: number,
  data?: unknown,
): Promise<T> {
  const r = await api<T>(page, panelURL, method, path, data);
  expect(r.status, `${method} ${path} (${r.code ?? "no code"})`).toBe(want);
  return r.body as T;
}

export const transferPath = (server: string, action = "") =>
  `/api/application/servers/${server}/transfer${action === "" ? "" : `/${action}`}`;

export const getTransfer = (page: Page, url: string, server: string) =>
  apiOK<Transfer>(page, url, "GET", transferPath(server), 200);

/**
 * Polls the server's transfer until `done` holds; a terminal state other
 * than the awaited ones ends the wait with the transfer's error code.
 */
export async function waitTransfer(
  page: Page,
  url: string,
  server: string,
  what: string,
  done: (t: Transfer) => boolean,
  timeoutMs = 240_000,
): Promise<Transfer> {
  let last: Transfer | undefined;
  await expect
    .poll(
      async () => {
        last = await getTransfer(page, url, server);
        if (done(last)) return "done";
        return `${last.state}/${last.phase ?? "-"} attempt ${last.attempt} ${last.error_code ?? ""}`.trim();
      },
      {
        message: `transfer of ${server}: ${what}`,
        timeout: timeoutMs,
        intervals: [250, 500, 1000],
      },
    )
    .toBe("done");
  return last as Transfer;
}

const validID = (prefix: string, id: string) => new RegExp(`^${prefix}_[0-9a-z]{26}$`).test(id);

export interface TransferRow {
  id: string;
  state: string;
  attempt: number;
  error_code: string | null;
  token_jti: string | null;
  sealed: string | null;
  prepare_status: string | null;
  out_status: string | null;
  commit_status: string | null;
}

/** The transfer row with its command states (read-only). */
export async function transferRow(state: RunState, transferID: string): Promise<TransferRow> {
  if (!validID("trf", transferID)) throw new Error("not a transfer ID");
  const rows = await queryRows(
    state,
    `SELECT row_to_json(r)::text FROM (SELECT t.id, t.state, t.attempt, t.error_code, t.token_jti,
       encode(t.token_sealed, 'base64') AS sealed,
       (SELECT c.status FROM servers.commands c WHERE c.id = t.prepare_command_id) AS prepare_status,
       (SELECT c.status FROM servers.commands c WHERE c.id = t.out_command_id) AS out_status,
       (SELECT c.status FROM servers.commands c WHERE c.id = t.commit_command_id) AS commit_status
     FROM servers.transfers t WHERE t.id = '${transferID}') r`,
  );
  if (rows.length !== 1) throw new Error(`transfer ${transferID} not found`);
  return JSON.parse(rows[0] as string) as TransferRow;
}

/** The data-path pin the panel stored from the node's latest Hello (D40), hex. */
export async function storedPin(state: RunState, nodeID: string): Promise<string> {
  if (!validID("node", nodeID)) throw new Error("not a node ID");
  const rows = await queryRows(
    state,
    `SELECT coalesce(encode(data_tls_spki_sha256, 'hex'), '') FROM infra.nodes WHERE id = '${nodeID}'`,
  );
  return (rows[0] ?? "").trim();
}

/** Whether every command of the transfer to `nodeID` has a final status. */
export async function pendingCommands(
  state: RunState,
  serverID: string,
  nodeID: string,
): Promise<number> {
  if (!validID("srv", serverID) || !validID("node", nodeID)) throw new Error("not an ID");
  const rows = await queryRows(
    state,
    `SELECT count(*) FROM servers.commands WHERE server_id = '${serverID}' AND node_id = '${nodeID}'
       AND status IN ('pending', 'sent', 'accepted')`,
  );
  return Number((rows[0] ?? "0").trim());
}

export interface FileFact {
  type: string;
  mode: string;
  mtime: string;
  size: string;
  sha256?: string;
}

/**
 * Parses `stat -c '%n|%F|%a|%Y|%s'` and `sha256sum` output below `dir` into
 * one manifest keyed by the path relative to `dir`.
 */
export function parseManifest(dir: string, statOut: string, sumOut: string): Map<string, FileFact> {
  const prefix = `${dir}/`;
  const out = new Map<string, FileFact>();
  for (const line of statOut.split("\n")) {
    if (line === "") continue;
    const [name, type, mode, mtime, size] = line.split("|");
    if (name === undefined || !name.startsWith(prefix) || size === undefined) continue;
    out.set(name.slice(prefix.length), {
      type: type ?? "",
      mode: mode ?? "",
      mtime: mtime ?? "",
      size,
    });
  }
  for (const line of sumOut.split("\n")) {
    const m = /^([0-9a-f]{64}) {2}(.+)$/.exec(line);
    if (m === null || !(m[2] as string).startsWith(prefix)) continue;
    const fact = out.get((m[2] as string).slice(prefix.length));
    if (fact !== undefined) fact.sha256 = m[1];
  }
  return out;
}

const statArgs = (dir: string) => [
  dir,
  "-mindepth",
  "1",
  "-exec",
  "stat",
  "-c",
  "%n|%F|%a|%Y|%s",
  "--",
  "{}",
  "+",
];
const sumArgs = (dir: string) => [dir, "-type", "f", "-exec", "sha256sum", "--", "{}", "+"];

/**
 * The tenant's data directory inside a server's volume: halvod's layout
 * keeps `data` (bind-mounted as /home/container) beside its own `recovery`
 * area (internal/daemon/layout, SPEC-0005 D50).
 */
export const dataDir = (serversDir: string, serverID: string) => `${serversDir}/${serverID}/data`;

/** The manifest of a server's data directory on the first node (as root). */
export async function manifestNode1(
  state: RunState,
  serverID: string,
): Promise<Map<string, FileFact>> {
  const dir = dataDir(state.daemonDirs.servers, serverID);
  const asRootOut = (args: string[]) => {
    const [program, argv] = rootArgv(state.node, "find", args);
    return capture(program, argv, { log: "manifest.log", timeoutMs: 120_000 });
  };
  return parseManifest(dir, await asRootOut(statArgs(dir)), await asRootOut(sumArgs(dir)));
}

/** The manifest of a server's data directory on the second node. */
export async function manifestNode2(
  n: SecondNode,
  serverID: string,
): Promise<Map<string, FileFact>> {
  const dir = dataDir(n.dirs.servers, serverID);
  return parseManifest(
    dir,
    await captureNode2(n, "find", statArgs(dir), "manifest.log", 120_000),
    await captureNode2(n, "find", sumArgs(dir), "manifest.log", 120_000),
  );
}

/** Regular files and directories only, as plain objects for an equality assertion. */
export function comparable(m: Map<string, FileFact>): Record<string, FileFact> {
  const out: Record<string, FileFact> = {};
  for (const [k, v] of [...m.entries()].sort(([a], [b]) => a.localeCompare(b))) {
    if (v.type === "regular file" || v.type === "regular empty file") {
      out[k] = { ...v, type: "file" };
    } else if (v.type === "directory") {
      out[k] = { type: "directory", mode: v.mode, mtime: "", size: "" };
    }
  }
  return out;
}

/** Whether a path exists on the second node. */
export async function existsNode2(n: SecondNode, path: string): Promise<boolean> {
  // `test -e`: 0 exists, 1 absent; any other status (docker exec or the
  // container failing) is an error, never "absent" (a negative check must
  // not pass because the probe did not run).
  const r = await tryNode2(n, "test", ["-e", path]);
  if (r.code === 0) return true;
  if (r.code === 1) return false;
  throw new Error(`cannot check ${path} on the second node (exit ${r.code}): ${r.output.trim()}`);
}

/** The entries of a directory on the second node; absent is empty, an exec error throws. */
export async function entriesNode2(n: SecondNode, dir: string): Promise<string[]> {
  if (!(await existsNode2(n, dir))) return [];
  const listed = await tryNode2(n, "find", [dir, "-mindepth", "1"]);
  return findEntries(dir, listed, () => existsNode2(n, dir));
}

/**
 * The entries `find <dir> -mindepth 1` listed. The daemon purges a failed
 * transfer attempt's tree on its own schedule, so the tree can vanish between
 * the existence check and the walk, or during it (TASK-0310: T-X01 failed with
 * "No such file or directory" for the data directory itself). Such a failure
 * counts only when every error is a vanished path and the directory is gone
 * now; what find listed before is kept, so an entry it saw still fails the
 * caller's check. Any other failure throws.
 */
export async function findEntries(
  dir: string,
  r: { code: number; stdout: string; stderr: string },
  exists: () => Promise<boolean>,
): Promise<string[]> {
  const listed = r.stdout.split("\n").filter((l) => l !== "");
  if (r.code === 0) return listed;
  const errors = r.stderr.split("\n").filter((l) => l !== "");
  const vanished =
    errors.length > 0 && errors.every((l) => l.endsWith(": No such file or directory"));
  if (vanished && !(await exists())) return listed;
  throw new Error(`listing ${dir} on the second node failed (exit ${r.code}): ${r.stderr.trim()}`);
}

/** The fixture panel's servers clock offset (SPEC-0011 D24 via tools/backuppanel). */
export function setServersClock(state: RunState, offsetSeconds: number): Promise<void> {
  const container = state.node.mode === "container";
  return new Promise((resolve, reject) => {
    execFile(
      container ? "docker" : join(BIN_DIR, "e2e-backuppanel"),
      container
        ? [
            "exec",
            "--user",
            `${state.containerUid}:${state.containerGid}`,
            "--env",
            RUN_DIR_ENV,
            "--env",
            `HALVO_E2E_BACKUP_WORK_DIR=${NODE_BACKUP_WORK_DIR}`,
            state.node.container ?? "",
            `${NODE_BIN_DIR}/e2e-backuppanel`,
            "control",
            "servers-clock",
            String(offsetSeconds),
          ]
        : ["control", "servers-clock", String(offsetSeconds)],
      { timeout: 30_000, maxBuffer: 1 << 16 },
      (error, stdout) => {
        if (error !== null) {
          reject(new Error("setting the servers clock failed"));
          return;
        }
        const body = JSON.parse(stdout) as { servers_clock_offset_seconds?: number };
        if (body.servers_clock_offset_seconds !== offsetSeconds)
          reject(new Error("servers clock not set"));
        else resolve();
      },
    );
  });
}

export type ProbeCase =
  | "escape-parent"
  | "escape-absolute"
  | "escape-dotdot"
  | "escape-deep"
  | "hardlink"
  | "oversize"
  | "trailer"
  | "truncated"
  | "valid";

/** Every file the escape cases could have created, anywhere on the second node. */
export async function escapedNames(n: SecondNode): Promise<string[]> {
  // The node's root is a volume (its own filesystem), so it is searched
  // explicitly beside the container's root filesystem and /tmp.
  const out = await captureNode2(
    n,
    "find",
    [n.dirs.root, "/tmp", "/", "-xdev", "-name", "halvo-escape-*", "-print"],
    "node2-snapshot.log",
    120_000,
  );
  return [...new Set(out.split("\n").filter((l) => l !== ""))];
}

/**
 * Runs the malicious source (tools/transferprobe) against the second node's
 * data path with the attempt's sealed token on stdin; returns its status
 * line ("status <code> <problem type>").
 */
export function maliciousStream(n: SecondNode, row: TransferRow, kind: ProbeCase): Promise<string> {
  if (row.token_jti === null || row.sealed === null) throw new Error("the attempt has no token");
  const sealed = row.sealed;
  return new Promise((resolve, reject) => {
    const child = spawn(
      join(BIN_DIR, "e2e-transferprobe"),
      [
        "stream",
        "-master",
        join(runDir(), "master.key"),
        "-transfer",
        row.id,
        "-jti",
        row.token_jti as string,
        "-url",
        n.publicURL,
        "-case",
        kind,
      ],
      { stdio: ["pipe", "pipe", "pipe"], shell: false },
    );
    let out = "";
    let err = "";
    child.stdout.setEncoding("utf8").on("data", (c: string) => {
      out += c;
    });
    child.stderr.setEncoding("utf8").on("data", (c: string) => {
      err += c;
    });
    const timer = setTimeout(() => child.kill("SIGKILL"), 4 * 60_000);
    child.on("error", reject);
    // "close", not "exit": see capture in proc.ts.
    child.on("close", (code) => {
      clearTimeout(timer);
      if (code === 0) resolve(out.trim());
      else reject(new Error(`transferprobe ${kind} failed (exit ${code}): ${err.trim()}`));
    });
    child.stdin.end(sealed);
  });
}

/** Waits until the transfer's current attempt is claimed on the target with a token (D3). */
export async function waitClaimed(
  state: RunState,
  transferID: string,
  attempt: number,
): Promise<TransferRow> {
  let row: TransferRow | undefined;
  await waitFor(
    `attempt ${attempt} of ${transferID} claimed`,
    async () => {
      row = await transferRow(state, transferID);
      return row.attempt === attempt && row.token_jti !== null && row.prepare_status === "accepted";
    },
    { timeoutMs: 180_000, intervalMs: 250 },
  );
  return row as TransferRow;
}
