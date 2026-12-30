// SPEC-0005 (TASK-0046): helpers of the core-operations flows: the port
// probe on the node, node and server allocations, subusers and a held
// console socket.
//
// Allocations on 127.0.0.2 are published by dockerd on the node's loopback
// (D11). In the sudo node mode that is the host's loopback, so the probe runs
// on the host as the runner; in the container mode it is the Docker VM's
// loopback, which the macOS host does not reach, so the probe runs in the
// node container (it shares the VM's host network, harness/node.ts). No
// shell either way: the probe is a Go program (tools/portprobe).

import { execFile } from "node:child_process";
import { expect, type Page } from "@playwright/test";
import { NODE_PORT_PROBE } from "./node.ts";
import { PORT_PROBE, type RunState } from "./run-state.ts";
import { consoleInput, consoleOutput, consoleReady, routes } from "./ui.ts";

export type Transport = "tcp" | "udp";

/** argv of one probe on the node of the run (pure, unit-tested). */
export function probeArgv(
  node: RunState["node"],
  transport: Transport,
  ip: string,
  port: number,
  timeoutMs: number,
): [string, string[]] {
  const args = ["-timeout", `${timeoutMs}ms`, "--", transport, `${ip}:${port}`];
  if (node.mode === "sudo") {
    return [PORT_PROBE, args];
  }
  if (node.container === undefined) {
    throw new Error("the container node mode has no container name");
  }
  return ["docker", ["exec", node.container, NODE_PORT_PROBE, ...args]];
}

/** Parses the probe's stdout: the answer line, or null (pure, unit-tested). */
export function parseProbe(stdout: string): string | null {
  const m = /^answer (.+)$/m.exec(stdout);
  return m?.[1] ?? null;
}

/**
 * One connection to `ip:port` the way a player's client makes it; the first
 * line the server answered, or null when nothing answered in time.
 */
export function probePort(
  state: RunState,
  transport: Transport,
  ip: string,
  port: number,
  timeoutMs = 2_000,
): Promise<string | null> {
  const [program, argv] = probeArgv(state.node, transport, ip, port, timeoutMs);
  return new Promise((resolve, reject) => {
    execFile(program, argv, { timeout: timeoutMs + 30_000 }, (err, stdout) => {
      if (err === null) {
        resolve(parseProbe(stdout));
        return;
      }
      // Exit 2: refused or no answer; anything else is a harness error.
      if ((err as { code?: unknown }).code === 2) {
        resolve(null);
        return;
      }
      reject(new Error(`port probe ${transport} ${ip}:${port} failed: ${err.message}`));
    });
  });
}

/** The banner of the test server's `listen <containerPort>` (test/images/halvo-test-server). */
export const listenBanner = (transport: Transport, containerPort: number) =>
  `halvo-test-server ${transport} ${containerPort}`;

/** Polls the probe until `ip:port` answers with the listen banner of `containerPort`. */
export async function expectBanner(
  state: RunState,
  ip: string,
  port: number,
  containerPort: number,
  timeoutMs = 30_000,
): Promise<void> {
  for (const transport of ["tcp", "udp"] as const) {
    await expect
      .poll(() => probePort(state, transport, ip, port), {
        message: `${transport} ${ip}:${port} answers with the banner of container port ${containerPort}`,
        timeout: timeoutMs,
        intervals: [250, 500, 1000],
      })
      .toBe(listenBanner(transport, containerPort));
  }
}

// --- panel API -----------------------------------------------------------

export interface Problem {
  status: number;
  code?: string;
  pointer?: string;
}

/** One API call without a status assertion, for bounded admission polling. */
export async function call<T>(
  page: Page,
  panelURL: string,
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  data?: unknown,
): Promise<{ status: number; body: T | null; problem: Problem }> {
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
  const p = (body ?? {}) as { code?: string; errors?: Array<{ pointer?: string }> };
  return {
    status: res.status(),
    body: res.ok() ? (body as T) : null,
    problem: { status: res.status(), code: p.code, pointer: p.errors?.[0]?.pointer },
  };
}

/** A request whose status must be `want`; returns the body. */
export async function ok<T>(
  page: Page,
  panelURL: string,
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  want: number,
  data?: unknown,
): Promise<T> {
  const r = await call<T>(page, panelURL, method, path, data);
  expect(r.status, `${method} ${path} (${r.problem.code ?? "no code"})`).toBe(want);
  return r.body as T;
}

/** A request that must fail; returns status and problem code. */
export async function refused(
  page: Page,
  panelURL: string,
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  data?: unknown,
): Promise<Problem> {
  return (await call(page, panelURL, method, path, data)).problem;
}

