// SPEC-0009 E2E helpers (TASK-0089, `task e2e:auth`): the suite switch, the
// accounts the global setup creates for it, API login, sudo, TOTP
// enrollment with harness-computed codes, API keys and held data-path
// streams for the D41 revocation flows.
//
// Every request goes through the frozen contract (web/api-client's schema
// types). Values the panel shows once are registered as secrets the moment
// they arrive: TOTP secrets, recovery codes (anchored, they are shorter than
// MIN_SECRET_LENGTH), API keys, SSH private keys and OAuth codes and states,
// so traces, HAR files and the test log are redacted and the artifact scan
// finds any copy that is left (TASK-0089 negative case 1).

import { expect, type Page } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import { loginRefusal } from "./access.ts";
import { createServer, waitForInstallDone } from "./eggs.ts";
import type { Session } from "./fixtures.ts";
import { call, type Problem, userId } from "./network.ts";
import { eggIdByName } from "./resources.ts";
import {
  type Account,
  readState,
  registerAnchoredSecret,
  registerSecret,
  secretValue,
} from "./run-state.ts";
import { parseOtpauth, TotpDevice } from "./totp.ts";

export {
  AUTH_ACCOUNTS,
  AUTH_ENV,
  AUTH_ROOT_ACCOUNTS,
  type AuthAccountName,
  authAccount,
  authFromEnv,
  authPasswordLabel,
} from "./auth-accounts.ts";

export type LoginResult = components["schemas"]["LoginResult"];
export type AuthState = components["schemas"]["AuthState"];
export type TotpSetup = components["schemas"]["TotpSetup"];
export type FactorEnrolled = components["schemas"]["FactorEnrolled"];
export type SetupCompleted = components["schemas"]["SetupCompleted"];
export type SudoResult = components["schemas"]["SudoResult"];
export type MfaStatus = components["schemas"]["MfaStatus"];
export type ApiKeyCreate = components["schemas"]["ApiKeyCreate"];
export type ApiKeyCreated = components["schemas"]["ApiKeyCreated"];
export type AccountSession = components["schemas"]["AccountSession"];
export type SessionsRevoked = components["schemas"]["SessionsRevoked"];
export type SshKey = components["schemas"]["SshKey"];
export type IdentityProvider = components["schemas"]["IdentityProvider"];
export type IdentityProviderCreate = components["schemas"]["IdentityProviderCreate"];
export type WebAuthnRegistrationOptions = components["schemas"]["WebAuthnRegistrationOptions"];
export type WebAuthnAssertionOptions = components["schemas"]["WebAuthnAssertionOptions"];
export type PasskeyRegistered = components["schemas"]["PasskeyRegistered"];
export type ConsoleToken = components["schemas"]["ConsoleToken"];
export type FilesTokenBody = components["schemas"]["FilesToken"];

/**
 * Secret kinds the SPEC-0009 flows register (artifacts.spec.ts requires
 * them in every auth run): the values TASK-0089's negative case 1 names,
 * plus the IdP's client secret and the SSH key.
 */
export const AUTH_SECRET_KINDS = [
  "totp-secret",
  "api-key",
  "ssh-private-key",
  "oauth-code",
  "oauth-state",
  "idp-client-secret",
] as const;

/** Secret kinds only pending steps register; required once none is pending. */
export const AUTH_PENDING_SECRET_KINDS = ["email-change-token"] as const;

/** Anchor of the recovery codes in every body that carries them (RecoveryCodes.codes). */
export const RECOVERY_CODES_ANCHOR = '"recovery_codes"';

// --- requests --------------------------------------------------------------

export type Method = "GET" | "POST" | "PATCH" | "DELETE" | "PUT";

