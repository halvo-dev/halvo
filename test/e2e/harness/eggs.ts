// Egg and server helpers of the SPEC-0002 flows (TASK-0020).
//
// Browser steps go through the SPA (locators in ui.ts); state checks and
// waits use the panel API with the same session (page.request carries the
// session cookie and lands in the trace, which the fixtures redact). All
// waits poll an observable state with an explicit timeout; nothing sleeps.

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, type Page, type Response } from "@playwright/test";
import type { Session } from "./fixtures.ts";
import { EGG_FIXTURES_DIR } from "./run-state.ts";
import { eggImport, routes } from "./ui.ts";

export const eggFixture = (name: string): string => join(EGG_FIXTURES_DIR, name);
export const readEggFixture = (name: string): string => readFileSync(eggFixture(name), "utf8");

// Minimal views of the contract's schemas (contracts/openapi/panel.yaml);
// only the fields the flows read.
export interface EggDefinition {
  name: string;
  images: Array<{ label: string; ref: string }>;
  startup: Array<{ label: string; argv: string[] }>;
  started: { substrings: string[]; regexes: string[]; strip_ansi: boolean };
  install: { image: string; shell: string; script: string; timeout_seconds: number } | null;
  variables: Array<{ env_name: string; name: string; default: string; user_access: string }>;
  config_files: Array<{ path: string; parser: string }>;
  [key: string]: unknown;
}

export interface EggImportPreview {
  id: string;
  format: string;
  definition: EggDefinition | null;
  issues: Array<{ severity: string; code: string; detail: string }>;
  error_count: number;
}

export interface EggRecord {
  id: string;
  version: number;
  definition: EggDefinition;
}

export interface InstallStatus {
  state: string;
  attempt_command_id: string | null;
  error_type: string | null;
  exit_code: number | null;
  log_tail: string[];
  log_truncated: boolean;
}

export interface AdminServer {
  server: {
    id: string;
    provisioning: string;
    provisioning_error_type: string | null;
    runtime_state: string;
    install_state?: string;
    egg: string;
    egg_id?: string;
  };
  variables: Array<{ env_name: string; value: string; user_access: string }>;
  install: InstallStatus;
}

const isPath = (method: string, path: RegExp) => (r: Response) =>
  r.request().method() === method && path.test(new URL(r.url()).pathname);

export const IMPORT_POST = isPath("POST", /^\/api\/application\/egg-imports$/);
export const CONFIRM_POST = isPath("POST", /^\/api\/application\/egg-imports\/[^/]+\/confirm$/);

export type ImportSource = { file: string } | { paste: string } | { url: string };

/**
 * Imports through the SPA's import page and returns the preview the panel
 * answered with. The preview stays open on the page for assertions.
 */
export async function importPreview(page: Page, source: ImportSource): Promise<EggImportPreview> {
  await page.goto(routes.eggImport);
  const ui = eggImport(page);
  const answered = page.waitForResponse(IMPORT_POST);
  if ("file" in source) {
    await ui.chooseFile(source.file);
  } else if ("paste" in source) {
    await ui.paste(source.paste);
  } else {
    await ui.url(source.url);
  }
  const response = await answered;
  expect(response.status(), "import status").toBe(201);
  const preview = (await response.json()) as EggImportPreview;
  await expect(ui.preview, "the preview is shown").toBeVisible();
  return preview;
}

/**
 * Confirms the open preview (unchanged, or after "Edit before saving") and
 * returns the saved egg with the request body the SPA sent.
 */
export async function confirmPreviewWithRequest(
  page: Page,
): Promise<{ egg: EggRecord; sent: { definition: EggDefinition | null } }> {
  const ui = eggImport(page);
  const answered = page.waitForResponse(CONFIRM_POST);
  await ui.confirm.click();
  const response = await answered;
  expect([200, 201], "confirm status").toContain(response.status());
  return {
    egg: (await response.json()) as EggRecord,
    sent: response.request().postDataJSON() as { definition: EggDefinition | null },
  };
}

