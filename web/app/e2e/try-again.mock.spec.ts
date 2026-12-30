// TASK-0760, WCAG 2.4.3: "Try again" after a failed load, by keyboard only. The
// message stays with its button until the next try is over, a failed try leaves
// the focus there, and a success hands it to the content.
import { expect, type Page, test } from "@playwright/test";
import { MOCK_PASSWORD, RETRIED_ERROR_TIMEOUT } from "./helpers";

type Answer = "refuse" | "hold" | "pass";

interface Reads {
  answer: Answer;
  /** Requests of this read so far. */
  asked: number;
  release: () => void;
}

/** Every GET of a path that ends with `path` follows `answer`; at first the panel refuses it. */
async function steer(page: Page, path: string) {
  await page.addInitScript((end) => {
    let waiting: (() => void)[] = [];
    const reads: Reads = {
      answer: "refuse",
      asked: 0,
      release: () => {
        for (const go of waiting) go();
        waiting = [];
      },
    };
    Object.assign(window, { __reads: reads });
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const request = new Request(input, init);
      if (request.method !== "GET" || !new URL(request.url).pathname.endsWith(end)) {
        return original(request);
      }
      reads.asked += 1;
      if (reads.answer === "hold") await new Promise<void>((go) => waiting.push(go));
      if (reads.answer === "pass") return original(request);
      return new Response(JSON.stringify({ status: 500, code: "internal" }), {
        status: 500,
        headers: { "Content-Type": "application/problem+json" },
      });
    };
  }, path);
}

const asked = (page: Page) =>
  page.evaluate(() => (window as unknown as { __reads: Reads }).__reads.asked);

/** What the panel says from now on, also to a request that it holds. */
async function answer(page: Page, next: Answer) {
  await page.evaluate((value) => {
    const { __reads: reads } = window as unknown as { __reads: Reads };
    reads.answer = value;
    if (value !== "hold") reads.release();
  }, next);
}

const button = (page: Page) => page.getByRole("button", { name: /^Try(ing)? again/ });

/** From the message through a try that fails to one that succeeds. */
async function tryUntilItLoads(page: Page) {
  await expect(button(page)).toHaveText("Try again", { timeout: RETRIED_ERROR_TIMEOUT });
  const before = await asked(page);
  await answer(page, "hold");
  await button(page).focus();
  await page.keyboard.press("Enter");
  await expect(button(page)).toHaveText("Trying again…");
  await expect(button(page)).toHaveAttribute("aria-busy", "true");
  await expect(button(page)).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Enter");
  await expect(button(page)).toBeFocused();
  await expect(page.getByRole("alert")).toBeVisible();
  expect(await asked(page)).toBe(before + 1);

  await answer(page, "refuse");
  await expect(button(page)).toHaveText("Try again", { timeout: RETRIED_ERROR_TIMEOUT });
  await expect(button(page)).toBeFocused();

  await answer(page, "pass");
  await page.keyboard.press("Enter");
  await expect(button(page)).toHaveCount(0);
}

for (const [name, viewport] of [
  ["a desktop", { width: 1280, height: 720 }],
  ["a phone", { width: 320, height: 568 }],
] as const) {
  // Task: TASK-0760 AC-01
  test(`the focus goes from the message to the list, on ${name}`, async ({ page }) => {
    await page.setViewportSize(viewport);
    await steer(page, "/api/application/nodes");
    await page.goto("/admin/nodes?mock=nodes-3");
    await tryUntilItLoads(page);
    const heading = page.locator("main :is(h2, h3):focus");
    await expect(heading).toHaveText("hel-01");
    await expect(heading).toBeInViewport({ ratio: 1 });
    // The next Tab goes on from there.
    await page.keyboard.press("Tab");
    await expect(page.locator("main :focus")).toHaveCount(1);
  });
}

// Task: TASK-0760 AC-01
test("the focus goes from the message into the text of the editor", async ({ page }) => {
  await steer(page, "/fs/content");
  await page.goto(
    "/servers/srv_01jd0000000000000000000001/files/edit?path=server.properties&mock=servers",
  );
  await tryUntilItLoads(page);
  await expect(page.locator(".cm-content")).toBeFocused();
});

// Task: TASK-0760 AC-01
test("the focus stays in a dialog that could not load", async ({ page }) => {
  await steer(page, "/api/client/account/mfa");
  await page.goto("/account/api-keys?mock=servers");
  await page.getByRole("button", { name: "Delete API key Monitoring" }).focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await tryUntilItLoads(page);
  // Not on the dialog itself, which takes a lost focus back first.
  await expect(dialog.locator(":focus")).toContainText("Confirm with");
  await page.keyboard.press("Tab");
  await expect(dialog.getByRole("radio", { name: "Password" })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(dialog.locator("input[type=password]")).toBeFocused();
  await page.keyboard.insertText(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toHaveCount(0);
});

// Task: TASK-0760 AC-02
test("a reload that nobody asked for moves no focus", async ({ page }) => {
  await steer(page, "/api/application/nodes");
  await page.goto("/admin/nodes?mock=nodes-3");
  await expect(button(page)).toHaveText("Try again", { timeout: RETRIED_ERROR_TIMEOUT });
  const reconnect = () =>
    page.evaluate(() => {
      window.dispatchEvent(new Event("offline"));
      window.dispatchEvent(new Event("online"));
    });

  // It fails: the message, its button and the focus stay, also while it runs.
  await answer(page, "hold");
  await button(page).focus();
  const before = await asked(page);
  await reconnect();
  await expect.poll(() => asked(page)).toBe(before + 1);
  await expect(button(page)).toHaveText("Try again");
  await expect(button(page)).toBeFocused();

  // It succeeds while the focus is elsewhere.
  await page.keyboard.press("Shift+Tab");
  const place = await page.evaluateHandle(() => document.activeElement);
  await answer(page, "pass");
  await expect(button(page)).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "hel-01" })).toBeVisible();
  expect(await place.evaluate((element) => element === document.activeElement)).toBe(true);
});
