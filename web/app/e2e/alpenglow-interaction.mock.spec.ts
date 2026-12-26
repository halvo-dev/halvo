// Keyboard, focus and touch behaviour of the shared parts (Alpenglow round 2).
import { expect, type Page, test } from "@playwright/test";

const SERVER = "/servers/srv_01jd0000000000000000000001";

test.describe("dialog actions on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

  const order = (page: Page, slot: string) =>
    page.locator(`[data-slot=${slot}]`).evaluate((footer) => {
      const actions = [...footer.querySelectorAll<HTMLElement>("button, a")].map((element) => {
        const { x, y, height } = element.getBoundingClientRect();
        return { name: element.textContent, x, y, height };
      });
      const seen = [...actions].sort((a, b) => a.y - b.y || a.x - b.x);
      return {
        markup: actions.map((action) => action.name),
        screen: seen.map((action) => action.name),
        lowest: Math.min(...actions.map((action) => action.height)),
      };
    });

  // WCAG 2.4.3: the Tab order is the markup's, so the screen has to follow it.
  for (const { slot, path, open } of [
    { slot: "dialog-footer", path: `${SERVER}/databases`, open: "Create database" },
    { slot: "side-sheet-footer", path: `${SERVER}/schedules`, open: "Create schedule" },
    { slot: "dialog-footer", path: "/account/security", open: "Remove authenticator app" },
  ]) {
    test(`${open}: the actions stand in their Tab order`, async ({ page }) => {
      await page.goto(`${path}?mock=servers`);
      await page.getByRole("main").getByRole("button", { name: open }).first().click();
      await expect(page.locator(`[data-slot=${slot}]`)).toBeVisible();
      const { markup, screen, lowest } = await order(page, slot);
      expect(markup.length).toBeGreaterThan(1);
      expect(screen).toEqual(markup);
      expect(lowest).toBeGreaterThanOrEqual(44);
    });
  }
});

test.describe("the header", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test("keeps its controls in place while a menu is open", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const header = page.locator("header").first();
    const controls = header.getByRole("button");
    await expect(page.locator("[data-server-row]").first()).toBeVisible();
    const places = () =>
      controls.evaluateAll((buttons) =>
        buttons.map((button) => {
          const { x, y, width } = button.getBoundingClientRect();
          return [x, y, width].map((value) => Math.round(value * 10) / 10);
        }),
      );
    const before = await places();
    expect(before.length).toBeGreaterThanOrEqual(4);
    for (const trigger of [
      page.getByRole("button", { name: "More actions for Lobby" }),
      header.getByRole("button", { name: /^Notifications/ }),
      header.getByRole("button", { name: /^Theme/ }),
    ]) {
      await trigger.click();
      await expect(page.locator("[role=menu], [role=dialog]")).toBeVisible();
      expect((await places()).slice(0, before.length)).toEqual(before);
      await page.keyboard.press("Escape");
      await expect(page.locator("[role=menu], [role=dialog]")).toHaveCount(0);
    }
  });
});

test("Stop from the palette puts the focus into its confirmation", async ({ page }) => {
  await page.goto("/servers?mock=servers");
  const mine = page.getByRole("button", { name: "Mine", exact: true });
  await mine.focus();
  await page.keyboard.press("ControlOrMeta+k");
  await page.locator("[data-palette-input]").fill("stop lobby");
  await expect(page.getByRole("option", { name: /^Stop Lobby/ })).toBeVisible();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("alertdialog", { name: "Stop Lobby?" });
  await expect(dialog.getByRole("button", { name: "Cancel" })).toBeFocused();
  // The palette's own exit does not take the focus back afterwards.
  await expect(page.locator("[data-command-palette]")).toHaveCount(0);
  for (let press = 0; press < 4; press += 1) {
    await page.keyboard.press("Tab");
    await expect(dialog.locator(":focus")).toHaveCount(1);
  }
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(mine).toBeFocused();
  await expect(page).toHaveURL(/\/servers\?mock=servers$/);
});

