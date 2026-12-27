// Test fixtures: browser sessions whose artifacts are safe to keep.
//
// Each session is a browser context with a HAR recording and a manually
// chunked Playwright trace (config `trace: 'off'`). Typing a password runs in
// `untraced()`, between two trace chunks, so the password and the login
// request are never recorded in a trace (criterion 7). Secrets that appear
// at runtime (session cookie, enrollment token and command, console token)
// are registered as soon as they are seen; when the session closes, every
// trace chunk and the HAR are redacted before they are attached. Trace
// screenshots are off; the only screenshots are explicit ones that mask the
// enrollment command.

import { readFileSync } from "node:fs";
import AxeBuilder from "@axe-core/playwright";
import {
  type Browser,
  type BrowserContext,
  test as base,
  expect,
  type Page,
  type Response,
} from "@playwright/test";
import {
  loginRefusal,
  type SessionAccess,
  type SessionOptions,
  scansHiddenValues,
  sessionAccess,
} from "./access.ts";
import { settleAnimations, watchMotion } from "./animations.ts";
import { leftoverProblem, sweepServers, sweepsServers } from "./cleanup.ts";
import { gotoThroughNetworkChange } from "./network-change.ts";
import { redactFile, scanFiles, type Secret, secretForms } from "./redact.ts";
import { isZip, readZip } from "./zip.ts";
import {
  type Account,
  type RunState,
  readSecrets,
  readState,
  registerSecret,
  secretValue,
} from "./run-state.ts";
import { ENROLLMENT_TEXT, loginForm, routes } from "./ui.ts";

export const SESSION_COOKIE = "__Host-halvo_session";

export interface Session {
  name: string;
  context: BrowserContext;
  page: Page;
  /** AC-39: `nonPrivileged` sessions are scanned for hidden values (harness/access.ts). */
  access: SessionAccess;
  /** Runs `fn` with tracing paused; use it for every step that types a secret. */
  untraced<T>(fn: () => Promise<T>): Promise<T>;
  /** Registers the current session cookie as a secret. */
  captureSessionCookie(): Promise<void>;
  /** A screenshot with the enrollment command masked. */
  screenshot(name: string): Promise<void>;
  /**
   * Content-Security-Policy violations seen in any page of the session so
   * far: `securitypolicyviolation` events (also from shadow roots, they are
   * composed) and the console's CSP errors (SPEC-0003 AC-42, D39).
   */
  cspViolations(): Promise<string[]>;
}

// SPEC-0005 AC-39, D56: every session declares its access (harness/access.ts).
export type { SessionAccess, SessionOptions } from "./access.ts";

/** Hidden variables and backup secrets a non-privileged session must never receive. */
export const isHiddenValue = (s: Secret): boolean =>
  s.label.includes("hidden-variable") ||
  /^(backup-server-key|backup-recovery-password|backup-gateway-credential|backup-s3-secret|backup-recovery-words)(#\d+)?$/.test(
    s.label,
  );

/**
 * Where a leaked value sits in a recording, without the value: the HAR
 * entries (method and URL) and the trace events (type, API and URL) whose
 * JSON contains one of its forms. Unanchored secrets only.
 */
export function leakSites(file: string, secret: Secret): string[] {
  if (secret.anchor !== undefined) {
    return [];
  }
  const forms = secretForms(secret.value);
  const has = (text: string) => forms.some((f) => text.includes(f));
  const buf = readFileSync(file);
  const texts = isZip(buf)
    ? readZip(buf).map((e) => ({ name: e.name, text: e.data.toString("utf8") }))
    : [{ name: "", text: buf.toString("utf8") }];
  const sites: string[] = [];
  for (const { name, text } of texts) {
    if (!has(text)) {
      continue;
    }
    if (file.endsWith(".har")) {
      const har = JSON.parse(text) as {
        log: { entries: Array<{ request: { method: string; url: string } }> };
      };
      for (const e of har.log.entries) {
        if (has(JSON.stringify(e))) {
          sites.push(`${e.request.method} ${new URL(e.request.url).pathname}`);
        }
      }
      continue;
    }
    // A call's "after" event carries its result; the API and URL are on its "before".
    type Ev = Record<string, unknown> & {
      callId?: string;
      params?: { url?: string };
      snapshot?: { request?: { url?: string } };
    };
    const parse = (line: string): Ev | undefined => {
      try {
        return JSON.parse(line) as Ev;
      } catch {
        return undefined;
      }
    };
    const describe = (ev: Ev) => {
      const url = ev.params?.url ?? ev.snapshot?.request?.url;
      return [ev.method ?? ev.apiName, url === undefined ? undefined : new URL(url, "http://x").pathname]
        .filter((p) => typeof p === "string" && p !== "")
        .join(" ");
    };
    const lines = text.split("\n");
    const calls = new Map<string, string>();
    for (const ev of lines.map(parse)) {
      if (ev?.type === "before" && typeof ev.callId === "string") {
        calls.set(ev.callId, describe(ev));
      }
    }
    for (const line of lines.filter(has)) {
      const ev = parse(line);
      if (ev === undefined) {
        sites.push(`${name} (not JSON)`);
        continue;
      }
      const call = typeof ev.callId === "string" ? calls.get(ev.callId) : undefined;
      sites.push([name, ev.type, call ?? describe(ev)].filter((p) => typeof p === "string" && p !== "").join(" "));
    }
  }
  return sites;
}

