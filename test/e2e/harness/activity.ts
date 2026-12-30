// SPEC-0008 E2E helpers (TASK-0075, `task e2e:activity`): the suite switch,
// the settings store, the activity reading APIs, read-only database queries
// for the D39 scan of the outbox rows, and the planted-value scan.

import { spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import { POSTGRES_PASSWORD_ENV } from "./docker.ts";
import { ok } from "./network.ts";
import { type Secret, secretForms } from "./redact.ts";
import { COMPOSE_FILE, LOGS_DIR, REPO_ROOT, type RunState, registerSecret } from "./run-state.ts";

export const ACTIVITY_ENV = "HALVO_E2E_ACTIVITY";

/** `task e2e:activity` sets HALVO_E2E_ACTIVITY=1. */
export const activityFromEnv = (env: NodeJS.ProcessEnv = process.env) => env[ACTIVITY_ENV] === "1";

/** Secret kinds the SPEC-0008 flows register (artifacts.spec.ts requires them). */
export const ACTIVITY_SECRET_KINDS = [
  "smtp-password",
  "mail-setup-token",
  "setup-password",
  "mail-reset-token",
  "reset-password",
  "webhook-secret",
  "webhook-secret-failing",
] as const;

/** D39: the values activity-flow.spec.ts plants in the console (run-state registerPlanted). */
export const PLANTED_LABELS = ["planted-password", "planted-token", "planted-token-url"] as const;

export type SettingsValues = components["schemas"]["SettingsUpdate"]["values"];
export type Setting = components["schemas"]["Setting"];
export type ActivityEvent = components["schemas"]["ActivityEvent"];
export type ServerActivityEvent = components["schemas"]["ServerActivityEvent"];
export type Webhook = components["schemas"]["Webhook"];
export type WebhookCreated = components["schemas"]["WebhookCreated"];
export type WebhookDelivery = components["schemas"]["WebhookDelivery"];
export type WebhookTestResult = components["schemas"]["WebhookTestResult"];
export type MailTestResult = components["schemas"]["MailTestResult"];

export const SETTINGS = "/api/application/settings";

export async function getSettings(page: Page, panelURL: string): Promise<Setting[]> {
  return (await ok<{ data: Setting[] }>(page, panelURL, "GET", SETTINGS, 200)).data;
}

export async function patchSettings(
  page: Page,
  panelURL: string,
  values: SettingsValues,
): Promise<Setting[]> {
  return (await ok<{ data: Setting[] }>(page, panelURL, "PATCH", SETTINGS, 200, { values })).data;
}

export function setting(list: readonly Setting[], key: Setting["key"]): Setting {
  const found = list.find((s) => s.key === key);
  if (found === undefined) throw new Error(`no setting ${key} in the response`);
  return found;
}

/** Every page of a cursor-paginated list (`{data, next_cursor}`), capped at `maxPages`. */
export async function allPages<T>(
  page: Page,
  panelURL: string,
  path: string,
  maxPages = 20,
): Promise<{ items: T[]; texts: string[] }> {
  const items: T[] = [];
  const texts: string[] = [];
  let cursor: string | null = null;
  for (let i = 0; i < maxPages; i++) {
    const sep = path.includes("?") ? "&" : "?";
    const url: string =
      cursor === null ? path : `${path}${sep}cursor=${encodeURIComponent(cursor)}`;
    const body: { data: T[]; next_cursor: string | null } = await ok(
      page,
      panelURL,
      "GET",
      url,
      200,
    );
    items.push(...body.data);
    texts.push(JSON.stringify(body));
    cursor = body.next_cursor;
    if (cursor === null) return { items, texts };
  }
  throw new Error(`${path}: more than ${maxPages} pages`);
}

export const serverActivityPath = (serverId: string, event?: string) =>
  `/api/client/servers/${serverId}/activity?limit=100${
    event === undefined ? "" : `&event=${encodeURIComponent(event)}`
  }`;

export const adminActivityPath = (query: Record<string, string> = {}) =>
  `/api/application/activity?${new URLSearchParams({ limit: "100", ...query }).toString()}`;

export const ACCOUNT_ACTIVITY = "/api/client/account/activity?limit=100";

/** `file_count` summed over SFTP aggregate events (D10). */
export function fileCountSum(
  events: ReadonlyArray<{ properties: Record<string, unknown> }>,
): number {
  return events.reduce((n, e) => n + Number(e.properties.file_count ?? 0), 0);
}

/** The labels of the planted values found in `text`, in any of their encoded forms. */
export function plantedIn(text: string, planted: readonly Secret[]): string[] {
  return planted
    .filter((p) => secretForms(p.value).some((form) => text.includes(form)))
    .map((p) => p.label);
}

/**
 * The D39 scan's database part: every row of the outbox and event tables as
 * JSON text. Read-only `SELECT`s through `psql` inside the run's PostgreSQL
 * container (local socket, no password in argv); the rows stay in memory and
 * are never written to an artifact (they hold mail recipients and webhook
 * payloads), only psql's stderr goes to logs/psql.log.
 */
export const SCANNED_TABLES = [
  "mail.outbox",
  "mail.auth_payloads",
  "webhooks.deliveries",
  "activity.events",
  "activity.event_subjects",
] as const;

export function tableRowsQuery(table: (typeof SCANNED_TABLES)[number]): string {
  return `SELECT row_to_json(t)::text FROM ${table} t`;
}

export function psqlArgv(project: string, sql: string): string[] {
  return [
    "compose",
    "--project-name",
    project,
    "--file",
    COMPOSE_FILE,
    "exec",
    "-T",
    "postgres",
    "psql",
    "--username",
    "halvo",
    "--dbname",
    "halvo",
    "--no-psqlrc",
    "--tuples-only",
    "--no-align",
    "--set",
    "ON_ERROR_STOP=1",
    "--command",
    sql,
  ];
}

export function queryRows(state: Pick<RunState, "composeProject">, sql: string): Promise<string[]> {
  mkdirSync(LOGS_DIR, { recursive: true });
  const fd = openSync(join(LOGS_DIR, "psql.log"), "a", 0o600);
  return new Promise((resolve, reject) => {
    const child = spawn("docker", psqlArgv(state.composeProject, sql), {
      cwd: REPO_ROOT,
      // compose requires the variable to be set for exec; the value is irrelevant.
      env: { ...process.env, [POSTGRES_PASSWORD_ENV]: "query-placeholder" },
      stdio: ["ignore", "pipe", fd],
      shell: false,
    });
    let out = "";
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk: string) => {
      out += chunk;
    });
    const timer = setTimeout(() => child.kill("SIGKILL"), 60_000);
    child.on("error", (err) => {
      clearTimeout(timer);
      reject(err);
    });
    // "close", not "exit": see capture in proc.ts.
    child.on("close", (code) => {
      clearTimeout(timer);
      closeSync(fd);
      if (code === 0) resolve(out.split("\n").filter((l) => l !== ""));
      else reject(new Error(`psql failed (exit ${code}); see artifacts/logs/psql.log`));
    });
  });
}

