// SPEC-0006 E2E helpers. API shapes come from the frozen generated contract.

import { execFile } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { gunzipSync } from "node:zlib";
import { expect, type Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import { call, ok } from "./network.ts";
import { NODE_BACKUP_WORK_DIR, NODE_BIN_DIR } from "./node.ts";
import { BIN_DIR, RUN_DIR_ENV, readState, registerSecret, runDir } from "./run-state.ts";

export type Backup = components["schemas"]["Backup"];
export type BackupTargetCreate = components["schemas"]["BackupTargetCreate"];
export type DownloadGrant = components["schemas"]["BackupDownloadGrant"];
export const backupPath = (server: string, backup?: string) =>
  `/api/client/servers/${server}/backups${backup === undefined ? "" : `/${backup}`}`;

export interface BackupProof {
  repository_id?: string;
  idle?: boolean;
  snapshots?: string[];
  forgotten?: string[];
  read_status?: number;
  delete_status?: number;
  injected_snapshot?: string;
  suspicious?: boolean;
  pruned?: boolean;
  database_absent?: boolean;
  files?: Record<string, string>;
}

/** Private Unix-socket control; child errors never echo stdout or secrets. */
export async function backupProof(
  operation: "inspect" | "protect" | "offline" | "idle",
  backup: string,
): Promise<BackupProof> {
  const proof = await new Promise<BackupProof>((resolve, reject) => {
    const state = readState();
    const container = state.node.mode === "container";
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
            operation,
            backup,
          ]
        : ["control", operation, backup],
      {
        timeout: 190_000,
        maxBuffer: 1 << 20,
      },
      (error, stdout) => {
        if (error !== null) {
          reject(
            new Error(
              `backup ${operation} probe failed (code=${error.code ?? "none"}, ` +
                `signal=${error.signal ?? "none"}, stdout_bytes=${Buffer.byteLength(stdout)})`,
            ),
          );
          return;
        }
        try {
          resolve(JSON.parse(stdout) as BackupProof);
        } catch {
          reject(
            new Error(
              `invalid backup ${operation} proof (stdout_bytes=${Buffer.byteLength(stdout)})`,
            ),
          );
        }
      },
    );
  });
  const entries = JSON.parse(
    readFileSync(join(runDir(), "backup-secret-catalog.json"), "utf8"),
  ) as Array<{ label: string; value: string }>;
  for (const entry of entries) registerSecret(entry.label, entry.value);
  return proof;
}

/**
 * Private fixture produced by gateway setup once TASK-0056/0076 merge.
 * Never attach this file: the S3 target request contains its write-only key.
 */
export function gatewayTarget(kind: "gateway_disk" | "gateway_s3"): BackupTargetCreate {
  const fixtures = JSON.parse(
    readFileSync(join(runDir(), "backup-targets.json"), "utf8"),
  ) as Record<string, BackupTargetCreate>;
  const target = fixtures[kind];
  if (target?.kind !== kind || target.gateway_url === undefined || target.gateway_url === null) {
    throw new Error(`gateway setup did not provide ${kind} (TASK-0056/0076 completion gate)`);
  }
  if (new URL(target.gateway_url).protocol !== "https:") {
    throw new Error("backup fixture gateway must use TLS");
  }
  if (target.s3?.secret_access_key !== undefined) {
    registerSecret("backup-s3-secret", target.s3.secret_access_key);
  }
  return target;
}

/**
 * Wait for a documented exclusive-job refusal to clear; every other status
 * fails. `timeoutMs` bounds the wait (30 s unless a caller follows a fresh
 * repository's first backup, whose follow-up jobs take longer on a loaded host).
 */
export async function admitBackupOperation<T>(
  page: Page,
  panelURL: string,
  method: "POST" | "DELETE",
  path: string,
  data?: unknown,
  admitted = 202,
  timeoutMs = 30_000,
): Promise<T> {
  let body: T | null = null;
  await expect
    .poll(
      async () => {
        const response = await call<T>(page, panelURL, method, path, data);
        if (response.status === 409 && response.problem.code === "backup_repository_busy")
          return false;
        expect(response.status, `${method} ${path} (${response.problem.code ?? "no code"})`).toBe(
          admitted,
        );
        body = response.body;
        return true;
      },
      {
        message: `repository admits ${method} ${path}`,
        timeout: timeoutMs,
        intervals: [100, 250, 500],
      },
    )
    .toBe(true);
  return body as T;
}