/** A session request (`page.request`, the context's cookies, Origin = panel origin). */
export async function api<T>(
  page: Page,
  panelURL: string,
  method: Method,
  path: string,
  data?: unknown,
): Promise<{ status: number; body: T | null; problem: Problem }> {
  if (method === "PUT") {
    const res = await page.request.put(path, { headers: { Origin: panelURL }, data });
    const body = (await res.json().catch(() => null)) as T | null;
    const p = (body ?? {}) as { code?: string };
    return {
      status: res.status(),
      body: res.ok() ? body : null,
      problem: { status: res.status(), code: p.code },
    };
  }
  return call<T>(page, panelURL, method, path, data);
}

/** Like api(), but the status must be `want`. */
export async function apiOK<T>(
  page: Page,
  panelURL: string,
  method: Method,
  path: string,
  want: number,
  data?: unknown,
): Promise<T> {
  const r = await api<T>(page, panelURL, method, path, data);
  expect(r.status, `${method} ${path} (${r.problem.code ?? "no code"})`).toBe(want);
  return r.body as T;
}

/**
 * A request with an API key (`Authorization: Bearer`) from the runner's
 * process: no cookie, no Origin, as an integration would send it (D18).
 */
export async function bearer<T>(
  key: string,
  method: Method,
  path: string,
  data?: unknown,
  panelURL = readState().panelURL,
): Promise<{ status: number; body: T | null; code?: string }> {
  const res = await fetch(new URL(path, panelURL), {
    method,
    headers: {
      Authorization: `Bearer ${key}`,
      ...(data === undefined ? {} : { "Content-Type": "application/json" }),
    },
    body: data === undefined ? undefined : JSON.stringify(data),
    redirect: "manual",
    signal: AbortSignal.timeout(30_000),
  });
  const text = await res.text();
  let body: unknown = null;
  try {
    body = text === "" ? null : JSON.parse(text);
  } catch {
    body = null;
  }
  return {
    status: res.status,
    body: res.ok ? (body as T) : null,
    code: (body as { code?: string } | null)?.code,
  };
}

// --- login, state, sudo -----------------------------------------------------

/**
 * POST /api/client/auth/login with the password registered under
 * `passwordLabel`, outside the trace; the session cookie is registered.
 * Applies the AC-39 access rule of login().
 */
export async function apiLogin(
  session: Session,
  account: Account,
  passwordLabel: string,
): Promise<{ status: number; result: LoginResult | null; problem: Problem }> {
  const refusal = loginRefusal(
    session.name,
    session.access,
    account.username,
    readState().admin.username,
  );
  if (refusal !== null) throw new Error(refusal);
  const r = await session.untraced(() =>
    call<LoginResult>(session.page, readState().panelURL, "POST", "/api/client/auth/login", {
      identifier: account.username,
      password: secretValue(passwordLabel),
    }),
  );
  if (r.status === 200) await session.captureSessionCookie();
  return { status: r.status, result: r.body, problem: r.problem };
}

/** apiLogin that must answer 200 with `state`. */
export async function loginAs(
  session: Session,
  account: Account,
  passwordLabel: string,
  state: LoginResult["state"],
): Promise<LoginResult> {
  const r = await apiLogin(session, account, passwordLabel);
  expect(r.status, `login ${account.username} (${r.problem.code ?? "no code"})`).toBe(200);
  expect(r.result?.state, `login state of ${account.username}`).toBe(state);
  return r.result as LoginResult;
}

/** GET /api/client/auth/state: 200 with the state, or 401 with {state: none} (D63). */
export async function authState(page: Page): Promise<string> {
  const res = await page.request.get("/api/client/auth/state");
  const body = (await res.json().catch(() => ({}))) as { state?: string };
  if (res.status() === 401) {
    expect(body, "401 carries {state: none}, never a problem").toEqual({ state: "none" });
    return "none";
  }
  expect(res.status(), "GET /api/client/auth/state").toBe(200);
  return body.state ?? "missing";
}

export async function logout(session: Session): Promise<void> {
  await apiOK(session.page, readState().panelURL, "POST", "/api/client/auth/logout", 204);
  expect(await authState(session.page), "no session after logout").toBe("none");
}

