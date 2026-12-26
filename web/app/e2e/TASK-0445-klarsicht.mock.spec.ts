import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
  waitForAnimations,
} from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVERS = "/servers?mock=servers";
const OVERVIEW = "/servers/srv_01jd0000000000000000000001?mock=servers";
const EDITOR = "/servers/srv_01jd0000000000000000000001/files/edit?path=ops.json&mock=servers";
const shots = process.env.HALVO_KLARSICHT_SHOTS;

test.use({ locale: "de-DE", trace: "off", video: "off" });

async function openTheme(page: Page) {
  const trigger = page.getByRole("button", { name: "Farbschema", exact: true });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const contrast = page.getByRole("menuitemcheckbox", { name: /Hoher Kontrast/ });
  await expect(contrast).toBeVisible();
  return contrast;
}

async function toggleContrast(page: Page) {
  const contrast = await openTheme(page);
  await contrast.focus();
  await page.keyboard.press("Space");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", { name: "Farbschema", exact: true })).toBeFocused();
  await waitForAnimations(page);
}

/** Compare the applied geometry and motion, independent of CSS file order. */
async function geometryAndMotion(page: Page) {
  return page.locator("body, header, main, h1, [data-slot=button]").evaluateAll((elements) => {
    const properties = [
      "font-size",
      "font-weight",
      "letter-spacing",
      "word-spacing",
      "line-height",
      "padding",
      "margin",
      "border-width",
      "animation-name",
      "animation-duration",
      "animation-delay",
      "animation-iteration-count",
      "transition-property",
      "transition-duration",
      "transition-delay",
    ];
    return elements.map((element) => {
      const style = getComputedStyle(element);
      return properties.map((property) => style.getPropertyValue(property));
    });
  });
}

/** The stroke width relative to the font size, and whether it paints in the text colour. */
async function textStroke(target: Locator) {
  return target.evaluate((element) => {
    const style = getComputedStyle(element);
    const width = Number.parseFloat(style.getPropertyValue("-webkit-text-stroke-width"));
    const ratio = Math.round((width / Number.parseFloat(style.fontSize)) * 1000) / 1000;
    return {
      ratio,
      currentColor: style.getPropertyValue("-webkit-text-stroke-color") === style.color,
    };
  });
}

/** Every box on the page, rounded to 1/100 px, in document order. */
async function boxes(page: Page) {
  return page.evaluate(() =>
    [...document.querySelectorAll("body *")].map((element) => {
      const box = element.getBoundingClientRect();
      return [box.x, box.y, box.width, box.height].map((value) => Math.round(value * 100) / 100);
    }),
  );
}

/** The mock list with its data, not its loading state: the summary counts,
 * the three server rows and the activity rail. */