export interface Allocation {
  id: string;
  ip: string;
  port: number;
  server_id: string | null;
  primary: boolean;
}

export interface ServerAllocation {
  id: string;
  ip: string;
  port: number;
  notes: string | null;
  primary: boolean;
  running: boolean;
}

/** The fields of the client `Server` view the SPEC-0005 flows read. */
export interface CoreServer {
  id: string;
  name: string;
  description?: string;
  runtime_state: string;
  suspended?: boolean;
  access?: "owner" | "subuser" | "admin";
  subuser_id?: string | null;
  effective_permissions?: string[];
  config_pending_restart?: boolean;
  primary_allocation?: { id: string; ip: string; port: number } | null;
  container_port?: number;
  effective_startup?: { argv: string[]; observed_at: string } | null;
  generation?: number;
  /** SPEC-0014 D1, D37: offline after a crash within 60 s of the previous one. */
  crash_locked?: boolean;
  last_crash?: { at: string; exit_code: number; decision: string } | null;
  last_command?: {
    id: string;
    action: string;
    status: "pending" | "sent" | "accepted" | "succeeded" | "failed" | "expired";
    error_type: string | null;
  } | null;
}

export interface Subuser {
  id: string;
  email: string;
  permissions: string[];
}

export async function listNodeAllocations(
  page: Page,
  panelURL: string,
  nodeId: string,
  ip: string,
): Promise<Allocation[]> {
  const out: Allocation[] = [];
  let cursor: string | null = null;
  do {
    const query: string = `ip=${encodeURIComponent(ip)}&limit=500${cursor === null ? "" : `&cursor=${encodeURIComponent(cursor)}`}`;
    const page_: { data: Allocation[]; next_cursor: string | null } = await ok(
      page,
      panelURL,
      "GET",
      `/api/application/nodes/${nodeId}/allocations?${query}`,
      200,
    );
    out.push(...page_.data);
    cursor = page_.next_cursor;
  } while (cursor !== null);
  return out;
}

export const clientServer = (page: Page, panelURL: string, id: string) =>
  ok<CoreServer>(page, panelURL, "GET", `/api/client/servers/${id}`, 200);

export async function listServers(page: Page, panelURL: string): Promise<CoreServer[]> {
  return (await ok<{ data: CoreServer[] }>(page, panelURL, "GET", "/api/client/servers", 200)).data;
}

export const serverAllocations = async (page: Page, panelURL: string, id: string) =>
  (
    await ok<{ data: ServerAllocation[] }>(
      page,
      panelURL,
      "GET",
      `/api/client/servers/${id}/allocations`,
      200,
    )
  ).data;

/** Deletes a server as the admin and waits until its row is gone (D32). */
export async function deleteServer(
  page: Page,
  panelURL: string,
  id: string,
  what: string,
): Promise<void> {
  const del = await page.request.delete(`/api/application/servers/${id}`, {
    headers: { Origin: panelURL },
  });
  expect(del.status(), `delete the ${what} server`).toBe(202);
  await expect
    .poll(async () => (await page.request.get(`/api/application/servers/${id}`)).status(), {
      message: `the ${what} server is gone`,
      timeout: 180_000,
      intervals: [500, 1000, 2000],
    })
    .toBe(404);
}

/** The user ID of an account from the admin user directory (SPEC-0005 D23). */
export async function userId(page: Page, panelURL: string, email: string): Promise<string> {
  const list = await ok<{ data: Array<{ id: string; email: string }> }>(
    page,
    panelURL,
    "GET",
    `/api/application/users?query=${encodeURIComponent(email)}&limit=100`,
    200,
  );
  const found = list.data.find((u) => u.email === email);
  if (found === undefined) {
    throw new Error(`no user ${email} in the directory`);
  }
  return found.id;
}

/** Polls the client view until `done(server)` holds. */
export async function waitForCoreServer(
  page: Page,
  panelURL: string,
  id: string,
  what: string,
  done: (s: CoreServer) => boolean,
  timeoutMs: number,
): Promise<CoreServer> {
  let last: CoreServer | undefined;
  try {
    await expect
      .poll(
        async () => {
          last = await clientServer(page, panelURL, id);
          return done(last);
        },
        { message: `server ${id}: ${what}`, timeout: timeoutMs, intervals: [500, 1000, 2000] },
      )
      .toBe(true);
  } catch (err) {
    // The state fields only (no argv): enough to tell a hang from a failure.
    const seen = JSON.stringify({
      runtime_state: last?.runtime_state,
      suspended: last?.suspended,
      config_pending_restart: last?.config_pending_restart,
      last_command: last?.last_command,
    });
    throw new Error(`${err instanceof Error ? err.message : String(err)}\nlast seen: ${seen}`);
  }
  return last as CoreServer;
}

