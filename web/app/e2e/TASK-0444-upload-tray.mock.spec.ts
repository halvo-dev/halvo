// TASK-0444 (wow mockup 08 "Upload-Leiste"): uploads keep running in a tray
// while the person leaves the files page. The mock daemon answers uploads at
// once, so this spec holds them in the page: `XMLHttpRequest.send` of an
// upload waits for `__uploads.finish(name, ok)` and reports a fake progress
// in between. Only the test patches the transport; the app is unchanged.
import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const FILES = `${SERVER}/files?path=.&mock=servers`;
const SHOTS = process.env.TASK_0444_SHOTS;

declare global {
  interface Window {
    __uploads: {
      held: () => string[];
      progress: (name: string, fraction: number) => void;
      finish: (name: string, ok: boolean) => void;
    };
  }
}

async function holdUploads(page: Page) {
  await page.addInitScript(() => {
    const held = new Map<string, { xhr: XMLHttpRequest; body: Blob; send: () => void }>();
    const original = XMLHttpRequest.prototype.send;
    const open = XMLHttpRequest.prototype.open;
    const urls = new WeakMap<XMLHttpRequest, string>();
    XMLHttpRequest.prototype.open = function (this: XMLHttpRequest, ...args: unknown[]) {
      urls.set(this, String(args[1]));
      return (open as (...rest: unknown[]) => void).apply(this, args);
    };
    XMLHttpRequest.prototype.send = function (
      this: XMLHttpRequest,
      body?: Document | XMLHttpRequestBodyInit | null,
    ) {
      const url = urls.get(this) ?? "";
      if (!url.includes("/fs/content") || !(body instanceof Blob)) {
        original.call(this, body);
        return;
      }
      const name = new URL(url).searchParams.get("path") ?? "";
      held.set(name, { xhr: this, body, send: () => original.call(this, body) });
    };
    const abort = XMLHttpRequest.prototype.abort;
    XMLHttpRequest.prototype.abort = function (this: XMLHttpRequest) {
      for (const [name, entry] of held) {
        if (entry.xhr !== this) continue;
        // A held request was never sent, so the browser would fire nothing.
        held.delete(name);
        this.dispatchEvent(new ProgressEvent("abort"));
        return;
      }
      abort.call(this);
    };
    window.__uploads = {
      held: () => [...held.keys()],
      progress(name, fraction) {
        const entry = held.get(name);
        if (entry === undefined) return;
        const total = entry.body.size;
        entry.xhr.upload.dispatchEvent(
          new ProgressEvent("progress", {
            lengthComputable: true,
            loaded: Math.round(total * fraction),
            total,
          }),
        );
      },
      finish(name, ok) {
        const entry = held.get(name);
        if (entry === undefined) return;
        held.delete(name);
        if (ok) entry.send();
        else entry.xhr.dispatchEvent(new ProgressEvent("error"));
      },
    };
  });
}

async function startUploads(page: Page, files: { name: string; size: number }[]) {
  await page.goto(FILES);
  await expect(page.getByRole("table")).toBeVisible();
  await page.locator("input[type=file]:not([webkitdirectory])").setInputFiles(
    files.map(({ name, size }) => ({
      name,
      mimeType: "application/octet-stream",
      buffer: Buffer.alloc(size, 1),
    })),
  );
  await expect
    .poll(() => page.evaluate(() => window.__uploads.held().length))
    .toBe(Math.min(files.length, 2));
}

function tray(page: Page): Locator {
  return page.getByRole("region", { name: "Uploads" });
}

/** TASK-0458: holds the lazily loaded tray chunk until released, or fails it. */
async function trayChunk(context: BrowserContext, mode: "hold" | "fail"): Promise<() => void> {
  let release: () => void = () => undefined;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  await context.route(/\/assets\/upload-tray-[\w-]+\.js$/, async (route) => {
    if (mode === "fail") return route.abort("failed");
    await gate;
    return route.continue();
  });
  return release;
}

/** Whether the page asks before it unloads now. */
function refusesUnload(): boolean {
  const event = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(event);
  return event.defaultPrevented;
}

async function shot(page: Page, name: string, target?: Locator) {
  if (SHOTS === undefined) return;
  await waitForAnimations(page);
  await (target ?? page).screenshot({ path: `${SHOTS}/${name}.png` });
}

