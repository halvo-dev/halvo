// TASK-0609: the console of a server owner on a real server.
//
// What only the real stack shows: what the server's process prints (a
// progress bar with carriage returns, addresses) arrives through Docker, the
// daemon and the panel's CSP as the owner is meant to see it; the lines are
// there again after a reload and for a second browser; the live values come
// every second and count what the process really writes; and the daemon
// reads its log only to the token made for it. The console's own limits,
// reconnects and permissions are core-*.spec.ts and auth-revocation.spec.ts.

import { readFile } from "node:fs/promises";
import type { Page } from "@playwright/test";
import { filesToken, fsFetch, q } from "../harness/files.ts";
import { expect, expectNoAxeViolations, test } from "../harness/fixtures.ts";
import { consoleProbe } from "../harness/scheddb.ts";
import { consoleInput, consoleReady, routes } from "../harness/ui.ts";
import {
  adminSession,
  answer,
  cleanUp,
  consoleLines,
  consoleLogToken,
  inviteSubuser,
  ownerSession,
  readConsoleLog,
  readyServer,
  type Schemas,
  startServer,
  subuserSession,
  url,
  watchCsp,
} from "../tools/parity-v1/stack.ts";

const MAP = "https://map.example.org/overworld";
const servers: string[] = [];
let id = "";

const output = (page: Page) => page.getByRole("region", { name: "Console output" });

async function send(page: Page, line: string): Promise<void> {
  await consoleInput(page).fill(line);
  await consoleInput(page).press("Enter");
}

/** Clicks the middle of `text` in the terminal; xterm redraws its rows, so both in one try. */
async function clickText(page: Page, text: string): Promise<void> {
  const cells = page.locator(".halvo-terminal .xterm-rows span").filter({ hasText: text });
  let point = { x: 0, y: 0 };
  await expect(async () => {
    const box = await cells.last().boundingBox({ timeout: 1000 });
    expect(box?.width ?? 0).toBeGreaterThan(0);
    if (box !== null) point = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  }).toPass({ timeout: 10_000 });
  await page.mouse.move(point.x, point.y);
  await page.mouse.click(point.x, point.y);
}

test.beforeAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-console-setup-admin");
  const owner = await ownerSession(openSession, "owner-console-setup");
  id = await readyServer(admin, "parity-console");
  servers.push(id);
  const token = await filesToken(owner.page, url(), id, "write");
  for (const [path, body] of [
    ["progress.txt", "Preparing world: 5%\rPreparing world: 57%\rPreparing world: 100%\n"],
    ["links.txt", `Live map: ${MAP}\nNo link: javascript:alert(document.domain)\n`],
  ] as const) {
    const res = await fsFetch(token, `/content?path=${q(path)}&mode=create`, {
      method: "PUT",
      headers: { "Content-Type": "application/octet-stream" },
      body,
    });
    expect(res.status, `write ${path}`).toBe(201);
  }
  await startServer(owner, id);
});

test.afterAll(async ({ openSession }) => {
  await cleanUp(await adminSession(openSession, "owner-console-clean"), {
    servers,
  });
});

test("progress, links and the lines after a reload, a download and in a second browser", async ({
  openSession,
}) => {
  const owner = await ownerSession(openSession, "owner-console-view");
  const violations = await watchCsp(owner);
  const page = owner.page;
  await page.goto(routes.server(id));
  await consoleReady(page);

  await test.step("a progress bar stays one line and shows its last state", async () => {
    await send(page, "cat progress.txt");
    const lines = output(page).getByRole("list").getByRole("listitem");
    await expect(lines.filter({ hasText: "Preparing world: 100%" })).toHaveCount(1);
    await expect(lines.filter({ hasText: "Preparing world" })).toHaveCount(1);
    await expect(output(page)).not.toContainText("57%");
  });

  await test.step("a web address opens a new tab that knows nothing of the panel", async () => {
    await owner.context.route("https://map.example.org/**", (route) =>
      route.fulfill({
        contentType: "text/html",
        body: "<title>Map</title><p>map</p>",
      }),
    );
    await send(page, "cat links.txt");
    await expect(output(page)).toContainText("javascript:alert");
    const opened: string[] = [];
    owner.context.on("page", (other) => opened.push(other.url()));
    await clickText(page, "javascript:alert");
    const [map] = await Promise.all([owner.context.waitForEvent("page"), clickText(page, MAP)]);
    await map.waitForLoadState();
    expect(map.url()).toBe(MAP);
    expect(await map.evaluate(() => [window.opener === null, document.referrer])).toEqual([
      true,
      "",
    ]);
    expect(opened, "only the web address opened a tab").toHaveLength(1);
    await map.close();
  });

  await test.step("after a reload the lines and the typed commands are there again", async () => {
    await page.reload();
    await consoleReady(page);
    await expect(output(page)).toContainText("Preparing world: 100%");
    await expect(output(page)).toContainText(MAP);
    await consoleInput(page).press("ArrowUp");
    await expect(consoleInput(page)).toHaveValue("cat links.txt");
    await consoleInput(page).press("ArrowUp");
    await expect(consoleInput(page)).toHaveValue("cat progress.txt");
    await consoleInput(page).fill("");
  });

  await test.step("the download holds the same lines as plain text", async () => {
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      page.getByRole("button", { name: "Download", exact: true }).click(),
    ]);
    const text = await readFile(await download.path(), "utf8");
    expect(text).toContain("echo: cat progress.txt\nPreparing world: 100%\n");
    expect(text).toContain(`Live map: ${MAP}\n`);
  });

  await expectNoAxeViolations(page, "the console with real output");
  expect(await violations()).toEqual([]);

  await test.step("another browser of the owner sees them too, without the typed commands", async () => {
    const second = await ownerSession(openSession, "owner-console-second");
    await second.page.goto(routes.server(id));
    await consoleReady(second.page);
    await expect(output(second.page)).toContainText("Preparing world: 100%");
    await consoleInput(second.page).press("ArrowUp");
    await expect(consoleInput(second.page)).toHaveValue("");
  });
});