interface Fixtures {
  run: RunState;
  openSession: (name: string, options: SessionOptions) => Promise<Session>;
}

interface WorkerFixtures {
  /**
   * TASK-0264: names of servers this spec file hands to a later project; the
   * server sweep keeps them. Each spec that sets it says which project needs them.
   */
  keepServers: string[];
  /** TASK-0264: deletes the project's servers in the worker's teardown (harness/cleanup.ts). */
  serverSweep: void;
}

function captureResponseSecrets(response: Response): Promise<void> | undefined {
  const url = new URL(response.url());
  const isEnrollment =
    (response.request().method() === "POST" && url.pathname === "/api/application/nodes") ||
    url.pathname.endsWith("/enrollment-token");
  const isConsoleToken = url.pathname.endsWith("/console-token");
  // SPEC-0003 § 2: the SPA's files tokens (AC-47).
  const isFilesToken = url.pathname.endsWith("/files-token");
  const isBackupDownload = /\/backups\/[^/]+\/downloads\/[^/]+$/.test(url.pathname);
  if ((!isEnrollment && !isConsoleToken && !isFilesToken && !isBackupDownload) || !response.ok()) {
    return undefined;
  }
  return response
    .json()
    .then((body: unknown) => registerBodySecrets(body))
    .catch(() => undefined);
}

/** Registers the secrets of a NodeCreated, Enrollment, ConsoleToken or FilesToken body. */
export function registerBodySecrets(body: unknown): void {
  if (body === null || typeof body !== "object") {
    return;
  }
  const record = body as Record<string, unknown>;
  const enrollment = (record.enrollment ?? record) as Record<string, unknown>;
  if (typeof enrollment.command === "string" && typeof enrollment.token === "string") {
    registerSecret("enrollment-token", enrollment.token);
    registerSecret("enrollment-command", enrollment.command);
    return;
  }
  if (typeof record.token === "string" && typeof record.socket_url === "string") {
    registerSecret("console-token", record.token);
    return;
  }
  if (typeof record.token === "string" && typeof record.base_url === "string") {
    registerSecret("files-token", record.token);
  }
  if (typeof record.token === "string" && typeof record.download_id === "string") {
    registerSecret("backup-download-token", record.token);
  }
}

/** Installed in every page before its scripts run; records CSP violations. */
function recordCspViolations(): void {
  const w = window as unknown as { __halvoCspViolations?: string[] };
  w.__halvoCspViolations = [];
  document.addEventListener(
    "securitypolicyviolation",
    (e) => {
      w.__halvoCspViolations?.push(`${e.effectiveDirective} ${e.blockedURI}`);
    },
    true,
  );
}

function captureWebSocketSecrets(page: Page): void {
  page.on("websocket", (ws) => {
    ws.on("framesent", ({ payload }) => {
      try {
        const msg = JSON.parse(payload.toString()) as { type?: string; token?: string };
        if (msg.type === "auth" && typeof msg.token === "string") {
          registerSecret("console-token", msg.token);
        }
      } catch {
        // Not JSON: nothing to capture.
      }
    });
  });
}

interface ClosedSession {
  files: string[];
  /** Labels of hidden values found in a non-privileged session's recordings. */
  leaks: string[];
}