/** Runs the mockup's main state: three files, one done, one running, one failed. */
async function mockupState(page: Page) {
  await startUploads(page, [
    { name: "world.zip", size: 1_900_000 },
    { name: "EssentialsX.jar", size: 2_400 },
    { name: "server.properties", size: 1_200 },
  ]);
  await page.evaluate(() => {
    window.__uploads.finish("EssentialsX.jar", true);
    window.__uploads.progress("world.zip", 0.64);
  });
  await expect
    .poll(() => page.evaluate(() => window.__uploads.held()))
    .toContain("server.properties");
  await page.evaluate(() => window.__uploads.finish("server.properties", false));
  await expect(tray(page).getByText("Connection interrupted")).toBeAttached();
}

test.beforeEach(async ({ page }) => {
  await holdUploads(page);
});

test.describe("1440x900", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0444 AC-01
  test("the tray follows the person to another server page and finishes there", async ({
    page,
  }) => {
    const violations = await recordCspViolations(page);
    await page.emulateMedia({ colorScheme: "dark" });
    await mockupState(page);
    const region = tray(page);
    await expect(region.getByRole("heading")).toHaveText(/^Uploading to /);
    await expect(region.getByRole("progressbar", { name: "Overall progress" })).toHaveAttribute(
      "aria-valuenow",
      /^\d+$/,
    );

    // Leave the files page: the console is open, the upload keeps running.
    await page.getByRole("link", { name: "Overview" }).first().click();
    await expect(page.getByRole("heading", { level: 2, name: "Console" })).toBeVisible();
    await expect(region).toBeVisible();
    await expect(region.getByText("world.zip")).toBeVisible();
    const box = await region.boundingBox();
    expect(box).not.toBeNull();
    // Bottom right, 24 px from the edges, 380 px wide (mockup).
    expect(Math.round((box?.x ?? 0) + (box?.width ?? 0))).toBe(1440 - 24);
    expect(Math.round(box?.width ?? 0)).toBe(380);
    await shot(page, "1440-dark-running-console");

    // Fold into one line and back.
    await region.getByRole("button", { name: "Collapse the list" }).click();
    await expect(region.getByRole("heading")).toHaveText(/^Uploading · \d+ %$/);
    await expect(region.getByRole("list")).toBeHidden();
    await shot(page, "1440-dark-collapsed", region);
    await region.getByRole("button", { name: "Expand the list" }).click();

    // Retry the failed file, then everything finishes.
    await region.getByRole("button", { name: "Retry the upload of server.properties" }).click();
    await expect.poll(() => page.evaluate(() => window.__uploads.held().length)).toBe(2);
    await page.evaluate(() => {
      window.__uploads.finish("world.zip", true);
      window.__uploads.finish("server.properties", true);
    });
    // server.properties exists on the mock server: the choice works from any page.
    await region.getByRole("button", { name: "Replace server.properties" }).click();
    await expect
      .poll(() => page.evaluate(() => window.__uploads.held()))
      .toEqual(["server.properties"]);
    await page.evaluate(() => window.__uploads.finish("server.properties", true));
    await expect(region.getByRole("heading")).toHaveText("Upload complete: 3 files");
    await expect(page.getByRole("status").filter({ hasText: "Uploads finished" })).toHaveText(
      "Uploads finished: 3 of 3 files uploaded.",
    );
    await shot(page, "1440-dark-finished", region);
    await region.getByRole("link", { name: "Show" }).click();
    await expect(page).toHaveURL(/\/files\?path=\.$/);
    await tray(page).getByRole("button", { name: "Close" }).click();
    await expect(tray(page)).toHaveCount(0);
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  // Task: TASK-0444 AC-02
  test("leaving the server asks first: Escape stays, Keep uploading goes on", async ({ page }) => {
    await startUploads(page, [{ name: "world.zip", size: 1000 }]);
    await page.getByRole("link", { name: "Servers", exact: true }).first().click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText(/Uploads to .+ are still running/);
    await expect(dialog.getByRole("button", { name: "Stay here" })).toBeFocused();
    await expectNoAxeViolations(page);
    await shot(page, "1440-light-leave-dialog", dialog);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(page).toHaveURL(/\/files\?/);

    await page.getByRole("link", { name: "Servers", exact: true }).first().click();
    await dialog.getByRole("button", { name: "Keep uploading" }).click();
    await expect(page).toHaveURL(/\/servers$/);
    await expect(tray(page).getByRole("heading")).toHaveText(/^Uploading to /);
    await page.evaluate(() => window.__uploads.finish("world.zip", true));
    await expect(tray(page).getByRole("heading")).toHaveText("Upload complete: 1 file");
  });

  // TASK-0458 (review 0458 B1, B2, S1): the tray loads lazily, but what keeps
  // uploads safe is in the shell. These cases hold or fail the tray's chunk.
  // Task: TASK-0444 AC-02
  test("leaving while the tray still loads asks with the plain question", async ({
    context,
    page,
  }) => {
    const release = await trayChunk(context, "hold");
    await startUploads(page, [{ name: "world.zip", size: 1000 }]);
    await expect(tray(page)).toHaveCount(0);
    await page.getByRole("link", { name: "Servers", exact: true }).first().click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("Uploads are still running");
    await expect(page).toHaveURL(/\/files\?/);
    await dialog.getByRole("button", { name: "Leave anyway" }).click();
    await expect(page).toHaveURL(/\/servers$/);
    release();
    await expect(tray(page).getByRole("heading")).toHaveText(/^Uploading to /);
    expect(await page.evaluate(() => window.__uploads.held())).toEqual(["world.zip"]);
  });

  // Task: TASK-0444 AC-02
  test("without the tray's chunk, leaving still asks and stays on Cancel (B1)", async ({
    context,
    page,
  }) => {
    await trayChunk(context, "fail");
    await startUploads(page, [{ name: "world.zip", size: 1000 }]);
    await page.getByRole("link", { name: "Servers", exact: true }).first().click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("Uploads are still running");
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(page).toHaveURL(/\/files\?/);
    expect(await page.evaluate(() => window.__uploads.held())).toEqual(["world.zip"]);
  });

  // Task: TASK-0444 AC-02
  test("without the tray's chunk, the reload warning ends with the uploads (B1)", async ({
    context,
    page,
  }) => {
    await trayChunk(context, "fail");
    await startUploads(page, [{ name: "world.zip", size: 1000 }]);
    expect(await page.evaluate(refusesUnload)).toBe(true);
    await page.evaluate(() => window.__uploads.finish("world.zip", true));
    await expect.poll(() => page.evaluate(refusesUnload)).toBe(false);
  });

  for (const mode of ["hold", "fail"] as const) {
    // Task: TASK-0444 AC-02
    test(`signing out ends the uploads with the tray's chunk on ${mode} (B2)`, async ({
      context,
      page,
    }) => {
      const release = await trayChunk(context, mode);
      await startUploads(page, [{ name: "world.zip", size: 1000 }]);
      await page.getByRole("button", { name: "User menu" }).click();
      await page.getByRole("menuitem", { name: "Sign out", exact: true }).click();
      await expect(page).toHaveURL(/\/login$/);
      await expect.poll(() => page.evaluate(() => window.__uploads.held())).toEqual([]);
      release();
    });
  }

  // Task: TASK-0444 AC-02
  test("Back to a page of the same server passes while the tray loads (S1)", async ({
    context,
    page,
  }) => {
    const release = await trayChunk(context, "hold");
    await page.goto(`${SERVER}?mock=servers`);
    await page.getByRole("link", { name: "Files", exact: true }).first().click();
    await expect(page.getByRole("table")).toBeVisible();
    await page.locator("input[type=file]:not([webkitdirectory])").setInputFiles({
      name: "world.zip",
      mimeType: "application/octet-stream",
      buffer: Buffer.alloc(1000, 1),
    });
    await expect.poll(() => page.evaluate(() => window.__uploads.held().length)).toBe(1);
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`${SERVER}\\?`));
    release();
    await expect(tray(page)).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`${SERVER}\\?`));
    await expect(page.getByRole("alertdialog")).toHaveCount(0);
  });

  for (const colorScheme of ["dark", "light"] as const) {
    // Task: TASK-0444 AC-03
    test(`axe ${colorScheme} with the running tray`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await mockupState(page);
      await shot(page, `1440-${colorScheme}-running-files`);
      await expectNoAxeViolations(page);
      await page.evaluate(() => window.__uploads.finish("world.zip", true));
      await expect(tray(page).getByRole("heading")).toHaveText("1 of 3 uploads failed");
      await expectNoAxeViolations(page);
      await shot(page, `1440-${colorScheme}-failed`, tray(page));
    });
  }

  // Task: TASK-0444 AC-03
  test("keyboard: the tray's buttons, cancel asks first and returns focus", async ({ page }) => {
    await startUploads(page, [
      { name: "a.bin", size: 1000 },
      { name: "b.bin", size: 1000 },
    ]);
    const region = tray(page);
    const toggle = region.getByRole("button", { name: "Collapse the list" });
    await toggle.focus();
    await page.keyboard.press("Enter");
    await expect(region.getByRole("button", { name: "Expand the list" })).toBeFocused();
    await page.keyboard.press("Tab");
    const cancel = region.getByRole("button", { name: "Cancel all uploads" });
    await expect(cancel).toBeFocused();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("Cancel the running uploads?");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(cancel).toBeFocused();
    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Cancel uploads" }).click();
    await expect(region.getByRole("heading")).toHaveText("Uploads canceled");
  });

  // Task: TASK-0444 AC-03
  test("a control that takes focus under the tray scrolls above it (2.4.11)", async ({ page }) => {
    await startUploads(page, [{ name: "a.bin", size: 1000 }]);
    // The page leaves room under its content for the floating tray.
    const padding = await page.evaluate(
      () => getComputedStyle(document.getElementById("main") as HTMLElement).paddingBottom,
    );
    const height = (await tray(page).boundingBox())?.height ?? 0;
    expect(Number.parseFloat(padding)).toBeGreaterThanOrEqual(height + 48);
    // Focus every focusable control of the page; none ends up under the tray.
    const hidden = await page.evaluate(() => {
      const trayBox = document.querySelector("[data-upload-tray]")?.getBoundingClientRect();
      if (trayBox === undefined) return ["no tray"];
      const covered: string[] = [];
      for (const element of document.querySelectorAll<HTMLElement>(
        "#main a[href], #main button, #main input",
      )) {
        if (element.closest("[data-upload-tray]") !== null || element.offsetParent === null)
          continue;
        element.focus();
        const own = element.getBoundingClientRect();
        const box =
          document.querySelector("[data-upload-tray]")?.getBoundingClientRect() ?? trayBox;
        const overlap =
          own.bottom > box.top &&
          own.top < box.bottom &&
          own.right > box.left &&
          own.left < box.right;
        if (overlap && document.activeElement === element)
          covered.push(element.outerHTML.slice(0, 80));
      }
      return covered;
    });
    expect(hidden).toEqual([]);
  });

  // Task: TASK-0444 AC-02
  test("closing the tab while uploads run asks first", async ({ page }) => {
    await startUploads(page, [{ name: "a.bin", size: 1000 }]);
    // beforeunload needs a user gesture on the page first.
    await tray(page).getByRole("button", { name: "Collapse the list" }).click();
    const dialog = page.waitForEvent("dialog");
    await page.close({ runBeforeUnload: true });
    const prompt = await dialog;
    expect(prompt.type()).toBe("beforeunload");
    await prompt.dismiss();
  });

  // Task: TASK-0444 AC-03
  test("reduced motion: the progress lines do not animate", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await startUploads(page, [{ name: "a.bin", size: 1000 }]);
    const [transition, animation] = await tray(page)
      .locator("[role=progressbar] > div")
      .evaluate((element) => [
        getComputedStyle(element).transitionDuration,
        getComputedStyle(element.closest("[data-upload-tray]") as Element).animationName,
      ]);
    // The global reduced-motion rule leaves 0.01 ms at most.
    expect(Number.parseFloat(transition ?? "")).toBeLessThan(0.001);
    expect(animation).toBe("none");
  });
});

