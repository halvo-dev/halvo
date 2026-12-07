// SPEC-0009 suite switch and accounts (TASK-0089, `task e2e:auth`). Kept
// apart from harness/auth.ts so the Playwright config and the global setup
// import no request helpers.

import type { Account } from "./run-state.ts";

export const AUTH_ENV = "HALVO_E2E_AUTH";

/** `task e2e:auth` sets HALVO_E2E_AUTH=1. */
export const authFromEnv = (env: NodeJS.ProcessEnv = process.env) => env[AUTH_ENV] === "1";

/**
 * The accounts of the SPEC-0009 flows, one per flow so a factor or a key of
 * one flow never reaches another (created by the global setup when
 * HALVO_E2E_AUTH=1, passwords registered as `auth-<name>-password`). `root`
 * and `root2` are root admins for the enforcement flow; every other one is
 * a plain user.
 */
export const AUTH_ACCOUNTS = [
  "totp",
  "totp-ui",
  "passkey",
  // TASK-0096 round 2: a passkey and a recovery code as UI sudo methods.
  "sudo-ui",
  "oidc",
  "sftp",
  "keys",
  "apikey",
  "delete",
  "email",
  "root",
  "root2",
] as const;
export type AuthAccountName = (typeof AUTH_ACCOUNTS)[number];
export const AUTH_ROOT_ACCOUNTS: readonly AuthAccountName[] = ["root", "root2"];

export const authAccount = (name: AuthAccountName): Account => ({
  username: `e2e-auth-${name}`,
  email: `e2e-auth-${name}@example.test`,
});

/** The run secret label of an auth account's password. */
export const authPasswordLabel = (name: AuthAccountName) => `auth-${name}-password`;
