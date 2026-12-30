// TASK-0609: what the parity-v1-*.spec.ts files share. Every file
// creates its own servers in `beforeAll` and deletes them in `afterAll`, so
// each runs alone and beside the others, and one failing test does not stop
// the tests after it (Playwright starts a new worker, which runs `beforeAll`
// again; names carry a nonce for that).

import { randomBytes } from "node:crypto";
import type { components } from "../../../../web/api-client/src/schema.ts";
import { existsOnNode, serverDataDir } from "../../harness/coreops.ts";
import {
  confirmPreview,
  createServer,
  type EggRecord,
  importPreview,
  readEggFixture,
  type ServerCreate,
  waitForInstallDone,
  waitForRuntime,
} from "../../harness/eggs.ts";
import { expect, login, type Session, type SessionOptions } from "../../harness/fixtures.ts";
import { call, deleteServer, ok, powerCommand, userId } from "../../harness/network.ts";
import { eggIdByName } from "../../harness/resources.ts";
import { type Account, readState, registerSecret } from "../../harness/run-state.ts";

export type Schemas = components["schemas"];
export type OpenSession = (name: string, options: SessionOptions) => Promise<Session>;

export const NATIVE_EGG_NAME = "Halvo test server";
export const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
export const nonce = () => randomBytes(4).toString("hex");
export const url = () => readState().panelURL;

export function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("no node in the run state: the M1 flow did not enroll one");
  return id;
}

export async function adminSession(openSession: OpenSession, name: string): Promise<Session> {
  const session = await openSession(name, { access: "privileged" });
  await login(session, readState().admin, "admin-password");
  return session;
}

export async function ownerSession(openSession: OpenSession, name: string): Promise<Session> {
  const session = await openSession(name, { access: "nonPrivileged" });
  await login(session, readState().owner, "owner-password");
  return session;
}

export async function subuserSession(openSession: OpenSession, name: string): Promise<Session> {
  const session = await openSession(name, { access: "nonPrivileged" });
  await login(session, readState().subuser, "subuser-password");
  return session;
}

export type OwnedServerOptions = Partial<ServerCreate> & {
  backup_limit?: number;
  start_on_completion?: boolean;
  file_denylist?: string[];
};

/** A server of `owner` (the run's owner by default); does not wait for its install. */
export async function createOwned(
  admin: Session,
  name: string,
  options: OwnedServerOptions = {},
  owner: Account = readState().owner,
): Promise<string> {
  const { id } = await createServer(admin, url(), {
    name: `${name}-${nonce()}`,
    node_id: nodeId(),
    egg_id: options.egg_id ?? (await eggIdByName(admin.page, NATIVE_EGG_NAME)),
    owner_id: await userId(admin.page, url(), owner.email),
    limits: LIMITS,
    ...options,
  });
  return id;
}

/** createOwned, and the server is ready (its install ended well or was skipped). */
export async function readyServer(
  admin: Session,
  name: string,
  options: OwnedServerOptions = {},
): Promise<string> {
  const id = await createOwned(admin, name, options);
  const done = await waitForInstallDone(admin.page, id, 120_000);
  expect(done.server.provisioning, `${name} is provisioned`).toBe("ready");
  return id;
}

export async function startServer(session: Session, id: string): Promise<void> {
  await powerCommand(session.page, url(), id, "start");
  await waitForRuntime(session.page, id, "running", 120_000);
}

/** An egg derived from the native test-server egg, saved under its own name. */
export async function importTestEgg(
  admin: Session,
  name: string,
  change: Record<string, unknown>,
): Promise<EggRecord> {
  const egg = JSON.parse(readEggFixture("halvo-test-server.egg.json")) as Record<string, unknown>;
  const preview = await importPreview(admin.page, {
    paste: JSON.stringify({ ...egg, name: `${name} ${nonce()}`, ...change }, null, 2),
  });
  expect(preview.error_count, JSON.stringify(preview.issues)).toBe(0);
  return await confirmPreview(admin.page);
}

