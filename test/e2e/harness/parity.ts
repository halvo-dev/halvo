// Helpers of `task e2e:parity` (SPEC-0014 AC-11, TASK-0138).
//
// The suite runs M1, then specs/parity-flow.spec.ts, on the shipped
// `halvo serve` with its public URL on localhost and the first node's data
// path on 127.0.0.1, so the browser's download goes across sites (D61).
// The first node's halvod is a halvo_e2e build (PARITY_HALVOD, D39) whose
// pulls reach only the run's test origin (HALVO_PULL_TEST_ORIGINS, D76);
// the test origin itself is a node:http server of the spec's worker on a
// port the global setup reserved. The second node for auto-deploy is the
// TASK-0110 docker:dind node (harness/node2.ts).
//
// Daemon calls run from the test process with Node's fetch, like
// harness/files.ts; every token is registered as a secret before use, and
// the download-session cookie too.

import { createHash, randomBytes } from "node:crypto";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { rootArgv } from "./node.ts";
import { capture } from "./proc.ts";
import { BIN_DIR, type RunState, registerSecret } from "./run-state.ts";

/** The secret kinds every parity run registers (specs/artifacts.spec.ts requires them). */
export const PARITY_SECRET_KINDS = ["files-token", "download-session-cookie", "console-token"];

/** `task e2e:parity` sets exactly HALVO_E2E_PARITY=1. */
export const PARITY_ENV = "HALVO_E2E_PARITY";

export function parityFromEnv(env: NodeJS.ProcessEnv = process.env): boolean {
  return env[PARITY_ENV] === "1";
}

/** The halvo_e2e halvod of the first node (Taskfile e2e:parity builds it; bin/halvod stays release). */
export const PARITY_HALVOD = join(BIN_DIR, "e2e", "halvod");

/**
 * internal/daemon/platform PullTestOriginsEnv: the test origins a halvo_e2e
 * daemon's pulls reach (scheme://ip:port, comma separated). harness/node.ts
 * passes it through sudo; release builds never read it.
 */
export const PULL_ORIGINS_ENV = "HALVO_PULL_TEST_ORIGINS";

/** The test origin of a run: plain http on loopback (D76 admits http only to test origins). */
export function pullOriginURL(port: number): string {
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error(`bad port ${port}`);
  return `http://127.0.0.1:${port}`;
}

/**
 * The test origin's routes. Bodies stay far below the 1 MiB bound of
 * safehttp.NewTestOriginClient (D76).
 */
export const PULL_ROUTES = {
  /** 200, named by the URL's last path segment. */
  byURL: "/files/url-named.txt",
  /** 200 with a Content-Disposition name that tries to leave the directory. */
  byHeader: "/files/download",
  /** The header's name; the daemon keeps only its base name (D13). */
  headerName: "../../escape/header-named.jar",
  /**
   * 302 to the byURL route of the same origin: refused all the same, since
   * a redirect must be https (D76, safehttp checkPolicyRedirect) and the
   * test origin is plain http.
   */
  redirectSame: "/redirect/same",
  /** 302 to a private address that is no listed origin (negative case 1). */
  redirectPrivate: "/redirect/private",
  /** 302 to the link-local metadata address (T-R01). */
  redirectMetadata: "/redirect/metadata",
} as const;

// https targets, so the refusal is the target's (an unlisted origin to the
// test client, a blocked address to the production dial policy), not the
// https-only redirect rule alone.
export const PRIVATE_TARGET = "https://10.255.255.1/latest/secret";
export const METADATA_TARGET = "https://169.254.169.254/latest/meta-data/";

export interface PullOrigin {
  url: string;
  /** Bytes served per route (deterministic per run). */
  bodies: Record<"byURL" | "byHeader", Buffer>;
  /** Request paths in order (so a refused redirect can be told from no request). */
  requests: string[];
  close(): Promise<void>;
}