export async function confirmPreview(page: Page): Promise<EggRecord> {
  return (await confirmPreviewWithRequest(page)).egg;
}

export async function apiJSON<T>(page: Page, path: string): Promise<T> {
  const res = await page.request.get(path);
  expect(res.status(), `GET ${path}`).toBe(200);
  return (await res.json()) as T;
}

export const adminServer = (page: Page, id: string) =>
  apiJSON<AdminServer>(page, `/api/application/servers/${id}`);

/** Polls the admin view until `done(server)` holds. */
export async function waitForAdminServer(
  page: Page,
  id: string,
  what: string,
  done: (s: AdminServer) => boolean,
  timeoutMs: number,
): Promise<AdminServer> {
  let last: AdminServer | undefined;
  await expect
    .poll(
      async () => {
        last = await adminServer(page, id);
        return done(last);
      },
      { message: `server ${id}: ${what}`, timeout: timeoutMs, intervals: [500, 1000, 2000] },
    )
    .toBe(true);
  return last as AdminServer;
}

const FINAL_INSTALL = new Set(["succeeded", "failed", "skipped"]);

/**
 * Waits for provisioning and the current install attempt to finish and
 * returns the final view. A provisioning failure ends the wait at once.
 */
export function waitForInstallDone(page: Page, id: string, timeoutMs: number) {
  return waitForAdminServer(
    page,
    id,
    "install finished",
    (s) =>
      s.server.provisioning === "failed" ||
      (s.server.provisioning === "ready" && FINAL_INSTALL.has(s.install.state)),
    timeoutMs,
  );
}

export async function waitForRuntime(
  page: Page,
  id: string,
  state: string,
  timeoutMs: number,
): Promise<void> {
  await expect
    .poll(
      async () => {
        const res = await page.request.get(`/api/client/servers/${id}`);
        return res.ok()
          ? ((await res.json()) as { runtime_state: string }).runtime_state
          : `http ${res.status()}`;
      },
      { message: `server ${id} runtime_state`, timeout: timeoutMs, intervals: [500, 1000, 2000] },
    )
    .toBe(state);
}

export interface ServerCreate {
  name: string;
  node_id: string;
  egg_id: string;
  /** Defaults to the caller (SPEC-0003 AC-46 gives the normal user a server). */
  owner_id?: string;
  limits: {
    memory_mib: number;
    cpu_percent: number;
    disk_mib: number;
    /** SPEC-0004 D40; needs admin.servers.unlimited. */
    unlimited?: { disk: boolean; cpu: boolean };
  };
  container_port?: number;
  image_label?: string;
  variables?: Array<{ env_name: string; value: string }>;
}

/** Creates a server through the API (the egg flow creates its first one through the UI). */
export async function createServer(session: Session, panelURL: string, body: ServerCreate) {
  const res = await session.page.request.post("/api/application/servers", {
    headers: { Origin: panelURL },
    data: { egg: "egg_id", ...body },
  });
  if (res.status() !== 201) {
    const code = ((await res.json().catch(() => ({}))) as { code?: string }).code;
    expect(res.status(), `create ${body.name} (${code ?? "no code"})`).toBe(201);
  }
  return (await res.json()) as { id: string };
}

export async function power(
  page: Page,
  panelURL: string,
  id: string,
  action: "start" | "stop",
): Promise<{ status: number; code?: string }> {
  const res = await page.request.post(`/api/client/servers/${id}/power`, {
    headers: { Origin: panelURL },
    data: { action },
  });
  const body =
    res.status() === 202 ? {} : ((await res.json().catch(() => ({}))) as { code?: string });
  return { status: res.status(), code: body.code };
}

/** True if `line` holds `name=<value>` with the value replaced by the daemon's marker. */
export const redactedLine = (tail: readonly string[], name: string) =>
  tail.some((line) => line.trim() === `${name}=[redacted]`);
