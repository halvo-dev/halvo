// Files helpers of the M3 suite (SPEC-0003 § 2, § 3; TASK-0026).
//
// Panel calls (files token, SFTP details) go through the browser session's
// request context, so they carry its cookie and land in its trace (redacted
// by the fixtures). Daemon File API calls run from the test process with
// Node's fetch and the token as a bearer header or form field, the way an
// automation client calls it (no Origin header, D17); they are not recorded
// anywhere. Every token is registered as a secret before it is used.

import { expect, type Page } from "@playwright/test";
import { registerSecret } from "./run-state.ts";
import type { SftpTarget } from "./sftp.ts";

// Minimal views of the contract's schemas (contracts/openapi/{panel,daemon}.yaml).
export interface FilesToken {
  token: string;
  expires_at: string;
  access: "read" | "write";
  perms: string[];
  base_url: string;
}

export interface SftpDetails {
  enabled: boolean;
  host: string | null;
  port: number | null;
  username: string;
  host_key_fingerprint: string | null;
}

export interface Entry {
  name: string;
  type: "file" | "directory" | "symlink" | "other";
  size: number;
  mode: string;
  modified_at: string;
  addressable: boolean;
}

export interface EntryList {
  path: string;
  entries: Entry[];
  truncated: boolean;
  usage: { used_bytes: number; quota_bytes: number; reconciled_at: string | null };
}

export interface FileOperation {
  id: string;
  kind: "compress" | "extract";
  state: "queued" | "running" | "cleaning" | "succeeded" | "failed" | "canceled";
  error_type: string | null;
}

const FINAL_OPERATION = new Set(["succeeded", "failed", "canceled"]);

/** POST /api/client/servers/{id}/files-token; the answer, with the token registered. */
export async function requestFilesToken(
  page: Page,
  panelURL: string,
  serverId: string,
  access: "read" | "write",
): Promise<{ status: number; code?: string; token?: FilesToken }> {
  const res = await page.request.post(`/api/client/servers/${serverId}/files-token`, {
    headers: { Origin: panelURL },
    data: { access },
  });
  const body = (await res.json().catch(() => ({}))) as Record<string, unknown>;
  if (res.status() === 200) {
    const token = body as unknown as FilesToken;
    registerSecret("files-token", token.token);
    return { status: 200, token };
  }
  return { status: res.status(), code: body.code as string | undefined };
}

export async function filesToken(
  page: Page,
  panelURL: string,
  serverId: string,
  access: "read" | "write",
): Promise<FilesToken> {
  const r = await requestFilesToken(page, panelURL, serverId, access);
  expect(r.status, `files token (${access}) for ${serverId}`).toBe(200);
  return r.token as FilesToken;
}

export async function getSftpDetails(
  page: Page,
  serverId: string,
): Promise<{ status: number; code?: string; details?: SftpDetails }> {
  const res = await page.request.get(`/api/client/servers/${serverId}/sftp`);
  const body = (await res.json().catch(() => ({}))) as Record<string, unknown>;
  return res.status() === 200
    ? { status: 200, details: body as unknown as SftpDetails }
    : { status: res.status(), code: body.code as string | undefined };
}

/** The target to connect to, from SftpDetails; fails if SFTP is not offered. */
export function sftpTarget(details: SftpDetails): SftpTarget {
  if (
    !details.enabled ||
    details.host === null ||
    details.port === null ||
    details.host_key_fingerprint === null
  ) {
    throw new Error("SFTP is not enabled for the server (SftpDetails.enabled is false)");
  }
  return {
    host: details.host,
    port: details.port,
    username: details.username,
    fingerprint: details.host_key_fingerprint,
  };
}

/** A token's base URL pointed at another server of the same node (cross-server case). */
export function baseURLFor(base: string, from: string, to: string): string {
  const suffix = `/api/servers/${from}/fs`;
  if (!base.endsWith(suffix)) {
    throw new Error("base_url does not end in /api/servers/<server_id>/fs");
  }
  return `${base.slice(0, -suffix.length)}/api/servers/${to}/fs`;
}

export interface FsCall {
  method?: string;
  body?: BodyInit;
  headers?: Record<string, string>;
  /** Overrides the token's base_url (cross-server cases). */
  baseURL?: string;
  signal?: AbortSignal;
}

/** One File API request with the token as bearer. */
export function fsFetch(token: FilesToken, path: string, call: FsCall = {}): Promise<Response> {
  return fetch(`${call.baseURL ?? token.base_url}${path}`, {
    method: call.method ?? "GET",
    body: call.body,
    headers: { Authorization: `Bearer ${token.token}`, ...call.headers },
    signal: call.signal,
  });
}

export const q = (path: string) => encodeURIComponent(path);

/** status and the problem code (RFC 9457 `code`) of a failed response; consumes the body. */
export async function problem(
  res: Response,
): Promise<{ status: number; code: string | undefined }> {
  const body = (await res.json().catch(() => ({}))) as { code?: string };
  return { status: res.status, code: body.code };
}

export async function listEntries(token: FilesToken, dir: string): Promise<EntryList> {
  const res = await fsFetch(token, `/entries?path=${q(dir)}`);
  if (res.status !== 200) {
    expect(await problem(res), `list ${dir}`).toEqual({ status: 200 });
  }
  return (await res.json()) as EntryList;
}

export async function entryNames(token: FilesToken, dir: string): Promise<string[]> {
  return (await listEntries(token, dir)).entries.map((e) => e.name);
}

export async function readContent(token: FilesToken, path: string): Promise<Buffer> {
  const res = await fsFetch(token, `/content?path=${q(path)}`);
  if (res.status !== 200) {
    expect(await problem(res), `read ${path}`).toEqual({ status: 200 });
  }
  return Buffer.from(await res.arrayBuffer());
}

/** The download form POST (D8) from the test process: the token travels in the body. */
export function downloadForm(
  token: FilesToken,
  path: string,
  opts: { baseURL?: string; signal?: AbortSignal } = {},
): Promise<Response> {
  return fetch(`${opts.baseURL ?? token.base_url}/download`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ token: token.token, path }).toString(),
    signal: opts.signal,
  });
}

export async function waitForOperation(
  token: FilesToken,
  id: string,
  timeoutMs = 120_000,
): Promise<FileOperation> {
  let last: FileOperation | undefined;
  await expect
    .poll(
      async () => {
        const res = await fsFetch(token, `/operations/${id}`);
        if (res.status !== 200) {
          return `http ${res.status}`;
        }
        last = (await res.json()) as FileOperation;
        return FINAL_OPERATION.has(last.state);
      },
      { message: `file operation ${id}`, timeout: timeoutMs, intervals: [250, 500, 1000] },
    )
    .toBe(true);
  return last as FileOperation;
}