/** Starts the run's test origin on its reserved port (127.0.0.1). */
export function startPullOrigin(port: number): Promise<PullOrigin> {
  const bodies = {
    byURL: Buffer.from(`halvo parity pull by url ${randomBytes(8).toString("hex")}\n`),
    byHeader: randomBytes(96 * 1024),
  };
  const requests: string[] = [];
  const handler = (req: IncomingMessage, res: ServerResponse) => {
    const path = new URL(req.url ?? "/", "http://origin").pathname;
    requests.push(path);
    const send = (status: number, headers: Record<string, string>, body?: Buffer) => {
      res.writeHead(status, {
        ...headers,
        ...(body ? { "Content-Length": String(body.length) } : {}),
      });
      res.end(body);
    };
    switch (path) {
      case PULL_ROUTES.byURL:
        return send(200, { "Content-Type": "text/plain" }, bodies.byURL);
      case PULL_ROUTES.byHeader:
        return send(
          200,
          {
            "Content-Type": "application/java-archive",
            "Content-Disposition": `attachment; filename="${PULL_ROUTES.headerName}"`,
          },
          bodies.byHeader,
        );
      case PULL_ROUTES.redirectSame:
        return send(302, { Location: PULL_ROUTES.byURL });
      case PULL_ROUTES.redirectPrivate:
        return send(302, { Location: PRIVATE_TARGET });
      case PULL_ROUTES.redirectMetadata:
        return send(302, { Location: METADATA_TARGET });
      default:
        return send(404, { "Content-Type": "text/plain" }, Buffer.from("not found\n"));
    }
  };
  const server: Server = createServer(handler);
  return new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(port, "127.0.0.1", () => {
      resolve({
        url: pullOriginURL(port),
        bodies,
        requests,
        close: () => new Promise((done) => server.close(() => done())),
      });
    });
  });
}

export const sha256 = (b: Buffer) => createHash("sha256").update(b).digest("hex");

/**
 * The egg denylist of the flow (gitignore syntax, D15): every `secret.txt`,
 * the anchored `private/` directory, every `*.key` except `public.key`.
 */
export const DENYLIST = ["secret.txt", "/private/", "*.key", "!public.key"];

/** Paths the denylist covers, and siblings it does not (relative to the server root). */
export const DENIED = ["secret.txt", "sub/secret.txt", "private/notes.txt", "tls.key"];
export const ALLOWED = ["notes.txt", "public.key", "sub/visible.txt"];

/**
 * The native test-server egg (test/eggs) with the flow's name and denylist,
 * as an import source (`halvo.egg/v1`).
 */
export function denylistEgg(native: string, name: string): string {
  const egg = JSON.parse(native) as Record<string, unknown>;
  return JSON.stringify(
    {
      ...egg,
      name,
      description: "Native test-server egg with a file denylist (SPEC-0014 AC-11, TASK-0138).",
      file_denylist: DENYLIST,
    },
    null,
    2,
  );
}

/** The `__Secure-halvo_dl` cookie of a 303 answer, as `name=value` (D61). */
export function sessionCookie(setCookie: readonly string[]): string | undefined {
  for (const header of setCookie) {
    const [pair] = header.split(";", 1);
    if (pair?.startsWith("__Secure-halvo_dl=")) return pair;
  }
  return undefined;
}

/** The attributes of the session cookie header, lower-cased names (D61). */
export function cookieAttributes(header: string): Map<string, string> {
  const out = new Map<string, string>();
  for (const part of header.split(";").slice(1)) {
    const [k, ...v] = part.trim().split("=");
    if (k !== undefined && k !== "") out.set(k.toLowerCase(), v.join("="));
  }
  return out;
}

export interface DownloadSession {
  status: number;
  /** The session URL (absolute), from Location. */
  url?: string;
  /** `__Secure-halvo_dl=<value>` for a Cookie header. */
  cookie?: string;
  /** The full Set-Cookie header of the session cookie. */
  setCookie?: string;
  code?: string;
}

/**
 * The download-session exchange from the test process (D34): a form POST
 * with a fresh single-use files.read token in the body, never in a URL.
 * The cookie is registered as a secret.
 */
export async function exchangeDownloadToken(
  baseURL: string,
  token: string,
  path: string,
): Promise<DownloadSession> {
  const res = await fetch(`${baseURL}/download-sessions`, {
    method: "POST",
    redirect: "manual",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ token, path }).toString(),
  });
  if (res.status !== 303) {
    const body = (await res.json().catch(() => ({}))) as { code?: string };
    return { status: res.status, code: body.code };
  }
  await res.body?.cancel();
  const location = res.headers.get("location") ?? undefined;
  const set = res.headers.getSetCookie();
  const cookie = sessionCookie(set);
  if (cookie !== undefined)
    registerSecret("download-session-cookie", cookie.split("=", 2)[1] ?? "");
  return {
    status: 303,
    url: location === undefined ? undefined : new URL(location, baseURL).toString(),
    cookie,
    setCookie: set.find((h) => h.startsWith("__Secure-halvo_dl=")),
  };
}