/** Deletes what a spec made: first the servers, then the eggs they used. */
export async function cleanUp(
  admin: Session,
  made: { servers?: readonly string[]; eggs?: readonly string[] },
): Promise<void> {
  for (const id of made.servers ?? []) {
    await deleteServer(admin.page, url(), id, id);
  }
  for (const id of made.eggs ?? []) {
    await ok(admin.page, url(), "DELETE", `/api/application/eggs/${id}`, 204);
  }
}

export interface ConsoleLog {
  status: number;
  code?: string;
  lines: string[];
}

export async function consoleLogToken(session: Session, id: string) {
  const token = await ok<Schemas["ConsoleLogToken"]>(
    session.page,
    url(),
    "POST",
    `/api/client/servers/${id}/console-log-token`,
    200,
  );
  registerSecret("console-token", token.token);
  return token;
}

/** GET console/log on the daemon with `token`, from the runner's process. */
export async function readConsoleLog(
  logURL: string,
  token: string,
  tail?: number,
): Promise<ConsoleLog> {
  const target = new URL(logURL);
  if (tail !== undefined) target.searchParams.set("tail", String(tail));
  const res = await fetch(target, {
    headers: { Authorization: `Bearer ${token}` },
    signal: AbortSignal.timeout(30_000),
  });
  const body = (await res.json().catch(() => ({}))) as {
    lines?: string[];
    code?: string;
  };
  return { status: res.status, code: body.code, lines: body.lines ?? [] };
}

/** The last 100 console lines of a server, as the daemon keeps them. */
export async function consoleLines(session: Session, id: string): Promise<string[]> {
  const { log_url, token } = await consoleLogToken(session, id);
  const log = await readConsoleLog(log_url, token);
  expect(log.status, `console log (${log.code ?? "no code"})`).toBe(200);
  return log.lines.map((line) => line.replace(/\r?\n$/, ""));
}

/** Invites the run's subuser with exactly `permissions`; returns the membership. */
export async function inviteSubuser(
  owner: Session,
  id: string,
  permissions: string[],
): Promise<Schemas["Subuser"]> {
  return await ok<Schemas["Subuser"]>(
    owner.page,
    url(),
    "POST",
    `/api/client/servers/${id}/subusers`,
    201,
    { email: readState().subuser.email, permissions },
  );
}

/** Whether `path` of the server's files lies on the node's disk. */
export const onNodeDisk = (id: string, path: string): Promise<boolean> =>
  existsOnNode(readState(), `${serverDataDir(readState(), id)}/data/${path}`);

/** Status and problem code of a call that may be refused. */
export async function answer(
  session: Session,
  method: "GET" | "POST" | "PATCH" | "DELETE",
  path: string,
  data?: unknown,
): Promise<{ status: number; code?: string }> {
  const { problem } = await call(session.page, url(), method, path, data);
  return { status: problem.status, code: problem.code };
}

/**
 * Records the CSP violations of every page `session` loads from now on;
 * returns those that are not xterm.js's own: the strict policy blocks its
 * <style> elements by design, and the app's style sheets replace them.
 */
export async function watchCsp(session: Session): Promise<() => Promise<string[]>> {
  const found: string[] = [];
  await session.context.exposeFunction("__parityCspViolation", (violation: string) => {
    found.push(violation);
  });
  await session.context.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (event) => {
      const xterm =
        event.effectiveDirective === "style-src-elem" &&
        event.blockedURI === "inline" &&
        (event.sample === "" ||
          /^\.xterm(-dom-renderer-owner-| \.xterm-scrollable-element)/.test(event.sample));
      if (xterm) return;
      (window as unknown as { __parityCspViolation: (v: string) => void }).__parityCspViolation(
        `${event.effectiveDirective} ${event.blockedURI} ${event.sample}`,
      );
    });
  });
  return async () => {
    // One round trip per page: what it reported before has arrived then.
    for (const page of session.context.pages()) await page.evaluate(() => undefined);
    return found;
  };
}
