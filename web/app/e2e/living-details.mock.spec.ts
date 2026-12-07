import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { recordCspViolations } from "./helpers";

// TASK-0272: the code-native illustration layer of Nachtrelief (docs/design/illustrations.md).

/** Collects layout shifts from the start of the page (CLS sources). */
async function recordLayoutShifts(page: Page): Promise<() => Promise<number>> {
  await page.addInitScript(() => {
    const shifts: number[] = [];
    Object.defineProperty(window, "__shifts", { value: shifts });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        const shift = entry as PerformanceEntry & { value: number; hadRecentInput: boolean };
        if (!shift.hadRecentInput) shifts.push(shift.value);
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
  return () =>
    page.evaluate(() =>
      (window as unknown as { __shifts: number[] }).__shifts.reduce((sum, v) => sum + v, 0),
    );
}

const backdropPages = [
  { url: "/login?mock=fresh", seed: "signin", heading: "Sign in to Halvo" },
  { url: "/password-reset?mock=fresh", seed: "auth", heading: /password/i },
  { url: "/setup?mock=setup", seed: "setup", heading: "Set up Halvo" },
  { url: "/no-such-page?mock=servers", seed: "not-found", heading: "Page not found" },
] as const;

for (const scheme of ["dark", "light"] as const) {
  test.describe(`contour backdrop (${scheme})`, () => {
    for (const { url, seed, heading } of backdropPages) {
      test(`${seed}: decorative, no layout shift, no CSP violation, axe clean`, async ({
        page,
      }) => {
        await page.emulateMedia({ colorScheme: scheme });
        const violations = await recordCspViolations(page);
        const shifts = await recordLayoutShifts(page);
        await page.goto(url);
        await expect(page.getByRole("heading", { level: 1, name: heading })).toBeVisible();
        const backdrop = page.locator(`[data-contour-backdrop="${seed}"]`);
        await expect(backdrop).toHaveAttribute("data-ready", "");
        await expect(backdrop).toHaveAttribute("aria-hidden", "true");
        expect(await backdrop.locator("path").count()).toBeGreaterThan(5);
        // Out of flow and behind everything: it cannot take clicks or move content.
        expect(
          await backdrop.evaluate((element) => {
            const style = getComputedStyle(element);
            return [style.position, style.pointerEvents, style.zIndex];
          }),
        ).toEqual(["fixed", "none", "-10"]);
        // AC-01: it drifts very slowly, on the compositor only.
        expect(
          await backdrop.locator("svg").evaluate((svg) => getComputedStyle(svg).animationName),
        ).toBe("contour-drift");
        expect(await shifts()).toBe(0);
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        expect(await violations()).toEqual([]);
      });
    }
  });
}

test("the backdrop stands still under reduced motion", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto("/login?mock=fresh");
  const svg = page.locator('[data-contour-backdrop="signin"] svg');
  await expect(page.locator('[data-contour-backdrop="signin"]')).toHaveAttribute("data-ready", "");
  expect(await svg.evaluate((element) => getComputedStyle(element).animationName)).toBe("none");
  expect(await svg.evaluate((element) => getComputedStyle(element).transform)).toBe("none");
});

// Empty states show Jonas's raster illustration where layer B delivered one
// (servers, backups, nodes) and the code-native relief vignette everywhere
// else (e.g. schedules). Both are decorative; the text stays primary.
const emptyStates = [
  { url: "/servers?mock=empty", kind: "servers", art: "empty-servers", heading: "No servers yet" },
  {
    url: "/servers/srv_01jd0000000000000000000002/backups?mock=servers",
    kind: "backups",
    art: "empty-backups",
    // This server has backup limit 0: one "turned off" empty state (TASK-0298, §3.10).
    heading: "Backups are turned off",
  },
  {
    url: "/servers/srv_01jd0000000000000000000002/schedules?mock=servers",
    kind: "schedules",
    art: undefined,
    heading: "No schedules yet",
  },
] as const;

for (const { url, kind, art, heading } of emptyStates) {
  const what = art === undefined ? "relief vignette" : "raster illustration";
  test(`empty ${kind}: the ${what} is decorative and the text stays primary`, async ({ page }) => {
    for (const scheme of ["dark", "light"] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      await page.goto(url);
      await expect(page.getByRole("heading", { name: heading })).toBeVisible();
      const vignette = page.locator(`[data-vignette="${kind}"]`);
      if (art === undefined) {
        await expect(vignette).toBeVisible();
        await expect(vignette).toHaveAttribute("aria-hidden", "true");
      } else {
        // The delivered file replaces the island: an <img> with empty alt and
        // its intrinsic size, so it neither speaks nor shifts the text.
        const image = page.locator(`[data-illustration="${art}"] img`);
        await expect(image).toBeVisible();
        await expect(image).toHaveAttribute("alt", "");
        await expect(image).toHaveAttribute("width", "400");
        await expect(image).toHaveAttribute("height", "300");
        await expect
          .poll(() => image.evaluate((img: HTMLImageElement) => img.naturalWidth))
          .toBeGreaterThan(0);
        await expect(vignette).toHaveCount(0);
      }
      await expectNoAxeViolations(page);
    }
    // Phones: the art sits above the text, nothing overflows.
    await page.setViewportSize({ width: 320, height: 720 });
    await page.goto(url);
    await expect(page.getByRole("heading", { name: heading })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
}