async function expectServerListLoaded(page: Page) {
  const summary = page.getByRole("region", { name: "Zusammenfassung" });
  await expect(summary).toBeVisible();
  await expect(summary.locator("dd").first()).toHaveText("1");
  await expect(page.locator("[data-server-row]")).toHaveCount(3);
  await expect(page.getByRole("link", { name: "Lobby", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Letzte Aktivität" })).toBeVisible();
  await expect(page.locator("main [aria-busy=true]")).toHaveCount(0);
}

/** Wait until the page stops growing: the list, the summary and the activity
 * rail load in separate requests, so under load the first frame after the
 * heading can still be short (TASK-0464 saw 1566 instead of 1838 px). */
async function settledLayout(page: Page) {
  let previous = "";
  await expect
    .poll(
      async () => {
        const current = JSON.stringify(await boxes(page));
        const stable = current === previous;
        previous = current;
        return stable;
      },
      { intervals: [250], timeout: 15_000 },
    )
    .toBe(true);
}

async function layout(page: Page) {
  return page.evaluate(() => {
    const main = document.querySelector("main")?.getBoundingClientRect();
    return {
      ratio: document.documentElement.scrollHeight / window.innerHeight,
      main: main === undefined ? null : [main.x, main.y, main.width, main.height],
    };
  });
}

/** Composite the real shadow styles over the editor and active line, then
 * check every syntax foreground present in the document against that paint. */
async function editorPaint(page: Page, selector: string, normalOpacity?: number) {
  return page.evaluate(
    ({ selector, normalOpacity }) => {
      const root = document.querySelector('[data-testid="code-editor-host"]')?.shadowRoot;
      const editor = root?.querySelector(".cm-editor");
      const content = root?.querySelector(".cm-content");
      const target = root?.querySelector(selector);
      if (root == null || editor == null || content == null || target == null) {
        throw new Error(`Missing editor paint target: ${selector}`);
      }
      const canvas = document.createElement("canvas");
      canvas.width = canvas.height = 1;
      const context = canvas.getContext("2d");
      if (context === null) throw new Error("2D color compositor unavailable");
      const pixel = () => [...context.getImageData(0, 0, 1, 1).data].slice(0, 3);
      const paint = (color: string) => {
        context.fillStyle = color;
        context.fillRect(0, 0, 1, 1);
      };
      const line = target.closest(".cm-line") ?? root.querySelector(".cm-activeLine");
      const background = getComputedStyle(target).backgroundColor;
      paint(getComputedStyle(editor).backgroundColor);
      if (line !== null) paint(getComputedStyle(line).backgroundColor);
      paint(background);
      const painted = pixel();
      const luminance = (rgb: number[]) =>
        rgb.reduce((sum, channel, index) => {
          const value = channel / 255;
          const linear = value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
          return sum + linear * ([0.2126, 0.7152, 0.0722][index] ?? 0);
        }, 0);
      const foregrounds = new Set(
        [content, ...content.querySelectorAll(".cm-line span")].map(
          (element) => getComputedStyle(element).color,
        ),
      );
      const ratios = [...foregrounds].map((foreground) => {
        context.clearRect(0, 0, 1, 1);
        paint(foreground);
        const [lo, hi] = [luminance(pixel()), luminance(painted)].sort((a, b) => a - b);
        if (lo === undefined || hi === undefined) throw new Error("Missing luminance");
        return (hi + 0.05) / (lo + 0.05);
      });
      let unchanged = true;
      if (normalOpacity !== undefined) {
        // These are the canonical theme's original percentages, not the new tokens.
        const probe = document.createElement("span");
        probe.style.backgroundColor = `color-mix(in oklch, var(--ring) ${normalOpacity}%, transparent)`;
        root.append(probe);
        unchanged = getComputedStyle(probe).backgroundColor === background;
        probe.remove();
      }
      return { background, painted, minimum: Math.min(...ratios), unchanged };
    },
    { selector, normalOpacity },
  );
}

async function prepareEditor(page: Page) {
  await page.goto(EDITOR);
  const content = page.locator(".cm-content");
  await expect(content).toBeVisible();
  await content.focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.insertText('{"needle":"needle","other":[1,2]}');
  return content;
}

async function editorHighlights(page: Page, klarsicht: boolean) {
  const measure = async (label: string, selector: string, opacity: number) => {
    await expect(page.locator(selector).first()).toBeVisible();
    const result = await editorPaint(page, selector, klarsicht ? undefined : opacity);
    console.log(`Editor ${label}: ${JSON.stringify(result)}`);
    if (klarsicht) expect(result.minimum).toBeGreaterThanOrEqual(7);
    else expect(result.unchanged).toBe(true);
  };
  await page.keyboard.press("ControlOrMeta+Home");
  await page.keyboard.press("ArrowRight");
  await measure("bracket", ".cm-matchingBracket", 30);
  await page.keyboard.press("ControlOrMeta+Home");
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  for (let index = 0; index < 6; index += 1) await page.keyboard.press("Shift+ArrowRight");
  await measure("selection", ".cm-selectionBackground", 35);
  await measure("selection match", ".cm-selectionMatch", 20);
  await page.keyboard.press("ControlOrMeta+f");
  const search = page.locator('.cm-search input[name="search"]');
  await search.fill("needle");
  // CodeMirror commits on keyup/change; fill alone emits only input.
  await search.press("ArrowRight");
  await measure("search match", ".cm-searchMatch:not(.cm-searchMatch-selected)", 25);
  await search.press("Enter");
  await measure("selected search match", ".cm-searchMatch-selected", 45);
  return search;
}

for (const colorScheme of ["dark", "light"] as const) {
  test.describe(`${colorScheme} width sweep`, () => {
    test.use({ colorScheme, viewport: { width: 1280, height: 800 } });

    // Task: TASK-0445 AC-03
    // Task: TASK-0464 AC-03
    // Text re-wraps near some widths only (TASK-0464 found 1260 and 330 among
    // 14 widths with weight steps), so every 10 px from 320 to 1600 counts.
    test("Klarsicht keeps every box at every width from 320 to 1600 px", async ({ page }) => {
      test.setTimeout(180_000);
      await page.goto(SERVERS);
      await expect(
        page.getByRole("heading", { level: 1, name: "Server", exact: true }),
      ).toBeVisible();
      await waitForAnimations(page);
      await page.evaluate(() => document.fonts.ready);
      await expectServerListLoaded(page);
      await settledLayout(page);
      const settle = (klarsicht: boolean) =>
        page.evaluate(
          (on) =>
            new Promise((resolve) => {
              document.documentElement.classList.toggle("klarsicht", on);
              requestAnimationFrame(() => requestAnimationFrame(resolve));
            }),
          klarsicht,
        );
      const changed: number[] = [];
      for (let width = 320; width <= 1600; width += 10) {
        await page.setViewportSize({ width, height: 800 });
        await settle(false);
        const normal = await boxes(page);
        await settle(true);
        const klarsicht = await boxes(page);
        if (JSON.stringify(klarsicht) !== JSON.stringify(normal)) changed.push(width);
      }
      await settle(false);
      expect(changed, "widths at which Klarsicht moved or resized a box").toEqual([]);
    });
  });

  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 1280, height: 800 },
    { width: 390, height: 844 },
    { width: 320, height: 640 },
  ]) {
    test.describe(`${colorScheme} ${viewport.width}`, () => {
      test.use({ colorScheme, viewport });

      // Task: TASK-0445 AC-01
      // Task: TASK-0445 AC-02
      // Task: TASK-0445 AC-03
      // Task: TASK-0445 AC-04
      test("keyboard toggle, stable layout, focus, axe and persistent choice", async ({ page }) => {
        const violations = await recordCspViolations(page);
        await page.goto(SERVERS);
        await expect(
          page.getByRole("heading", { level: 1, name: "Server", exact: true }),
        ).toBeVisible();
        await waitForAnimations(page);
        await page.evaluate(() => document.fonts.ready);
        await expectServerListLoaded(page);
        await settledLayout(page);
        const before = await layout(page);
        const appliedBefore = await geometryAndMotion(page);
        await page.evaluate(() => {
          const shifts: number[] = [];
          Object.defineProperty(window, "__task0445Shifts", { value: shifts });
          new PerformanceObserver((list) => {
            for (const entry of list.getEntries()) {
              // Include user-triggered shifts too: switching must keep its geometry.
              if ("value" in entry && typeof entry.value === "number") shifts.push(entry.value);
            }
          }).observe({ type: "layout-shift" });
        });

        await toggleContrast(page);
        await page.evaluate(
          () =>
            new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
        );
        const shift = await page.evaluate(() =>
          (window as unknown as { __task0445Shifts: number[] }).__task0445Shifts.reduce(
            (total, value) => total + value,
            0,
          ),
        );
        await expect(page.locator("html")).toHaveClass(/klarsicht/);
        const after = await layout(page);
        expect(after).toEqual(before);
        expect(await geometryAndMotion(page)).toEqual(appliedBefore);
        expect(shift).toBe(0);
        const trigger = page.getByRole("button", { name: "Farbschema", exact: true });
        await expect(trigger).toHaveCSS("outline-width", "3px");
        await expect(trigger).toHaveCSS("outline-style", "solid");
        // Task: TASK-0464 AC-02
        // Heavier strokes instead of heavier weights: weights stay, every text
        // gets a currentColor stroke of 0.01em of its own size.
        for (const [target, weight] of [
          [page.locator("body"), "400"],
          [page.getByRole("heading", { level: 1 }), "650"],
          [page.getByRole("link", { name: "Server anlegen", exact: true }), "600"],
        ] as const) {
          await expect(target).toHaveCSS("font-weight", weight);
          expect(await textStroke(target)).toEqual({ ratio: 0.01, currentColor: true });
        }
        await expectNoHorizontalScroll(page);
        await expectNoAxeViolations(page);

        const contrast = await openTheme(page);
        await expect(contrast).toHaveAttribute("aria-checked", "true");
        await contrast.focus();
        await expect(contrast).toHaveCSS("outline-width", "3px");
        await expect(contrast).toHaveCSS("outline-offset", "-3px");
        await expectNoHorizontalScroll(page);
        await expectNoAxeViolationsWithOpenMenu(page);
        if (shots !== undefined && viewport.width !== 1280) {
          await page.screenshot({ path: `${shots}/${colorScheme}-${viewport.width}-menu.png` });
        }
        await page.keyboard.press("Escape");
        if (shots !== undefined && viewport.width !== 1280) {
          await page.screenshot({ path: `${shots}/${colorScheme}-${viewport.width}-servers.png` });
        }
        const primary = page.getByRole("link", { name: "Server anlegen", exact: true });
        const restingColor = await primary.evaluate(
          (element) => getComputedStyle(element).backgroundColor,
        );
        await primary.hover();
        await expect(primary).toHaveCSS("outline-width", "2px");
        await expect(primary).toHaveCSS("outline-style", "solid");
        await expect(primary).toHaveCSS("outline-offset", "-3px");
        await expect(primary).not.toHaveCSS("background-color", restingColor);
        expect(
          await primary.evaluate((element) => {
            const style = getComputedStyle(element);
            return style.outlineColor === style.color;
          }),
        ).toBe(true);
        if (shots !== undefined && viewport.width === 390) {
          await page.screenshot({ path: `${shots}/${colorScheme}-390-primary-hover.png` });
        }
        await page.mouse.move(0, 0);
        const skip = page.getByRole("link", { name: "Zum Hauptinhalt springen", exact: true });
        await skip.focus();
        await page.keyboard.press("Enter");
        await expect(page.locator("#main")).toBeFocused();
        await expect(page.locator("#main")).toHaveCSS("outline-style", "none");
        if (shots !== undefined && viewport.width === 390) {
          await page.screenshot({ path: `${shots}/${colorScheme}-390-skip-main.png` });
        }
        const heading = page.getByRole("heading", { level: 1 });
        await heading.focus();
        await expect(heading).toHaveCSS("text-decoration-line", "underline");
        await expect(heading).toHaveCSS("text-decoration-thickness", "3px");

        console.log(
          `Klarsicht ${colorScheme} ${viewport.width} layout: ${JSON.stringify({ before, after, shift })}`,
        );

        await page.reload();
        await expect(page.locator("html")).toHaveClass(/klarsicht/);
        expect(await page.evaluate(() => localStorage.getItem("halvo.contrast"))).toBe("more");
        expect(unexpectedCspViolations(await violations())).toEqual([]);
      });
    });
  }

  test.describe(`${colorScheme} reduced motion and console`, () => {
    test.use({
      colorScheme,
      viewport: { width: 390, height: 844 },
      reducedMotion: "reduce",
      contrast: "more",
    });

    // Task: TASK-0445 AC-01
    // Task: TASK-0445 AC-03
    test("follows prefers-contrast until a keyboard choice, including system changes", async ({
      page,
    }) => {
      await page.goto(SERVERS);
      await expect(page.locator("html")).toHaveClass(/klarsicht/);
      await toggleContrast(page);
      await expect(page.locator("html")).not.toHaveClass(/klarsicht/);
      await page.emulateMedia({ contrast: "no-preference" });
      await page.emulateMedia({ contrast: "more" });
      await expect(page.locator("html")).not.toHaveClass(/klarsicht/);
      await page.reload();
      await expect(page.locator("html")).not.toHaveClass(/klarsicht/);
      await toggleContrast(page);
      const activeAnimations = await page.evaluate(
        () =>
          document.getAnimations().filter((animation) => animation.playState === "running").length,
      );
      expect(activeAnimations).toBe(0);
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
    });

    // Task: TASK-0445 AC-02
    test("the console palette and command control remain readable under the CSP", async ({
      page,
    }) => {
      const violations = await recordCspViolations(page);
      await page.goto(OVERVIEW);
      await expect(page.getByText("Halvo test server ready").first()).toBeAttached();
      await expect(page.locator("html")).toHaveClass(/klarsicht/);
      const field = page.getByRole("textbox", { name: "Konsolenbefehl" });
      await field.focus();
      await expect(field).toHaveCSS("outline-width", "3px");
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      if (shots !== undefined) {
        await page.screenshot({ path: `${shots}/${colorScheme}-390-console-reduced.png` });
      }
      expect(unexpectedCspViolations(await violations())).toEqual([]);
    });
  });

  test.describe(`${colorScheme} shadow editor`, () => {
    test.use({
      colorScheme,
      viewport: { width: 390, height: 844 },
      reducedMotion: "reduce",
      contrast: "more",
    });

    // Task: TASK-0445 AC-01
    // Task: TASK-0445 AC-02
    test("the shadow editor has the same 3 px focus indicator and permits Tab out", async ({
      page,
    }) => {
      const violations = await recordCspViolations(page);
      const content = await prepareEditor(page);
      const host = page.getByTestId("code-editor-host");
      await expect(page.locator(".cm-editor")).toHaveCSS("outline-width", "3px");
      await expect(page.locator(".cm-editor")).toHaveCSS("outline-style", "solid");
      await page.keyboard.press("Tab");
      expect(await host.evaluate((element) => element.matches(":focus-within"))).toBe(false);
      await content.focus();
      const search = await editorHighlights(page, true);
      await expect(search).toHaveCSS("outline-width", "3px");
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      if (shots !== undefined) {
        await page.screenshot({ path: `${shots}/${colorScheme}-390-editor-reduced.png` });
      }
      expect(unexpectedCspViolations(await violations())).toEqual([]);
    });
  });

  test.describe(`${colorScheme} normal editor fallback`, () => {
    test.use({ colorScheme, contrast: "no-preference" });

    // Task: TASK-0445 AC-01
    // Task: TASK-0445 AC-02
    test("keeps the existing editor colors and 2 px focus without Klarsicht", async ({ page }) => {
      const violations = await recordCspViolations(page);
      await prepareEditor(page);
      await expect(page.locator("html")).not.toHaveClass(/klarsicht/);
      await expect(page.locator(".cm-editor")).toHaveCSS("outline-width", "2px");
      await editorHighlights(page, false);
      const before = await page.locator(".cm-content").textContent();
      if (before === null) throw new Error("Missing editor content");
      await toggleContrast(page);
      expect((await editorPaint(page, ".cm-searchMatch-selected")).minimum).toBeGreaterThanOrEqual(
        7,
      );
      await expect(page.locator(".cm-content")).toHaveText(before);
      expect(unexpectedCspViolations(await violations())).toEqual([]);
    });
  });

  test.describe(`${colorScheme} states`, () => {
    test.use({
      colorScheme,
      viewport: { width: 320, height: 640 },
      contrast: "more",
      reducedMotion: "reduce",
    });

    for (const scenario of ["empty", "loading", "error"] as const) {
      // Task: TASK-0445 AC-01
      // Task: TASK-0445 AC-02
      test(`${scenario} state keeps the contrast menu accessible`, async ({ page }) => {
        await page.goto(`/servers?mock=${scenario}`);
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
        await expect(page.locator("html")).toHaveClass(/klarsicht/);
        if (scenario === "empty")
          await expect(page.getByText("Noch keine Server", { exact: true })).toBeVisible();
        if (scenario === "loading") await expect(page.getByRole("status")).toBeVisible();
        if (scenario === "error")
          await expect(page.getByRole("alert").first()).toBeVisible({ timeout: 20_000 });
        await expectNoHorizontalScroll(page);
        await expectNoAxeViolations(page);
        await openTheme(page);
        await expectNoAxeViolationsWithOpenMenu(page);
        if (shots !== undefined) {
          await page.screenshot({ path: `${shots}/${colorScheme}-320-${scenario}.png` });
        }
      });
    }
  });
}