test.describe("the quick actions over a row (WCAG 1.4.13)", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test("Escape hides them until the pointer comes back", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const row = page.locator("[data-server-row]").first();
    const actions = row.locator("[data-quick-actions-place=float]");
    await row.hover();
    await expect(actions).toHaveCSS("opacity", "1");
    await page.keyboard.press("Escape");
    await expect(actions).toHaveCSS("opacity", "0");
    await page.getByRole("heading", { level: 1 }).hover();
    await row.hover();
    await expect(actions).toHaveCSS("opacity", "1");
  });

  test("Escape moves a focus inside them to the row menu, and Tab brings them back", async ({
    page,
  }) => {
    await page.goto("/servers?mock=servers");
    const row = page.locator("[data-server-row]").first();
    const actions = row.locator("[data-quick-actions-place=float]");
    const last = actions.locator("a, button").last();
    await last.focus();
    await expect(actions).toHaveCSS("opacity", "1");
    await page.keyboard.press("Escape");
    await expect(row.locator("[data-row-menu]")).toBeFocused();
    await expect(actions).toHaveCSS("opacity", "0");
    await page.keyboard.press("Shift+Tab");
    await expect(last).toBeFocused();
    await expect(actions).toHaveCSS("opacity", "1");
  });
});

for (const colorScheme of ["dark", "light"] as const) {
  test(`a menu entry shows the keyboard's position with the ring (${colorScheme})`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto("/servers?mock=servers");
    const trigger = page.getByRole("button", { name: "More actions for Lobby" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const items = page.getByRole("menuitem");
    await expect(items.first()).toBeVisible();
    for (let index = 0; index < (await items.count()); index += 1) {
      const focused = page.locator("[role=menuitem]:focus");
      await expect(focused).toHaveCSS("outline-style", "solid");
      await expect(focused).toHaveCSS("outline-width", "2px");
      await expect(focused).toHaveCSS("opacity", "1");
      await page.keyboard.press("ArrowDown");
    }
  });
}

test("dismissing a banner keeps the focus on the page", async ({ page }) => {
  await page.goto("/admin?mock=notifications");
  const dismiss = page.locator("[data-banner-dismiss]");
  await expect(dismiss.first()).toBeVisible();
  for (let left = await dismiss.count(); left > 0; left -= 1) {
    await dismiss.first().focus();
    await page.keyboard.press("Enter");
    await expect(dismiss).toHaveCount(left - 1);
    if (left > 1) await expect(dismiss.first()).toBeFocused();
    else await expect(page.locator("main h1")).toBeFocused();
  }
});

test("a focused tab scrolls into its row", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 720 });
  await page.goto("/account?mock=servers");
  const tabs = page.locator("[data-section-tabs] a");
  await expect(tabs.first()).toBeVisible();
  await tabs.first().focus();
  for (let index = 0; index < (await tabs.count()); index += 1) {
    const hidden = await page.evaluate(() => {
      const tab = document.activeElement as HTMLElement;
      const row = tab.closest("ul")?.getBoundingClientRect();
      const box = tab.getBoundingClientRect();
      return row === undefined ? -1 : Math.max(row.left - box.left, box.right - row.right, 0);
    });
    expect(hidden).toBeLessThanOrEqual(1);
    await page.keyboard.press("Tab");
  }
});

