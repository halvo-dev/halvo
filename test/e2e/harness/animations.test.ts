// Unit tests of settleAnimations (node --test, headless Chromium against
// static markup, no stack; TASK-0038).

import assert from "node:assert/strict";
import { after, before, describe, it } from "node:test";
import { type Browser, chromium, type Page } from "@playwright/test";
import { settleAnimations } from "./animations.ts";

const PAGE = `
  <style>
    @keyframes enter { from { opacity: 0 } to { opacity: 1 } }
    @keyframes spin { to { rotate: 360deg } }
    #dialog { animation: enter 400ms linear; }
    #spinner { animation: spin 1s linear infinite; width: 10px; height: 10px; }
  </style>
  <div id="spinner"></div>`;

let browser: Browser;
let page: Page;
before(async () => {
  browser = await chromium.launch();
  page = await (await browser.newContext()).newPage();
});
after(async () => {
  await browser?.close();
});

const opacity = () =>
  page.evaluate(() => getComputedStyle(document.getElementById("dialog") as Element).opacity);

describe("settleAnimations", () => {
  it("waits for a fade-in to end and not for an infinite spinner", async () => {
    await page.setContent(PAGE);
    await page.evaluate(() => {
      const dialog = document.createElement("div");
      dialog.id = "dialog";
      dialog.textContent = "changed elsewhere";
      document.body.append(dialog);
    });
    assert.notEqual(await opacity(), "1", "the fade-in is still running");
    const started = Date.now();
    await settleAnimations(page);
    assert.equal(await opacity(), "1");
    assert.ok(Date.now() - started < 2_000, "the infinite spinner was not waited for");
  });

  it("gives up on a paused animation after the timeout", async () => {
    await page.setContent(PAGE);
    await page.evaluate(() => {
      const dialog = document.createElement("div");
      dialog.id = "dialog";
      document.body.append(dialog);
      for (const a of dialog.getAnimations()) {
        a.pause();
      }
    });
    const started = Date.now();
    await settleAnimations(page, 300);
    assert.ok(Date.now() - started >= 300);
  });
});

describe("expectNoAxeViolations", () => {
  it("scans a fading-in dialog at rest, where its contrast is full", async () => {
    const { expectNoAxeViolations } = await import("./fixtures.ts");
    await page.setContent(`<!doctype html><html lang="en"><head><title>Editor</title>
      <style>
        @keyframes enter { from { opacity: 0 } to { opacity: 1 } }
        [role=alertdialog] { animation: enter 1500ms linear; background: #fff; color: #555; }
      </style></head>
      <body><main><h1>Editor</h1></main></body></html>`);
    await page.evaluate(() => {
      const dialog = document.createElement("div");
      dialog.setAttribute("role", "alertdialog");
      dialog.setAttribute("aria-label", "Conflict");
      dialog.textContent = "Someone changed the file since you opened it.";
      document.querySelector("main")?.append(dialog);
    });
    // Mid-fade, where the measured contrast of #555 on white is below 4.5:1.
    await page.waitForFunction(
      () => Number(getComputedStyle(document.querySelector("[role=alertdialog]") as Element).opacity) >= 0.3,
    );
    await expectNoAxeViolations(page, "fading-in dialog");
  });

  // The console's "Send" button: disabled (exempt from contrast) at 50 %
  // opacity until the socket connects, then enabled with an opacity
  // transition. Enabling it once axe is injected starts the fade during the
  // scan, which measured it at about half contrast (M5 gate, resources-pages).
  const LATE_BUTTON = `<!doctype html><html lang="en"><head><title>Server</title>
    <style>
      button { background: #222; color: #fff; transition: opacity 1500ms linear; }
      button:disabled { opacity: 0.2; }
    </style></head>
    <body><main><h1>Server</h1><form><button type="submit" disabled>Send</button></form></main>
    <script>
      const timer = setInterval(() => {
        if (window.axe === undefined) return;
        clearInterval(timer);
        document.querySelector("button").disabled = false;
      }, 1);
    </script></body></html>`;

  it("rescans when a transition starts during the scan, and the button fades in under axe", async () => {
    const { default: AxeBuilder } = await import("@axe-core/playwright");
    const { expectNoAxeViolations } = await import("./fixtures.ts");
    // A fresh page each: setContent keeps the window, and with it window.axe.
    const fresh = async () => {
      const p = await (await browser.newContext()).newPage();
      await p.setContent(LATE_BUTTON);
      return p;
    };
    const once = await fresh();
    const raced = await new AxeBuilder({ page: once }).withTags(["wcag2aa"]).analyze();
    assert.deepEqual(
      raced.violations.map((v) => v.id),
      ["color-contrast"],
      "a single scan measures the button mid-fade",
    );
    const checked = await fresh();
    const started = Date.now();
    await expectNoAxeViolations(checked, "late console button");
    assert.ok(Date.now() - started >= 1_000, "the rescan waited for the fade-in to end");
  });

  it("still fails a button that lacks contrast at rest", async () => {
    const { expectNoAxeViolations } = await import("./fixtures.ts");
    await page.setContent(`<!doctype html><html lang="en"><head><title>Server</title>
      <style>button { background: #fff; color: #bbb; }</style></head>
      <body><main><h1>Server</h1><form><button type="submit">Send</button></form></main></body></html>`);
    await assert.rejects(
      expectNoAxeViolations(page, "pale button"),
      /color-contrast \(serious\): button \[#bbbbbb on #ffffff, 1\.91:1, needs 4\.5:1\]/,
    );
  });
});