/** POST /api/client/auth/sudo with the password (D9), outside the trace. */
export async function sudoPassword(session: Session, passwordLabel: string): Promise<SudoResult> {
  const r = await session.untraced(() =>
    call<SudoResult>(session.page, readState().panelURL, "POST", "/api/client/auth/sudo", {
      method: "password",
      password: secretValue(passwordLabel),
    }),
  );
  expect(r.status, `sudo by password (${r.problem.code ?? "no code"})`).toBe(200);
  await session.captureSessionCookie(); // the sudo entry rotates the session ID (D62)
  const until = Date.parse((r.body as SudoResult).sudo_until);
  expect(until - Date.now(), "a 15-minute sudo window (D9)").toBeGreaterThan(14 * 60_000);
  return r.body as SudoResult;
}

/** The session cookie's current value (it rotates at every state change, D1). */
export async function sessionCookie(session: Session): Promise<string> {
  const cookie = (await session.context.cookies()).find((c) => c.name === "__Host-halvo_session");
  if (cookie === undefined) throw new Error("no session cookie");
  return cookie.value;
}

// --- TOTP and recovery codes (D2, D3) ----------------------------------------

/**
 * Validates a TotpSetup body, registers its secret and returns the device
 * that computes the codes (D2: otpauth URI with the same secret, a PNG QR).
 */
export function totpDevice(setup: TotpSetup): TotpDevice {
  registerSecret("totp-secret", setup.secret);
  expect(setup.secret).toMatch(/^[A-Z2-7]{32}$/);
  expect(parseOtpauth(setup.otpauth_uri).secret, "the URI carries the shown secret").toBe(
    setup.secret,
  );
  const png = Buffer.from(setup.qr_png, "base64");
  expect(png.subarray(0, 8).toString("hex"), "D36: a PNG rendered by the panel").toBe(
    "89504e470d0a1a0a",
  );
  return new TotpDevice(setup.secret);
}

/** Registers recovery codes (shown once, D3) as anchored secrets; returns them. */
export function registerRecoveryCodes(
  owner: string,
  codes: components["schemas"]["RecoveryCodes"] | null,
): string[] {
  expect(codes, "recovery codes are shown once").not.toBeNull();
  const list = (codes as components["schemas"]["RecoveryCodes"]).codes;
  expect(list).toHaveLength(10);
  list.forEach((code, i) => {
    expect(code).toMatch(/^[a-z2-7]{5}-[a-z2-7]{5}$/);
    registerAnchoredSecret(`recovery-code-${owner}-${i + 1}`, code, RECOVERY_CODES_ANCHOR);
  });
  return list;
}

/**
 * TOTP enrollment on the account page's route (authenticated + sudo, D9):
 * setup → confirm with the current step → recovery codes once.
 */
export async function enrollTotp(
  session: Session,
  owner: string,
): Promise<{ device: TotpDevice; recovery: string[] }> {
  const url = readState().panelURL;
  const setup = await apiOK<TotpSetup>(
    session.page,
    url,
    "POST",
    "/api/client/account/mfa/totp/setup",
    200,
  );
  const device = totpDevice(setup);
  const enrolled = await apiOK<FactorEnrolled>(
    session.page,
    url,
    "POST",
    "/api/client/account/mfa/totp/confirm",
    200,
    { code: device.next().code },
  );
  return { device, recovery: registerRecoveryCodes(owner, enrolled.recovery_codes) };
}

/**
 * First-factor enrollment in `mfa_setup_required` (D38): setup → confirm;
 * the session rotates to authenticated and the recovery codes are shown.
 */
export async function setupFirstTotp(
  session: Session,
  owner: string,
): Promise<{ device: TotpDevice; completed: SetupCompleted }> {
  const url = readState().panelURL;
  const setup = await apiOK<TotpSetup>(
    session.page,
    url,
    "POST",
    "/api/client/auth/setup/totp",
    200,
  );
  const device = totpDevice(setup);
  const completed = await apiOK<SetupCompleted>(
    session.page,
    url,
    "POST",
    "/api/client/auth/setup/totp/confirm",
    200,
    { code: device.next().code },
  );
  expect(completed.state).toBe("authenticated");
  registerRecoveryCodes(owner, completed.recovery_codes);
  await session.captureSessionCookie();
  return { device, completed };
}

