// SPEC-0010 suite switch, accounts and the panel log directory (TASK-0096,
// `task e2e:admin`). Kept apart from harness/admin.ts so the Playwright
// config and the global setup import no request helpers.

import { join } from "node:path";
import type { Account } from "./run-state.ts";

export const ADMIN_SUITE_ENV = "HALVO_E2E_ADMIN";

/** `task e2e:admin` sets HALVO_E2E_ADMIN=1. */
export const adminSuiteFromEnv = (env: NodeJS.ProcessEnv = process.env) =>
  env[ADMIN_SUITE_ENV] === "1";

/**
 * The accounts of the SPEC-0010 flows (created by the global setup when
 * HALVO_E2E_ADMIN=1, passwords registered as `admin-<name>-password`):
 * `delegate` is a plain user that receives node-restricted roles and loses
 * them again; `root2` is a second root admin whose flag the run's root
 * admin revokes. Neither is the run's `e2e-admin`, so their sessions are
 * `nonPrivileged` (harness/access.ts) and scanned.
 */
export const ADMIN_ACCOUNTS = ["delegate", "root2"] as const;
export type AdminAccountName = (typeof ADMIN_ACCOUNTS)[number];
export const ADMIN_ROOT_ACCOUNTS: readonly AdminAccountName[] = ["root2"];

export const adminAccount = (name: AdminAccountName): Account => ({
  username: `e2e-admin-${name}`,
  email: `e2e-admin-${name}@example.test`,
});

/** The run secret label of an admin-suite account's password. */
export const adminPasswordLabel = (name: AdminAccountName) => `admin-${name}-password`;

/**
 * SPEC-0010 D50: the panel's `HALVO_LOG_DIR` in the run directory. It does
 * not exist before `halvo serve` starts, so serve creates it 0700 (an
 * existing directory is never changed, TASK-0093).
 */
export const panelLogDir = (runDir: string) => join(runDir, "panel-logs");

/** Where the artifact scan keeps its copy of the panel log files (under artifacts/logs). */
export const PANEL_LOG_COPY = "panel-logs";