test.describe("the sidebar in a low window", () => {
  test.use({ viewport: { width: 1280, height: 720 } });

  test("fades while the list goes on and names failed checks below it", async ({ page }) => {
    await page.goto("/admin/activity?mock=servers");
    const sidebar = page.getByRole("complementary", { name: "Sidebar" });
    const list = sidebar.locator("[data-nav-scroll]");
    const below = sidebar.locator("[data-nav-fade=bottom]");
    const failed = sidebar.locator("[data-nav-failed-checks]");
    await expect(below).toHaveAttribute("data-shown", "");
    await expect(failed).toBeInViewport({ ratio: 1 });
    await expect(failed).toHaveAccessibleName("1 check failed");
    // The shortcut stays while the list scrolls, or the list would change its height.
    await list.evaluate((box) => box.scrollTo(0, box.scrollHeight));
    await expect(sidebar.locator("[data-nav-scroll] [data-badge=health]")).toBeInViewport();
    await expect(failed).toBeInViewport({ ratio: 1 });
    await expect(below).not.toHaveAttribute("data-shown", "");
    await expect(sidebar.locator("[data-nav-fade=top]")).toHaveAttribute("data-shown", "");
    await page.emulateMedia({ forcedColors: "active" });
    // Forced colours: a line at the edge, nothing over the text.
    await expect(sidebar.locator("[data-nav-fade=top]")).toHaveCSS("height", "1px");
    // A window with room for the whole list needs neither.
    await page.setViewportSize({ width: 1280, height: 1200 });
    await expect(below).not.toHaveAttribute("data-shown", "");
    await expect(failed).toHaveCount(0);
  });

  test("the way to the failed checks ends on the health page", async ({ page }) => {
    await page.goto("/admin/activity?mock=servers");
    const sidebar = page.getByRole("complementary", { name: "Sidebar" });
    await sidebar.getByRole("link", { name: "1 check failed", exact: true }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Health" })).toBeFocused();
    // One current entry, in view with its mark; the shortcut is gone.
    await expect(sidebar.locator("[data-nav-failed-checks]")).toHaveCount(0);
    await expect(sidebar.locator("a[aria-current=page]")).toHaveCount(1);
    await expect(sidebar.locator("[data-badge=health]")).toBeInViewport({ ratio: 1 });
  });
});

test("the advanced filters stand on the line of the period on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/admin/activity?mock=servers");
  const bottom = async (name: RegExp) => {
    const box = await page.getByRole("button", { name }).boundingBox();
    return (box?.y ?? 0) + (box?.height ?? 0);
  };
  await expect(page.getByRole("button", { name: /^Advanced/ })).toBeVisible();
  expect(Math.abs((await bottom(/^Advanced/)) - (await bottom(/^Period/)))).toBeLessThanOrEqual(1);
});

test("the controls of a filter bar are 44 px high on touch", async ({ browser }) => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
  });
  const page = await context.newPage();
  await page.goto("/admin/servers?mock=servers");
  await page.getByRole("button", { name: /^Filters/ }).click();
  const heights = await page
    .locator("main search, main form, main [data-segmented]")
    .locator("select:visible, input:visible, button:visible")
    .evaluateAll((controls) => controls.map((control) => control.getBoundingClientRect().height));
  expect(heights.length).toBeGreaterThan(4);
  expect(Math.min(...heights)).toBeGreaterThanOrEqual(44);
  await context.close();
});

test.describe("with the text spacing of WCAG 1.4.12", () => {
  test.use({ viewport: { width: 1280, height: 800 }, locale: "de-DE" });

  test("the metrics of a server row stay apart", async ({ page }) => {
    await page.goto("/servers?mock=servers");
    const row = page.locator("[data-server-row]").first();
    await expect(row.locator("[data-usage=cpu]")).toContainText("400");
    await page.evaluate(() => {
      const spacing = new CSSStyleSheet();
      spacing.replaceSync(
        "* { line-height: 1.5 !important; letter-spacing: 0.12em !important; word-spacing: 0.16em !important }",
      );
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, spacing];
    });
    const edges = await row.evaluate((element) =>
      ["cpu", "memory", "disk"].map((metric) => {
        const range = document.createRange();
        range.selectNodeContents(element.querySelector(`[data-usage=${metric}]`) as Element);
        const rects = [...range.getClientRects()].filter((rect) => rect.width > 0);
        return {
          left: Math.min(...rects.map((rect) => rect.left)),
          right: Math.max(...rects.map((rect) => rect.right)),
        };
      }),
    );
    for (const [index, edge] of edges.slice(1).entries()) {
      expect(edge.left).toBeGreaterThan((edges[index]?.right ?? 0) + 4);
    }
  });
});