// --- API keys (D16, D41) ------------------------------------------------------

/** POST /api/client/account/api-keys (sudo); the key is registered at once. */
export async function createAccountKey(
  session: Session,
  body: ApiKeyCreate,
): Promise<ApiKeyCreated> {
  const created = await apiOK<ApiKeyCreated>(
    session.page,
    readState().panelURL,
    "POST",
    "/api/client/account/api-keys",
    201,
    body,
  );
  registerSecret("api-key", created.key);
  expect(created.key).toMatch(/^halvo_k_[a-z2-7]{32}_[a-z2-7]{7}$/);
  expect(created.id).toMatch(/^key_[0-9a-z]{26}$/);
  return created;
}

// --- held data-path streams (D41) ---------------------------------------------

/** A response body held open after its first chunk (not read further until drained). */
export interface HeldStream {
  /** Bytes received before the revocation (at least one chunk). */
  first: number;
  /**
   * Reads on until the server ends the stream (EOF or reset); resolves with
   * when that was seen and the total received. Call it after the revocation:
   * until then the unread body back-pressures the sender.
   */
  drain(): Promise<{ at: number; bytes: number }>;
  /** Reads one more chunk and fails if the stream already ended (liveness right before a revocation). */
  expectAlive(what: string): Promise<void>;
}

/**
 * Reads the first chunk of `response` (the stream must be active before the
 * revocation, as backups.ts expectRevokedStream), then holds it unread. A
 * complete body is no evidence of a revocation; the caller compares the
 * drained `bytes` with the full size.
 */
export async function holdStream(response: Response): Promise<HeldStream> {
  const reader = response.body?.getReader();
  if (reader === undefined) throw new Error("the response has no body stream");
  const firstChunk = await reader.read();
  expect(firstChunk.done, "the stream is active before the revocation").toBe(false);
  const first = firstChunk.value?.length ?? 0;
  let received = first;
  return {
    first,
    async expectAlive(what) {
      const next = await reader.read();
      expect(next.done, `${what} is still open right before the revocation`).toBe(false);
      received += next.value?.length ?? 0;
    },
    async drain() {
      let bytes = received;
      try {
        for (;;) {
          const next = await reader.read();
          if (next.done) break;
          bytes += next.value.length;
        }
      } catch {
        // A server-side reset ends the stream as well.
      }
      return { at: Date.now(), bytes };
    },
  };
}

/** Resolves with `p`, or fails after `ms` (a guard against a hang, not the asserted bound). */
export function within<T>(p: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: NodeJS.Timeout | undefined;
  return Promise.race([
    p,
    new Promise<T>((_, reject) => {
      timer = setTimeout(() => reject(new Error(`${what} did not happen within ${ms} ms`)), ms);
    }),
  ]).finally(() => clearTimeout(timer));
}

// --- servers -------------------------------------------------------------------

export const NATIVE_EGG_NAME = "Halvo test server";

/**
 * A server of `owner` on the run's node from the native test egg (imported
 * by the M1 flow), created by the admin session; resolves once installed.
 * `backupLimit` sets its backup quota.
 */
export async function ownedServer(
  admin: Session,
  owner: Account,
  name: string,
  opts: { backupLimit?: number } = {},
): Promise<string> {
  const state = readState();
  if (state.nodeId === undefined) throw new Error("M1 did not enroll the node");
  const body = {
    name,
    node_id: state.nodeId,
    egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
    owner_id: await userId(admin.page, state.panelURL, owner.email),
    limits: { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 },
    // The server's backup quota (0 by default, SPEC-0006), as backups-flow.spec.ts.
    ...(opts.backupLimit === undefined ? {} : { backup_limit: opts.backupLimit }),
  };
  const { id } = await createServer(admin, state.panelURL, body);
  await waitForInstallDone(admin.page, id, 120_000);
  return id;
}