/** POST /power with any SPEC-0005 action (D31: restart, kill). */
export async function powerAction(
  page: Page,
  panelURL: string,
  id: string,
  action: "start" | "stop" | "restart" | "kill",
): Promise<Problem> {
  return (await call(page, panelURL, "POST", `/api/client/servers/${id}/power`, { action }))
    .problem;
}

/** POST /power that must be accepted (202); returns the command ID. */
export async function powerCommand(
  page: Page,
  panelURL: string,
  id: string,
  action: "start" | "stop" | "restart" | "kill",
): Promise<string> {
  const body = await ok<{ command_id: string }>(
    page,
    panelURL,
    "POST",
    `/api/client/servers/${id}/power`,
    202,
    { action },
  );
  return body.command_id;
}

/**
 * Polls the client view until the server's last command is `commandId` and
 * has ended; it must have succeeded (a failed or expired command ends the
 * wait at once and fails with its error type).
 */
export async function waitForCommand(
  page: Page,
  panelURL: string,
  id: string,
  commandId: string,
  timeoutMs: number,
): Promise<CoreServer> {
  const ended = new Set(["succeeded", "failed", "expired"]);
  const server = await waitForCoreServer(
    page,
    panelURL,
    id,
    `command ${commandId} ended`,
    (s) => s.last_command?.id === commandId && ended.has(s.last_command.status),
    timeoutMs,
  );
  const c = server.last_command;
  expect({ status: c?.status, error_type: c?.error_type ?? null }, `command ${commandId}`).toEqual({
    status: "succeeded",
    error_type: null,
  });
  return server;
}

// --- console socket --------------------------------------------------------

export interface ConsoleClosed {
  code: number;
  errorCode: string | null;
  at: number;
}

/**
 * Opens an authenticated console socket in `page` (as the m3 flow does) and
 * resolves once `auth_ok` arrived. `closed(page)` resolves with the close.
 */
export async function openConsoleSocket(page: Page, serverId: string, slot: string): Promise<void> {
  await page.evaluate(
    async ({ id, slot }) => {
      type Closed = { code: number; errorCode: string | null; at: number };
      const res = await fetch(`/api/client/servers/${id}/console-token`, { method: "POST" });
      if (!res.ok) {
        throw new Error(`console-token: HTTP ${res.status}`);
      }
      const { token, socket_url: url } = (await res.json()) as {
        token: string;
        socket_url: string;
      };
      const ws = new WebSocket(url);
      let errorCode: string | null = null;
      let authed: () => void = () => undefined;
      const ready = new Promise<void>((resolve) => {
        authed = resolve;
      });
      const closed = new Promise<Closed>((resolve) => {
        // A guard against a hang; the deadline is asserted by the caller.
        const guard = setTimeout(() => ws.close(), 120_000);
        ws.onclose = (e) => {
          clearTimeout(guard);
          resolve({ code: e.code, errorCode, at: Date.now() });
        };
      });
      ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
      ws.onmessage = (e) => {
        const msg = JSON.parse(String(e.data)) as { type: string; code?: string };
        if (msg.type === "auth_ok") {
          authed();
        } else if (msg.type === "error") {
          errorCode = msg.code ?? null;
        }
      };
      const w = window as unknown as { __halvoSockets?: Record<string, Promise<Closed>> };
      w.__halvoSockets = { ...(w.__halvoSockets ?? {}), [slot]: closed };
      await Promise.race([
        ready,
        closed.then(() => {
          throw new Error("the console closed before auth_ok");
        }),
      ]);
    },
    { id: serverId, slot },
  );
}

export function consoleClosed(page: Page, slot: string): Promise<ConsoleClosed> {
  return page.evaluate(
    (slot) =>
      (
        window as unknown as {
          __halvoSockets: Record<
            string,
            Promise<{ code: number; errorCode: string | null; at: number }>
          >;
        }
      ).__halvoSockets[slot] as Promise<{ code: number; errorCode: string | null; at: number }>,
    slot,
  );
}

/**
 * Starts the test server's `listen` on `containerPort` through the console of
 * the server page (needs `server.console.command`).
 */
export async function listenOnConsole(
  session: { page: Page },
  id: string,
  containerPort: number,
): Promise<void> {
  const { page } = session;
  await page.goto(routes.server(id));
  await consoleReady(page);
  const input = consoleInput(page);
  await input.focus();
  await page.keyboard.type(`listen ${containerPort}`);
  await page.keyboard.press("Enter");
  await expect(consoleOutput(page, `listen ok ${containerPort}`)).toBeVisible({ timeout: 30_000 });
}