/** status, problem code and body of one session request (GET or HEAD). */
export async function sessionRequest(
  url: string,
  cookie: string | undefined,
  init: { method?: "GET" | "HEAD"; headers?: Record<string, string> } = {},
): Promise<{ status: number; headers: Headers; body: Buffer; code?: string }> {
  const res = await fetch(url, {
    method: init.method ?? "GET",
    redirect: "manual",
    headers: { ...(cookie === undefined ? {} : { Cookie: cookie }), ...init.headers },
  });
  const body = Buffer.from(await res.arrayBuffer());
  let code: string | undefined;
  if (res.status >= 400 && body.length > 0) {
    try {
      code = (JSON.parse(body.toString("utf8")) as { code?: string }).code;
    } catch {
      code = undefined;
    }
  }
  return { status: res.status, headers: res.headers, body, code };
}

type NodeWebSocket = new (url: string, init: { headers: Record<string, string> }) => WebSocket;

export interface ConsoleMessage {
  type: string;
  [key: string]: unknown;
}

/**
 * Opens a console socket from the test process (Origin = panel origin, like
 * harness/activity.ts), sends `lines` after auth_ok and resolves with every
 * message once `until` holds. Not recorded anywhere (no browser HAR).
 */
export async function consoleUntil(
  page: Page,
  panelURL: string,
  serverId: string,
  until: (messages: readonly ConsoleMessage[]) => boolean,
  opts: { lines?: readonly string[]; timeoutMs?: number } = {},
): Promise<ConsoleMessage[]> {
  const res = await page.request.post(`/api/client/servers/${serverId}/console-token`, {
    headers: { Origin: panelURL },
  });
  if (!res.ok()) throw new Error(`console-token: HTTP ${res.status()}`);
  const { token, socket_url: socketURL } = (await res.json()) as {
    token: string;
    socket_url: string;
  };
  registerSecret("console-token", token);
  const timeoutMs = opts.timeoutMs ?? 60_000;
  return new Promise<ConsoleMessage[]>((resolve, reject) => {
    const messages: ConsoleMessage[] = [];
    const ws = new (WebSocket as unknown as NodeWebSocket)(socketURL, {
      headers: { Origin: panelURL },
    });
    const guard = setTimeout(() => {
      ws.close();
      reject(
        new Error(
          `console condition not met within ${timeoutMs} ms (seen: ${[...new Set(messages.map((m) => m.type))].join(", ")})`,
        ),
      );
    }, timeoutMs);
    ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
    ws.onerror = () => {
      clearTimeout(guard);
      reject(new Error("console socket error"));
    };
    ws.onmessage = (e) => {
      const msg = JSON.parse(String(e.data)) as ConsoleMessage;
      messages.push(msg);
      if (msg.type === "auth_ok") {
        for (const line of opts.lines ?? []) ws.send(JSON.stringify({ type: "command", line }));
      }
      if (until(messages)) {
        clearTimeout(guard);
        ws.close();
        resolve(messages);
      }
    };
  });
}

/**
 * The first node's running halvod (sudo mode): its executable and its
 * HALVO_PULL_TEST_ORIGINS, read as root from /proc (the second node's
 * halvod, a host process of the dind container, runs another binary). The
 * environment goes to stdout only, never into a log.
 */
export async function firstNodeDaemon(
  state: RunState,
): Promise<{ exe: string | string[]; origins: string | undefined }> {
  const root = (command: string, args: string[]) => {
    const [program, argv] = rootArgv(state.node, command, args);
    return capture(program, argv, { log: "parity-daemon.log", timeoutMs: 30_000 });
  };
  const pids = (await root("pidof", ["halvod"]).catch(() => ""))
    .trim()
    .split(/\s+/)
    .filter((p) => /^\d+$/.test(p));
  const seen: string[] = [];
  for (const pid of pids) {
    const exe = (await root("readlink", ["--", `/proc/${pid}/exe`]).catch(() => "")).trim();
    seen.push(exe);
    if (exe !== PARITY_HALVOD) continue;
    const environ = await root("cat", ["--", `/proc/${pid}/environ`]);
    const entry = environ.split("\0").find((e) => e.startsWith(`${PULL_ORIGINS_ENV}=`));
    return { exe, origins: entry?.slice(PULL_ORIGINS_ENV.length + 1) };
  }
  return { exe: seen, origins: undefined };
}
