// SPEC-0010 E2E helpers (TASK-0096, `task e2e:admin`): roles and role
// assignment through the frozen contract, the `/health` probe as a
// monitoring system sends it, the `halvo health` CLI against the run's
// database and the panel log directory of the run (D50).
//
// The health token is registered as a secret the moment it is printed or
// returned, so traces, HAR files and the test log are redacted and the
// artifact scan finds any copy that is left (TASK-0096 negative case 1).

import { spawn } from "node:child_process";
import { closeSync, cpSync, existsSync, mkdirSync, openSync, readdirSync } from "node:fs";
import { request } from "node:http";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import { PANEL_LOG_COPY } from "./admin-accounts.ts";
import { ok } from "./network.ts";
import { capture } from "./proc.ts";
import { BIN_DIR, LOGS_DIR, readState, registerSecret, secretValue } from "./run-state.ts";

export {
  ADMIN_ACCOUNTS,
  ADMIN_ROOT_ACCOUNTS,
  ADMIN_SUITE_ENV,
  type AdminAccountName,
  adminAccount,
  adminPasswordLabel,
  adminSuiteFromEnv,
  panelLogDir,
} from "./admin-accounts.ts";

export type Role = components["schemas"]["Role"];
export type RoleCreate = components["schemas"]["RoleCreate"];
export type RoleList = components["schemas"]["RoleList"];
export type AdminUser = components["schemas"]["AdminUser"];
export type AdminServerList = components["schemas"]["AdminServerList"];
export type NodeList = components["schemas"]["NodeList"];
export type HealthReport = components["schemas"]["HealthReport"];
export type HealthProbe = components["schemas"]["HealthProbe"];
export type HealthTokenCreated = components["schemas"]["HealthTokenCreated"];
export type PanelLogDayList = components["schemas"]["PanelLogDayList"];
export type PanelLogPage = components["schemas"]["PanelLogPage"];

/**
 * Secret kinds the SPEC-0010 flows register (artifacts.spec.ts requires
 * them in every admin run once no admin step is pending): the health tokens
 * of the CLI and of the API rotation, and the value of a secret setting.
 */
export const ADMIN_SECRET_KINDS = ["health-token", "secret-setting"] as const;

export const ROLES = "/api/application/roles";
export const HEALTH_TOKEN_HEADER = "X-Halvo-Health-Token";

/** The health token's form (HealthTokenCreated: 32 bytes, base64url without padding). */
export const HEALTH_TOKEN_FORM = /^[A-Za-z0-9_-]{43}$/;

// --- roles (TASK-0091) and role assignment (TASK-0092) ------------------------

/** POST /api/application/roles, 201. */
export function createRole(page: Page, panelURL: string, body: RoleCreate): Promise<Role> {
  return ok<Role>(page, panelURL, "POST", ROLES, 201, body);
}

/** PATCH /api/application/users/{id} with role_ids (replaces the set), 200. */
export function setUserRoles(
  page: Page,
  panelURL: string,
  userId: string,
  roleIds: string[],
): Promise<AdminUser> {
  return ok<AdminUser>(page, panelURL, "PATCH", `/api/application/users/${userId}`, 200, {
    role_ids: roleIds,
  });
}

// --- the halvo CLI against the run's database (D15, D35, D50) -----------------

/** The environment of a `halvo` CLI call: the run's database and public URL, nothing else secret. */
function cliEnv(): NodeJS.ProcessEnv {
  return {
    ...process.env,
    HALVO_DATABASE_URL: secretValue("database-url"),
    HALVO_PUBLIC_URL: readState().panelURL,
  };
}

/**
 * `halvo health token rotate --dev`: prints the token once on stdout; it is
 * registered before anything else sees it (stdout is never logged).
 */
export async function rotateHealthTokenByCli(): Promise<string> {
  const out = await capture(join(BIN_DIR, "halvo"), ["health", "token", "rotate", "--dev"], {
    env: cliEnv(),
    log: "halvo-health-token.log",
    timeoutMs: 60_000,
  });
  const token = out.trim();
  if (HEALTH_TOKEN_FORM.test(token)) registerSecret("health-token", token);
  expect(HEALTH_TOKEN_FORM.test(token), "the CLI prints one token of 43 base64url characters").toBe(
    true,
  );
  expect(out.split("\n").filter((l) => l !== "").length, "the token is the only output").toBe(1);
  return token;
}