/** A terminal receipt; only D113's documented busy refusal is retryable. */
export class BackupOperationFailure extends Error {
  readonly problemType: string | null | undefined;

  constructor(
    operation: "backup" | "restore" | "download",
    problemType: string | null | undefined,
  ) {
    super(`${operation} failed (${problemType ?? "missing outcome"})`);
    this.problemType = problemType;
  }
}

/** One new admission after D113 loses to an exclusive job; never retry other failures. */
export async function retryBusyOperation<T>(
  operation: (attempt: number) => Promise<T>,
): Promise<T> {
  try {
    return await operation(0);
  } catch (error) {
    if (
      !(error instanceof BackupOperationFailure) ||
      error.problemType !== "urn:halvo:problem:backup_repository_busy"
    )
      throw error;
  }
  return operation(1);
}

/** Terminal failures end the wait; a failed backup is never polled into a pass. */
export async function waitForBackup(
  page: Page,
  panelURL: string,
  server: string,
  id: string,
): Promise<Backup> {
  let result: Backup | undefined;
  await expect
    .poll(
      async () => {
        result = await ok<Backup>(page, panelURL, "GET", backupPath(server, id), 200);
        return result.state === "succeeded" || result.state === "failed";
      },
      { message: `backup ${id} terminal receipt`, timeout: 180_000, intervals: [250, 500, 1000] },
    )
    .toBe(true);
  if (result?.state !== "succeeded") {
    throw new BackupOperationFailure("backup", result?.error_type);
  }
  expect(result.snapshot_id).toMatch(/^[a-f0-9]{64}$/);
  return result;
}

export async function readyDownload(
  page: Page,
  panelURL: string,
  server: string,
  backup: string,
): Promise<DownloadGrant> {
  return retryBusyOperation(async () => {
    expect((await backupProof("idle", backup)).idle).toBe(true);
    const initial = await admitBackupOperation<DownloadGrant>(
      page,
      panelURL,
      "POST",
      `${backupPath(server, backup)}/download`,
    );
    let grant = initial;
    await expect
      .poll(
        async () => {
          grant = await ok<DownloadGrant>(
            page,
            panelURL,
            "GET",
            `${backupPath(server, backup)}/downloads/${initial.download_id}`,
            200,
          );
          if (grant.token !== null) registerSecret("backup-download-token", grant.token);
          return grant.state !== "preparing";
        },
        { message: "backup download preparation", timeout: 120_000, intervals: [250, 500, 1000] },
      )
      .toBe(true);
    if (grant.state === "failed") {
      throw new BackupOperationFailure("download", grant.error_type);
    }
    if (grant.state !== "ready" || grant.url === null || grant.token === null) {
      throw new Error(`download is ${grant.state} (${grant.error_type ?? "no code"})`);
    }
    assertDownloadURL(grant);
    return grant;
  });
}

/** Tokens stay in the form body, never URL parameters, path or userinfo. */
export function assertDownloadURL(grant: DownloadGrant): void {
  if (grant.url === null || grant.token === null) throw new Error("download grant is not ready");
  const url = new URL(grant.url);
  if (
    url.search !== "" ||
    url.hash !== "" ||
    url.username !== "" ||
    url.password !== "" ||
    grant.url.includes(grant.token)
  ) {
    throw new Error("backup download URL exposes credentials or parameters");
  }
}

/**
 * Hands the grant's token to the node. The answer is the stream itself or, for
 * a resumable grant, the redirect to its download session.
 */
export function exchangeBackupGrant(
  grant: DownloadGrant,
  signal = AbortSignal.timeout(30_000),
): Promise<Response> {
  assertDownloadURL(grant);
  return fetch(grant.url as string, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ token: grant.token as string }),
    redirect: "manual",
    signal,
  });
}

/** Where the answer to a resumable grant leads, with the cookie of its download session. */
export function exportSession(
  grant: DownloadGrant,
  exchanged: Response,
): { url: URL; cookie: string } {
  expect(exchanged.status, "a resumable grant becomes a download session").toBe(303);
  const [cookie = ""] = (exchanged.headers.getSetCookie()[0] ?? "").split(";");
  registerSecret("download-session-cookie", cookie.slice(cookie.indexOf("=") + 1));
  const url = new URL(exchanged.headers.get("location") ?? "", grant.url ?? "");
  expect(url.origin, "the session is on the same node").toBe(new URL(grant.url ?? "").origin);
  return { url, cookie };
}

/**
 * The download as a browser gets it: the stream of the answer or, for a
 * resumable grant (SPEC-0006 D124), the export behind the redirect.
 */