/**
 * Node's global WebSocket is undici's: its init object takes `headers`
 * (non-standard, so not in the DOM-shaped type of @types/node).
 */
type NodeWebSocket = new (url: string, init: { headers: Record<string, string> }) => WebSocket;

/**
 * D39 (AC-23): sends `lines` to the server's console from the test runner's
 * own process, not from the browser, and resolves once the console echoed
 * `doneEcho` (`echo: <line>`). Playwright's HAR records a page's WebSocket
 * frames, so a browser socket would put the planted values into an
 * artifact; this socket is never recorded and its output is dropped. The
 * console token comes from the session (`page.request`) and is registered
 * as a secret; the daemon requires the panel origin (SPEC-0001 D17).
 */
export async function sendConsoleLines(
  page: Page,
  panelURL: string,
  serverId: string,
  lines: readonly string[],
  doneEcho: string,
  timeoutMs = 30_000,
): Promise<void> {
  const res = await page.request.post(`/api/client/servers/${serverId}/console-token`, {
    headers: { Origin: panelURL },
  });
  if (!res.ok()) throw new Error(`console-token: HTTP ${res.status()}`);
  const { token, socket_url: socketURL } = (await res.json()) as {
    token: string;
    socket_url: string;
  };
  registerSecret("console-token", token);
  await new Promise<void>((resolve, reject) => {
    const ws = new (WebSocket as unknown as NodeWebSocket)(socketURL, {
      headers: { Origin: panelURL },
    });
    const guard = setTimeout(() => {
      ws.close();
      reject(new Error(`no ${JSON.stringify(doneEcho)} echo within ${timeoutMs} ms`));
    }, timeoutMs);
    const fail = (why: string) => {
      clearTimeout(guard);
      ws.close();
      reject(new Error(why));
    };
    ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
    ws.onerror = () => fail("console socket error");
    ws.onmessage = (e) => {
      const msg = JSON.parse(String(e.data)) as { type: string; lines?: string[]; code?: string };
      if (msg.type === "auth_ok") {
        for (const line of lines) ws.send(JSON.stringify({ type: "command", line }));
      } else if (msg.type === "error") {
        fail(`console error ${msg.code ?? "unknown"}`);
      } else if (
        msg.type === "output" &&
        (msg.lines ?? []).some((l) => l.replace(/\r?\n$/, "") === `echo: ${doneEcho}`)
      ) {
        clearTimeout(guard);
        ws.close();
        resolve();
      }
    };
  });
}