async function newSession(
  browser: Browser,
  run: RunState,
  name: string,
  outputPath: (...parts: string[]) => string,
  options: SessionOptions,
): Promise<{ session: Session; close: (failed: boolean) => Promise<ClosedSession> }> {
  const access = sessionAccess(name, options);
  const harPath = outputPath(`${name}.har`);
  const context = await browser.newContext({
    baseURL: run.panelURL,
    locale: "en-US",
    recordHar: { path: harPath, content: "embed" },
  });
  const pending = new Set<Promise<void>>();
  context.on("response", (response) => {
    const p = captureResponseSecrets(response);
    if (p !== undefined) {
      pending.add(p);
      void p.finally(() => pending.delete(p));
    }
  });
  context.on("page", captureWebSocketSecrets);
  await context.addInitScript(recordCspViolations);
  const consoleCsp: string[] = [];
  context.on("page", (p) => {
    p.on("console", (msg) => {
      if (msg.type() === "error" && /content security policy/i.test(msg.text())) {
        consoleCsp.push(msg.text());
      }
    });
  });

  const chunks: string[] = [];
  const nextChunk = () => outputPath(`${name}-trace-${chunks.length + 1}.zip`);
  await context.tracing.start({ title: name, snapshots: true, screenshots: false, sources: false });
  await context.tracing.startChunk({ title: name });

  const page = await context.newPage();
  const screenshots: string[] = [];
  const takeScreenshot = async (shot: string) => {
    const path = outputPath(`${name}-${shot}.png`);
    // Hidden egg variable values (SPEC-0002 D41) are masked like the enrollment command.
    const hidden = readSecrets()
      .filter((s) => s.label.startsWith("hidden-variable"))
      .map((s) => page.getByText(s.value, { exact: true }));
    await page.screenshot({
      path,
      fullPage: true,
      mask: [page.getByText(ENROLLMENT_TEXT), ...hidden],
      maskColor: "#000000",
    });
    screenshots.push(path);
  };
  const session: Session = {
    name,
    context,
    page,
    access,
    async untraced(fn) {
      const path = nextChunk();
      chunks.push(path);
      await context.tracing.stopChunk({ path });
      try {
        return await fn();
      } finally {
        await context.tracing.startChunk({ title: `${name} (continued)` });
      }
    },
    async captureSessionCookie() {
      const cookie = (await context.cookies()).find((c) => c.name === SESSION_COOKIE);
      if (cookie === undefined) {
        throw new Error(`no ${SESSION_COOKIE} cookie after login`);
      }
      registerSecret("session-cookie", cookie.value);
    },
    async screenshot(shot) {
      // Untraced: the mask locators name the hidden values, and a trace
      // would record them as the call's parameters (SPEC-0005 AC-39 scan).
      await session.untraced(() => takeScreenshot(shot));
    },
    async cspViolations() {
      const events: string[] = [];
      for (const p of context.pages()) {
        if (!p.isClosed()) {
          events.push(
            ...(await p.evaluate(
              () =>
                (window as unknown as { __halvoCspViolations?: string[] }).__halvoCspViolations ??
                [],
            )),
          );
        }
      }
      return [...events, ...consoleCsp];
    },
  };

  const close = async (failed: boolean): Promise<ClosedSession> => {
    if (failed && !page.isClosed()) {
      await session.screenshot("failure").catch(() => undefined);
    }
    await Promise.allSettled([...pending]);
    const last = nextChunk();
    chunks.push(last);
    await context.tracing.stopChunk({ path: last });
    await context.tracing.stop();
    await context.close(); // writes the HAR
    const secrets = readSecrets();
    const files = [...chunks, harPath];
    const leaks = scansHiddenValues(access)
      ? files.flatMap((file) =>
          scanFiles([file], secrets.filter(isHiddenValue), outputPath()).map((f) => {
            const secret = secrets.find((x) => x.label === f.label) as Secret;
            return `${f.label} in ${f.where} [${leakSites(file, secret).slice(0, 5).join("; ")}]`;
          }),
        )
      : [];
    for (const file of files) {
      redactFile(file, secrets);
    }
    return { files: [...files, ...screenshots], leaks };
  };
  return { session, close };
}

export const test = base.extend<Fixtures, WorkerFixtures>({
  keepServers: [[], { scope: "worker", option: true }],
  serverSweep: [
    async ({ browser, keepServers }, use) => {
      await use();
      const state = readState();
      if (!sweepsServers(state)) return;
      // Untraced and without a HAR: nothing of this context is kept.
      const context = await browser.newContext({ baseURL: state.panelURL });
      try {
        const login = await context.request.post("/api/client/auth/login", {
          headers: { Origin: state.panelURL },
          data: { identifier: state.admin.username, password: secretValue("admin-password") },
        });
        if (login.status() !== 200) {
          throw new Error(`server sweep: admin login answered ${login.status()}`);
        }
        const cookie = (await context.cookies()).find((c) => c.name === SESSION_COOKIE);
        if (cookie !== undefined) registerSecret("session-cookie", cookie.value);
        const problem = leftoverProblem(await sweepServers(context.request, state, keepServers));
        if (problem !== null) throw new Error(problem);
      } finally {
        await context.close();
      }
    },
    { scope: "worker", auto: true, timeout: 10 * 60_000 },
  ],
  // biome-ignore lint/correctness/noEmptyPattern: Playwright requires a destructuring pattern here
  run: async ({}, use) => {
    await use(readState());
  },
  openSession: async ({ browser, run }, use, testInfo) => {
    const opened: Array<{ name: string; close: (failed: boolean) => Promise<ClosedSession> }> =
      [];
    await use(async (name, options) => {
      const { session, close } = await newSession(
        browser,
        run,
        name,
        (...p) => testInfo.outputPath(...p),
        options,
      );
      opened.push({ name, close });
      return session;
    });
    const failed = testInfo.status !== testInfo.expectedStatus;
    const leaks: string[] = [];
    for (const s of opened) {
      const closed = await s.close(failed);
      leaks.push(...closed.leaks);
      for (const file of closed.files) {
        const kind = file.endsWith(".zip") ? "trace" : file.endsWith(".har") ? "har" : "screenshot";
        await testInfo.attach(`${s.name} ${kind}`, { path: file });
      }
    }
    // SPEC-0005 AC-39: fails the test after the recordings are redacted and attached.
    if (leaks.length > 0) {
      throw new Error(`hidden variable values reached a non-privileged session: ${leaks.join(", ")}`);
    }
  },
});