for (const width of [390, 320]) {
  test.describe(`${width}px`, () => {
    test.use({ viewport: { width, height: 844 } });

    // Task: TASK-0444 AC-03
    test("the tray sits in the page flow and never covers the console command field", async ({
      page,
    }) => {
      await page.emulateMedia({ colorScheme: "dark" });
      await mockupState(page);
      const region = tray(page);
      // Phones open the tray folded.
      await expect(region.getByRole("button", { name: "Expand the list" })).toBeVisible();
      await page.getByRole("link", { name: "Overview" }).first().click();
      const field = page.getByRole("textbox", { name: "Console command" });
      await field.scrollIntoViewIfNeeded();
      await field.focus();
      const [fieldBox, trayBox] = await Promise.all([field.boundingBox(), region.boundingBox()]);
      expect(fieldBox).not.toBeNull();
      expect(trayBox).not.toBeNull();
      if (fieldBox !== null && trayBox !== null) {
        const overlaps =
          fieldBox.y < trayBox.y + trayBox.height && fieldBox.y + fieldBox.height > trayBox.y;
        expect(overlaps).toBe(false);
      }
      await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }));
      await expectNoHorizontalScroll(page);
      await shot(page, `${width}-dark-console`);
      await region.getByRole("button", { name: "Expand the list" }).click();
      await shot(page, `${width}-dark-expanded`, region);
      for (const colorScheme of ["dark", "light"] as const) {
        await page.emulateMedia({ colorScheme });
        await expectNoAxeViolations(page);
      }
      await expectNoHorizontalScroll(page);
    });
  });
}