/** An open console socket of the test runner and when the daemon ended it. */
export interface HeldConsole {
  /** Resolves once `auth_ok` arrived. */
  ready: Promise<void>;
  /** Resolves with Date.now() when the socket closed, plus the last error code seen. */
  closed: Promise<{ at: number; code: number; errorCode: string | null }>;
  stop(): void;
}

/**
 * S-03 (SPEC-0008 D16, TASK-0075 review M2): holds a console socket open
 * from the test runner's process (Origin = panel origin), so a revocation
 * by the daemon can be timed. Output is dropped; the console token is
 * registered as a secret.
 */
export async function holdConsole(
  page: Page,
  panelURL: string,
  serverId: string,
): Promise<HeldConsole> {
  const res = await page.request.post(`/api/client/servers/${serverId}/console-token`, {
    headers: { Origin: panelURL },
  });
  if (!res.ok()) throw new Error(`console-token: HTTP ${res.status()}`);
  const { token, socket_url: socketURL } = (await res.json()) as {
    token: string;
    socket_url: string;
  };
  return holdConsoleToken({ token, socket_url: socketURL }, panelURL);
}

/**
 * Holds a console socket of the runner's process with a console token the
 * caller obtained (SPEC-0009 D41, TASK-0089: also one issued on an API-key
 * request); the token is registered as a secret first.
 */
export function holdConsoleToken(
  grant: { token: string; socket_url: string },
  panelURL: string,
): HeldConsole {
  const { token, socket_url: socketURL } = grant;
  registerSecret("console-token", token);
  const ws = new (WebSocket as unknown as NodeWebSocket)(socketURL, {
    headers: { Origin: panelURL },
  });
  let errorCode: string | null = null;
  let authed: () => void = () => undefined;
  const ready = new Promise<void>((resolve) => {
    authed = resolve;
  });
  const closed = new Promise<{ at: number; code: number; errorCode: string | null }>((resolve) => {
    ws.onclose = (e) => resolve({ at: Date.now(), code: e.code, errorCode });
  });
  ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
  ws.onmessage = (e) => {
    const msg = JSON.parse(String(e.data)) as { type: string; code?: string };
    if (msg.type === "auth_ok") authed();
    else if (msg.type === "error") errorCode = msg.code ?? null;
  };
  return {
    ready: Promise.race([
      ready,
      closed.then((c) => {
        throw new Error(`the console closed before auth_ok (${c.code}, ${c.errorCode ?? "-"})`);
      }),
    ]),
    closed,
    stop: () => ws.close(),
  };
}