export { expect };

/** Logs in through the UI; the password is typed outside the trace. */
export async function login(
  session: Session,
  account: Account,
  passwordLabel: string,
): Promise<void> {
  // AC-39: an unscanned (privileged) session can only carry admin traffic.
  const refusal = loginRefusal(
    session.name,
    session.access,
    account.username,
    readState().admin.username,
  );
  if (refusal !== null) {
    throw new Error(refusal);
  }
  const { page } = session;
  await gotoThroughNetworkChange(page, routes.login);
  const form = loginForm(page);
  // TASK-0319: Chromium aborts every pending request with
  // net::ERR_NETWORK_CHANGED when the host's interfaces change (Docker adds a
  // veth or network for a server); a login page that loses its chunks that
  // way stays blank. One reload, not a longer wait, recovers it.
  try {
    await form.identifier.waitFor({ state: "visible", timeout: 20_000 });
  } catch {
    await page.reload();
  }
  await form.identifier.fill(account.username);
  await session.untraced(async () => {
    await form.password.fill(secretValue(passwordLabel));
    await form.submit.click();
    await page.waitForURL((url) => url.pathname !== routes.login, { timeout: 30_000 });
  });
  await session.captureSessionCookie();
}

/** AC-47 (E2E part): axe-core finds no violations on the current page. */
export async function expectNoAxeViolations(page: Page, where: string): Promise<void> {
  // The SPA renders after the load event; under load the check otherwise
  // runs on an empty document (axe landmark-one-main and page-has-heading-one
  // on `html`, TASK-0089 round 3, TASK-0096 round 2). Every checked page has
  // both, which axe requires anyway, so waiting for them weakens nothing.
  // An open modal hides the rest of the page from the accessibility tree,
  // so the dialog (or alert dialog) stands in for the main landmark then.
  const rendered = page
    .getByRole("main")
    .or(page.getByRole("dialog"))
    .or(page.getByRole("alertdialog"))
    .first();
  await expect(rendered, `${where}: the page rendered`).toBeVisible({ timeout: 30_000 });
  await expect(page.locator("h1").first(), `${where}: the page has its heading`).toBeAttached({
    timeout: 30_000,
  });
  // Contrast is measured at rest, not halfway through a dialog's fade-in. A
  // transition that starts during the scan (state arriving late, such as the
  // console's "Send" button fading in once its socket connects) invalidates
  // it: the page is settled and scanned again. A violation at rest stays.
  let violations: string[] = [];
  let motion: string[] = [];
  for (let attempt = 1; attempt <= AXE_ATTEMPTS; attempt++) {
    await settleAnimations(page);
    const stop = await watchMotion(page);
    const results = await new AxeBuilder({ page })
      .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"])
      .analyze();
    motion = await stop();
    violations = results.violations.map(
      (v) => `${v.id} (${v.impact ?? "?"}): ${v.nodes.map(axeNode).join(", ")}`,
    );
    if (violations.length === 0 || motion.length === 0) break;
  }
  const moving = [...new Set(motion)].join(", ");
  expect(
    violations,
    motion.length === 0
      ? `axe violations on ${where}`
      : `axe violations on ${where}, scanned in motion ${AXE_ATTEMPTS} times (${moving})`,
  ).toEqual([]);
}

/** Scans of a page that keeps changing before expectNoAxeViolations gives up. */
const AXE_ATTEMPTS = 3;

/** An axe node; a contrast failure also names its measured colours and ratio. */
function axeNode(n: { target: unknown[]; any: Array<{ data?: unknown }> }): string {
  const target = n.target.join(" ");
  const data = n.any.find((c) => c.data !== undefined && c.data !== null)?.data as
    | { fgColor?: string; bgColor?: string; contrastRatio?: number; expectedContrastRatio?: string }
    | undefined;
  if (data?.fgColor === undefined || data.contrastRatio === undefined) return target;
  const needs = data.expectedContrastRatio ?? "?";
  return `${target} [${data.fgColor} on ${data.bgColor ?? "?"}, ${data.contrastRatio}:1, needs ${needs}]`;
}