export async function downloadBackup(
  grant: DownloadGrant,
  signal = AbortSignal.timeout(30_000),
): Promise<Response> {
  const exchanged = await exchangeBackupGrant(grant, signal);
  if (grant.resumable !== true) return exchanged;
  const { url, cookie } = exportSession(grant, exchanged);
  return fetch(url, { headers: { Cookie: cookie }, redirect: "error", signal });
}

/**
 * Fixture tar reader, bounded to 16 MiB. Restic may emit PAX timestamps;
 * handle their per-entry metadata and reject unsupported content records.
 */
export function archiveFiles(gzip: Buffer): Map<string, Buffer> {
  const tar = gunzipSync(gzip, { maxOutputLength: 16 * 1024 * 1024 });
  const files = new Map<string, Buffer>();
  let offset = 0;
  let extendedPath: string | undefined;
  const field = (start: number, length: number) =>
    tar
      .subarray(start, start + length)
      .toString("utf8")
      .split("\0")[0] ?? "";
  for (; offset + 512 <= tar.length; ) {
    const header = tar.subarray(offset, offset + 512);
    if (header.every((b) => b === 0)) {
      if (!tar.subarray(offset).every((b) => b === 0) || tar.length - offset < 1024)
        throw new Error("invalid tar terminator");
      return files;
    }
    const sizeField = field(offset + 124, 12).trim();
    if (!/^[0-7]+$/.test(sizeField)) throw new Error("invalid tar size");
    const size = Number.parseInt(sizeField, 8);
    const raw = [field(offset + 345, 155), field(offset, 100)].filter(Boolean).join("/");
    const name = (extendedPath ?? raw).replace(/^\.\//, "").replace(/^data\//, "");
    if (name.startsWith("/") || name.split("/").includes("..")) throw new Error("invalid tar path");
    const type = field(offset + 156, 1);
    const start = offset + 512;
    if (start + size > tar.length) throw new Error("truncated tar body");
    if (type === "x") {
      extendedPath = undefined;
      const data = tar.subarray(start, start + size);
      for (let at = 0; at < data.length; ) {
        const space = data.indexOf(32, at);
        if (space < at || space - at > 8) throw new Error("invalid PAX length");
        const digits = data.subarray(at, space).toString("ascii");
        const length = Number(digits);
        if (
          !/^\d+$/.test(digits) ||
          length <= space - at + 1 ||
          at + length > data.length ||
          data[at + length - 1] !== 10
        )
          throw new Error("invalid PAX record");
        const record = data.subarray(space + 1, at + length - 1).toString("utf8");
        if (record.startsWith("path=")) extendedPath = record.slice(5);
        at += length;
      }
    } else if (type === "" || type === "0") {
      if (files.has(name)) throw new Error("duplicate tar path");
      files.set(name, tar.subarray(start, start + size));
    } else if (type !== "5") throw new Error(`unsupported fixture tar record ${type}`);
    if (type !== "x") extendedPath = undefined;
    offset = start + Math.ceil(size / 512) * 512;
  }
  throw new Error("missing tar terminator");
}

/**
 * Require an open, paused stream before revocation, then demand EOF/error by
 * a deadline. Timeout aborts are failures, never accepted as proof of S-03.
 */
export async function expectRevokedStream(
  response: Response,
  revoke: () => Promise<void>,
  minimumCompleteBytes: number,
  deadlineMs = 5_000,
): Promise<void> {
  const reader = response.body?.getReader();
  if (reader === undefined) throw new Error("download response has no stream");
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const first = await reader.read();
    expect(first.done, "stream must be active before revocation").toBe(false);
    let received = first.value?.length ?? 0;
    await revoke();
    const ended = (async () => {
      try {
        for (;;) {
          const next = await reader.read();
          if (next.done) break;
          received += next.value.length;
        }
      } catch (error) {
        if (
          error instanceof Error &&
          (error.name === "AbortError" || error.name === "TimeoutError")
        )
          throw error;
        // A server-side connection reset is also a terminal stream result.
      }
      expect(received, "a complete download is not evidence of revocation").toBeLessThan(
        minimumCompleteBytes,
      );
    })();
    await Promise.race([
      ended,
      new Promise<never>((_, reject) => {
        timer = setTimeout(
          () => reject(new Error("revoked download did not end before deadline")),
          deadlineMs,
        );
      }),
    ]);
  } finally {
    if (timer !== undefined) clearTimeout(timer);
    await reader.cancel().catch(() => undefined);
  }
}
