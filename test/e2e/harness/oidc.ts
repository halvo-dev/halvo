// The fake OpenID Connect provider of the SPEC-0009 suite (TASK-0089, D78)
// and the browser side of its login.
//
// tools/fakeidp (Go, standard library) listens with TLS on loopback; its CA
// is created per run and written into the run's private directory. The
// panel reaches it only through an identity provider row with
// `allow_private_network` and that CA as `ca_pem` (D78). The client secret
// goes to the provider's stdin and into the provider row, nowhere else.
//
// In the browser the panel's start route redirects to the provider's
// /authorize. The page does not trust the run CA, and a Playwright route
// sees only the first URL of a redirect chain, so the route sits on the
// panel's start routes (login, link, sudo): it sends the start to the panel
// itself (route.fetch with the browser's fetch metadata, no redirect
// followed; the context's cookie jar keeps the __Host-halvo_oauth binding
// cookie it sets), performs the provider's
// /authorize from the runner's process with the CA pinned, names the end
// user in the provider's X-Fakeidp-* headers, registers the code and the
// state as secrets and answers the browser's start with the provider's own
// 302 to the panel's callback. A start that does not lead to this provider
// (a refused one) is answered with the panel's response unchanged. The
// callback and every later request are real top-level navigations.

import { spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync, readFileSync } from "node:fs";
import { request as httpsRequest } from "node:https";
import { join } from "node:path";
import type { Cookie, Page, Request } from "@playwright/test";
import { addPid, BIN_DIR, LOGS_DIR, registerSecret, runDir, secretValue } from "./run-state.ts";

/** The fake provider binary (built by the global setup when HALVO_E2E_AUTH=1). */
export const FAKE_IDP = join(BIN_DIR, "e2e-fakeidp");
export const IDP_CLIENT_ID = "halvo-e2e";

export interface EndUser {
  subject: string;
  email: string;
  emailVerified: boolean;
}

export interface FakeIdp {
  issuer: string;
  /** The run CA (PEM), for `ca_pem` and for the runner's own requests. */
  caPem: string;
  stats(): Promise<{
    requests: Record<string, number>;
    refused: Record<string, number>;
    tokens: number;
  }>;
  stop(): void;
}

/**
 * Starts one tools/fakeidp instance; the client secret registered under
 * `secretLabel` goes to its stdin. `name` keeps instances apart (own CA file
 * and counters), so a test's refusals never show up in another's stats.
 * With `redirectPrefix`, the provider refuses every other redirect_uri.
 */
export async function startFakeIdp(
  secretLabel: string,
  name = "fakeidp",
  redirectPrefix?: string,
): Promise<FakeIdp> {
  const caPath = join(runDir(), `${name}-ca.pem`);
  mkdirSync(LOGS_DIR, { recursive: true });
  const log = openSync(join(LOGS_DIR, "fakeidp.log"), "a", 0o600);
  const child = spawn(
    FAKE_IDP,
    [
      "-listen",
      "127.0.0.1:0",
      "-client-id",
      IDP_CLIENT_ID,
      "-ca-out",
      caPath,
      ...(redirectPrefix === undefined ? [] : ["-redirect-prefix", redirectPrefix]),
    ],
    { stdio: ["pipe", "pipe", log], shell: false },
  );
  child.on("close", () => closeSync(log));
  if (child.pid !== undefined) addPid(child.pid);
  child.stdin?.end(`${secretValue(secretLabel)}\n`);
  const issuer = await new Promise<string>((resolve, reject) => {
    let out = "";
    const guard = setTimeout(
      () => reject(new Error("fakeidp printed no ready line in 30 s")),
      30_000,
    );
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (chunk: string) => {
      out += chunk;
      const m = /^ready (https:\/\/127\.0\.0\.1:\d+)\n/.exec(out);
      if (m !== null) {
        clearTimeout(guard);
        resolve(m[1] as string);
      }
    });
    child.on("exit", (code) => {
      clearTimeout(guard);
      reject(new Error(`fakeidp exited (${code}); see artifacts/logs/fakeidp.log`));
    });
  });
  const caPem = readFileSync(caPath, "utf8");
  return {
    issuer,
    caPem,
    async stats() {
      const r = await idpGet(`${issuer}/e2e/stats`, caPem, {});
      return JSON.parse(r.body) as Awaited<ReturnType<FakeIdp["stats"]>>;
    },
    stop() {
      child.kill("SIGTERM");
    },
  };
}