/** `halvo health --dev`: its exit code (0 ok, 1 warning, 2 failed or stale; D15). Output goes to the log. */
export function halvoHealthExit(): Promise<number> {
  mkdirSync(LOGS_DIR, { recursive: true });
  const fd = openSync(join(LOGS_DIR, "halvo-health.log"), "a", 0o600);
  return new Promise((resolve, reject) => {
    const child = spawn(join(BIN_DIR, "halvo"), ["health", "--dev"], {
      env: cliEnv(),
      stdio: ["ignore", fd, fd],
      shell: false,
    });
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      reject(new Error("halvo health timed out"));
    }, 60_000);
    child.on("error", (err) => {
      clearTimeout(timer);
      closeSync(fd);
      reject(err);
    });
    child.on("exit", (code, signal) => {
      clearTimeout(timer);
      closeSync(fd);
      if (code === null) reject(new Error(`halvo health ended by ${signal}`));
      else resolve(code);
    });
  });
}

// --- the /health probe (D11, D35, D52) ----------------------------------------

export interface ProbeResult {
  status: number;
  /** The parsed JSON body (a HealthProbe on 200/503, a problem otherwise). */
  body: Record<string, unknown> | null;
}

/**
 * GET /health from the runner's process, as a monitoring system sends it: no
 * cookie, no Origin. `token` is one header value, several header lines (an
 * array: node:http writes each as its own line, D52) or none.
 */
export function probeHealth(
  token: string | string[] | undefined,
  path = "/health",
): Promise<ProbeResult> {
  const url = new URL(path, readState().panelURL);
  const headers: Record<string, string | string[]> = { Accept: "application/json" };
  if (token !== undefined) headers[HEALTH_TOKEN_HEADER] = token;
  return new Promise((resolve, reject) => {
    const req = request(url, { method: "GET", headers, timeout: 30_000 }, (res) => {
      const chunks: Buffer[] = [];
      res.on("data", (c: Buffer) => chunks.push(c));
      res.on("end", () => {
        const text = Buffer.concat(chunks).toString("utf8");
        let body: Record<string, unknown> | null = null;
        try {
          body = text === "" ? null : (JSON.parse(text) as Record<string, unknown>);
        } catch {
          body = null;
        }
        resolve({ status: res.statusCode ?? 0, body });
      });
    });
    req.on("timeout", () => req.destroy(new Error("GET /health timed out")));
    req.on("error", reject);
    req.end();
  });
}

/**
 * What the probe must answer for a stored report (D11): 200 `{status: ok}`
 * when nothing failed and the results are fresh, otherwise 503 with
 * `stale` or `failing` and exactly the IDs of the failed checks.
 */
export function expectedProbe(report: HealthReport): { status: number; body: HealthProbe } {
  const failed = report.checks
    .filter((c) => c.status === "failed")
    .map((c) => c.id)
    .sort();
  if (report.stale) return { status: 503, body: { status: "stale", failed } };
  if (failed.length > 0) return { status: 503, body: { status: "failing", failed } };
  return { status: 200, body: { status: "ok" } };
}

/** The probe body in a comparable form (failed IDs sorted, an empty list as absent). */
export function normalizedProbe(body: Record<string, unknown> | null): HealthProbe {
  const b = (body ?? {}) as HealthProbe;
  const failed = [...(b.failed ?? [])].sort();
  return failed.length > 0 || b.status !== "ok"
    ? { status: b.status, failed }
    : { status: b.status };
}

// --- panel logs (D12, D34, D50) -------------------------------------------------

/** Today's log day as the panel names its files (UTC). */
export const todayUTC = () => new Date().toISOString().slice(0, 10);

/**
 * Copies the panel's log files into artifacts/logs/panel-logs so the
 * artifact scan reads them unredacted (the run directory is deleted at the
 * end). Returns the number of files copied; a missing directory is 0.
 */
export function copyPanelLogs(logDir: string): number {
  if (!existsSync(logDir)) return 0;
  const target = join(LOGS_DIR, PANEL_LOG_COPY);
  mkdirSync(target, { recursive: true });
  const files = readdirSync(logDir).filter((f) =>
    /^panel-\d{4}-\d{2}-\d{2}\.jsonl(\.\d)?$/.test(f),
  );
  for (const f of files) cpSync(join(logDir, f), join(target, f));
  return files.length;
}