test("live values come every second and count what the server writes", async ({ openSession }) => {
  const owner = await ownerSession(openSession, "owner-console-stats");
  const page = owner.page;
  interface Sample {
    at: number;
    written: number | undefined;
  }
  const samples: Sample[] = [];
  page.on("websocket", (ws) => {
    ws.on("framereceived", ({ payload }) => {
      if (typeof payload !== "string" || !payload.includes('"stats"')) return;
      const m = JSON.parse(payload) as {
        type: string;
        sampled_at: string;
        block_io?: { write_bytes: number };
      };
      if (m.type !== "stats") return;
      samples.push({
        at: Date.parse(m.sampled_at),
        written: m.block_io?.write_bytes,
      });
    });
  });
  await page.goto(routes.server(id));
  await consoleReady(page);

  await test.step("one sample a second, by the node's own clock", async () => {
    await expect
      .poll(() => samples.length, { message: "seven samples", timeout: 30_000 })
      .toBeGreaterThanOrEqual(7);
    const gaps = samples
      .slice(1)
      .map((s, i) => s.at - (samples[i] as Sample).at)
      .sort((a, b) => a - b);
    // The middle one: a busy machine may delay a single sample.
    const middle = gaps[Math.floor(gaps.length / 2)] as number;
    expect(middle, `gaps ${gaps.join(", ")} ms`).toBeGreaterThan(500);
    expect(middle, `gaps ${gaps.join(", ")} ms`).toBeLessThan(2000);
  });

  await test.step("64 MiB written by the server appear in its counter and on the page", async () => {
    const before = samples.at(-1)?.written;
    expect(before, "the node reports block I/O").toBeDefined();
    // Read while the rate is above zero: it is back at 0 a moment later.
    const shown = page
      .locator('[data-rate="write"]')
      .filter({ hasText: /[1-9][\d.,]* [KMG]iB\/s/ })
      .waitFor({ state: "visible", timeout: 60_000 });
    await send(page, "write blob.bin 64");
    await shown;
    await expect
      .poll(() => (samples.at(-1)?.written ?? 0) - (before as number), {
        message: "bytes written since",
        timeout: 60_000,
      })
      .toBeGreaterThanOrEqual(64 * 1024 * 1024);
  });
});

test("the console log over HTTP answers only its own token", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-console-log-admin");
  const owner = await ownerSession(openSession, "owner-console-log");
  for (const line of ["one", "two", "three"]) {
    await consoleProbe(owner.page, id, `tail ${line}`, new RegExp(`^echo: tail ${line}$`));
  }
  const { log_url: logURL, token } = await consoleLogToken(owner, id);

  await test.step("the last lines, in order and at most a hundred", async () => {
    const tail = (await readConsoleLog(logURL, token, 1)).lines.map((l) => l.trimEnd());
    expect(tail).toEqual(["echo: tail three"]);
    const all = (await consoleLines(owner, id)).filter((l) => l.startsWith("echo: tail "));
    expect(all).toEqual(["echo: tail one", "echo: tail two", "echo: tail three"]);
    expect((await readConsoleLog(logURL, token, 101)).status).toBe(422);
  });

  await test.step("no other token opens the log, and this one opens nothing else", async () => {
    const files = await filesToken(owner.page, url(), id, "read");
    const consoleToken = await owner.page.request.post(`/api/client/servers/${id}/console-token`, {
      headers: { Origin: url() },
    });
    expect(consoleToken.status()).toBe(200);
    const socket = (await consoleToken.json()) as Schemas["ConsoleToken"];
    for (const [name, wrong] of [
      ["files token", files.token],
      ["console token", socket.token],
    ] as const) {
      const refused = await readConsoleLog(logURL, wrong);
      expect([401, 403], `${name}: ${refused.status} ${refused.code}`).toContain(refused.status);
      expect(refused.lines).toEqual([]);
    }
    const listing = await fsFetch({ ...files, token }, "/entries?path=.");
    expect([401, 403]).toContain(listing.status);
  });

  await test.step("another server's log stays closed to it", async () => {
    const other = await readyServer(admin, "parity-console-other");
    servers.push(other);
    const refused = await readConsoleLog(logURL.replace(id, other), token);
    expect([401, 403, 404]).toContain(refused.status);
    expect(refused.lines).toEqual([]);
  });

  await test.step("a subuser without the console gets no token", async () => {
    await inviteSubuser(owner, id, ["server.files.read"]);
    const subuser = await subuserSession(openSession, "owner-console-log-subuser");
    expect(
      await answer(subuser, "POST", `/api/client/servers/${id}/console-log-token`),
    ).toMatchObject({ status: 404, code: "not_found" }); // as for a server they cannot see
  });
});