/** One GET from the runner's process with only `caPem` trusted; no redirect is followed. */
export function idpGet(
  url: string,
  caPem: string | undefined,
  headers: Record<string, string>,
): Promise<{ status: number; location: string | null; body: string }> {
  return new Promise((resolve, reject) => {
    const req = httpsRequest(
      url,
      { method: "GET", headers, ca: caPem, timeout: 15_000, rejectUnauthorized: true },
      (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (c: string) => {
          body += c;
        });
        res.on("end", () =>
          resolve({ status: res.statusCode ?? 0, location: res.headers.location ?? null, body }),
        );
      },
    );
    req.on("timeout", () => req.destroy(new Error("timeout")));
    req.on("error", reject);
    req.end();
  });
}

/** The panel routes that start an OAuth round trip: login, identity link, IdP sudo (D13, D63, D64). */
const OAUTH_START =
  /^\/api\/client\/(auth\/oauth\/[^/]+\/start|account\/identities\/[^/]+\/link|auth\/sudo\/oauth\/[^/]+\/start)$/;
const isOAuthStart = (url: URL) => OAUTH_START.test(url.pathname);

/**
 * The fetch metadata Chromium sends with this top-level navigation. A
 * route.fetch leaves the browser's network stack and carries none, and the
 * link and IdP-sudo starts refuse a request without `Sec-Fetch-Site`
 * same-origin or none (sameOriginNavigation). Derived as the browser does:
 * no referrer (page.goto, the address bar) is `none`, a referrer on the
 * panel's origin `same-origin`, any other `cross-site`.
 */
function navigationMetadata(request: Request): Record<string, string> {
  const referer = request.headers().referer;
  const site =
    referer === undefined
      ? "none"
      : new URL(referer).origin === new URL(request.url()).origin
        ? "same-origin"
        : "cross-site";
  return {
    "Sec-Fetch-Site": site,
    "Sec-Fetch-Mode": "navigate",
    "Sec-Fetch-Dest": "document",
  };
}

/** The cookie that binds an OAuth state row to the browser (D13). */
export const OAUTH_COOKIE = "__Host-halvo_oauth";

/** What the route saw: every callback URL the provider sent the browser to. */
export interface IdpRoute {
  callbacks: string[];
  /**
   * The browser's `__Host-halvo_oauth` cookie as it was when the provider
   * answered, per callback (null if there was none), so a replay can carry
   * the binding and isolate single use (T-A01).
   */
  bindings: Array<Cookie | null>;
}

/**
 * Answers the browser's requests to the provider in `page`'s context as the
 * provider does for `user` (see the file comment). The code and the state of
 * every callback are registered as secrets before the browser follows it.
 */
export async function routeIdp(page: Page, idp: FakeIdp, user: () => EndUser): Promise<IdpRoute> {
  const seen: IdpRoute = { callbacks: [], bindings: [] };
  await page.context().route(isOAuthStart, async (route) => {
    const panel = await route.fetch({
      maxRedirects: 0,
      headers: { ...route.request().headers(), ...navigationMetadata(route.request()) },
    });
    const target = panel.headers().location ?? "";
    if (![302, 303].includes(panel.status()) || !target.startsWith(`${idp.issuer}/`)) {
      await route.fulfill({ response: panel });
      return;
    }
    const u = user();
    const r = await idpGet(target, idp.caPem, {
      "X-Fakeidp-Subject": u.subject,
      "X-Fakeidp-Email": u.email,
      "X-Fakeidp-Email-Verified": String(u.emailVerified),
    });
    if (r.status === 302 && r.location !== null) {
      const cb = new URL(r.location);
      const code = cb.searchParams.get("code") ?? "";
      const state = cb.searchParams.get("state") ?? "";
      registerSecret("oauth-code", code);
      registerSecret("oauth-state", state);
      const cookie = (await page.context().cookies(cb.origin)).find((c) => c.name === OAUTH_COOKIE);
      if (cookie !== undefined) registerSecret("oauth-binding-cookie", cookie.value);
      seen.callbacks.push(r.location);
      seen.bindings.push(cookie ?? null);
    }
    await route.fulfill({
      status: r.status,
      headers: r.location === null ? {} : { Location: r.location },
      body: r.status === 302 ? "" : r.body,
    });
  });
  return seen;
}
