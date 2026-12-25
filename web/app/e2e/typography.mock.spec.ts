// Alpenglow: the UI is set in Inter, code and identifiers in Overpass Mono
// (TASK-0277). Both are self-hosted (CSP `font-src 'self'`), Inter latin is
// preloaded, a German page needs only the two `latin` files, the faces offer
// tabular figures, and the metric-matched fallbacks keep the swap from moving
// the layout.
import { expect, test } from "@playwright/test";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const UI_FACE =
  /\/(assets\/(inter|overpass-mono)-latin(-ext)?-[\w-]+|fonts\/overpass-mono-symbols)\.woff2$/;

test("the shell loads Inter and Overpass Mono from this origin only", async ({ page, baseURL }) => {
  const violations = await recordCspViolations(page);
  const fonts: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "font") fonts.push(request.url());
  });

  await page.goto("/admin/nodes?mock=servers");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  // TASK-0482: the heading renders before the nodes query answers, so
  // `document.fonts.ready` can settle before the node cards, which set
  // addresses in Overpass Mono, mount and request the face. Wait until the
  // page itself shows text in Overpass Mono (the test never loads the face).
  await page.waitForFunction(() =>
    Array.from(document.querySelectorAll("body *")).some(
      (element) =>
        element.childElementCount === 0 &&
        (element.textContent ?? "").trim() !== "" &&
        getComputedStyle(element).fontFamily.startsWith('"Overpass Mono"'),
    ),
  );
  await page.evaluate(() => document.fonts.ready);

  // The primary face is preloaded from the built asset.
  const preload = page.locator('link[rel="preload"][as="font"]');
  await expect(preload).toHaveCount(1);
  await expect(preload).toHaveAttribute("href", /\/assets\/inter-latin-(?!ext)[\w-]+\.woff2$/);

  await expect(page.locator("body")).toHaveCSS(
    "font-family",
    /^"Inter Variable", "Inter Fallback"/,
  );
  expect(await page.evaluate(() => document.fonts.check('400 14px "Inter Variable"'))).toBe(true);
  // The face finishes loading after the request starts; poll instead of one look.
  await expect
    .poll(() => page.evaluate(() => document.fonts.check('400 14px "Overpass Mono"')))
    .toBe(true);

  // Every font file is a UI face from this origin; no Overpass sans.
  expect(fonts.length).toBeGreaterThan(0);
  for (const url of fonts) {
    expect(url.startsWith(`${baseURL}/`)).toBe(true);
    expect(url).toMatch(UI_FACE);
  }
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

test("German copy needs only the latin files", async ({ page }) => {
  const fonts: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "font") fonts.push(request.url());
  });
  await page.goto("/login?mock=fresh");
  await page.evaluate(async () => {
    const probe = document.createElement("p");
    probe.textContent = "Größenänderung „Übersicht“ – 20 € · 5 × 3 °C";
    document.body.append(probe);
    await document.fonts.load('400 14px "Inter Variable"', probe.textContent);
    await document.fonts.ready;
  });
  expect(fonts.some((url) => /inter-latin-(?!ext)[\w-]+\.woff2$/.test(url))).toBe(true);
  expect(fonts.filter((url) => /(inter|overpass-mono)-latin-ext-/.test(url))).toEqual([]);
});

test("tabular figures line up in Inter", async ({ page }) => {
  await page.goto("/login?mock=fresh");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const widths = await page.evaluate(async () => {
    await document.fonts.load('400 16px "Inter Variable"');
    const measure = (text: string) => {
      const span = document.createElement("span");
      span.style.font = '400 16px "Inter Variable"';
      span.style.fontVariantNumeric = "tabular-nums";
      span.textContent = text;
      document.body.append(span);
      const width = span.getBoundingClientRect().width;
      span.remove();
      return width;
    };
    return { ones: measure("1111"), zeros: measure("0000"), eights: measure("8888") };
  });
  expect(widths.ones).toBeCloseTo(widths.zeros, 1);
  expect(widths.zeros).toBeCloseTo(widths.eights, 1);
});

test("the fallbacks keep the line box and the width of the web fonts", async ({ page }) => {
  await page.goto("/login?mock=fresh");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  const sizes = await page.evaluate(async () => {
    await document.fonts.load('400 14px "Inter Variable"');
    await document.fonts.load('400 14px "Overpass Mono"');
    const box = (family: string, text: string) => {
      const span = document.createElement("span");
      span.style.cssText = `font: 400 14px ${family}; letter-spacing: -0.018em; line-height: normal; white-space: nowrap`;
      span.textContent = text;
      document.body.append(span);
      const rect = span.getBoundingClientRect();
      span.remove();
      return { width: rect.width, height: rect.height };
    };
    const copy = "Server starten, Einstellungen speichern und Sicherungen wiederherstellen";
    const address = "node-1.example.org 10.0.0.12:25565";
    return {
      sans: box('"Inter Variable"', copy),
      sansFallback: box('"Inter Fallback"', copy),
      mono: box('"Overpass Mono"', address),
      // The stack after the web font: Courier New where it exists (macOS,
      // Windows), otherwise its Linux twins at their own size-adjust.
      monoFallback: box('"Overpass Mono Fallback", "Overpass Mono Fallback Liberation"', address),
    };
  });
  // Same line box height (±1 px) and width within 3 % for one line of copy.
  expect(Math.abs(sizes.sans.height - sizes.sansFallback.height)).toBeLessThanOrEqual(1);
  expect(Math.abs(sizes.mono.height - sizes.monoFallback.height)).toBeLessThanOrEqual(1);
  expect(Math.abs(sizes.sansFallback.width / sizes.sans.width - 1)).toBeLessThan(0.03);
  expect(Math.abs(sizes.monoFallback.width / sizes.mono.width - 1)).toBeLessThan(0.02);
});