// Task: TASK-0445 AC-01
test("contrast choice syncs across tabs and is independent of the selected scheme", async ({
  page,
  context,
}) => {
  await page.goto(SERVERS);
  const other = await context.newPage();
  await other.goto(SERVERS);
  await expect(other.getByRole("heading", { level: 1 })).toBeVisible();
  await toggleContrast(page);
  await expect(other.locator("html")).toHaveClass(/klarsicht/);
  await openTheme(page);
  await page.getByRole("menuitemradio", { name: "Hell", exact: true }).click({ scroll: "none" });
  await expect(page.locator("html")).not.toHaveClass(/dark/);
  await expect(page.locator("html")).toHaveClass(/klarsicht/);
  await expect(other.locator("html")).not.toHaveClass(/dark/);
  await toggleContrast(other);
  await expect(page.locator("html")).not.toHaveClass(/klarsicht/);
});

// Task: TASK-0445 AC-03
test("the theme is loaded from the module bundle without an inline script", async ({ page }) => {
  const response = await page.request.get("/login?mock=fresh");
  const html = await response.text();
  const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/g)];
  expect(scripts.length).toBeGreaterThan(0);
  for (const script of scripts) {
    expect(script[1]).toContain("src=");
    expect(script[2]?.trim()).toBe("");
  }
});
