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

// Alpenglow: the status pages stand on the flat page ground (the panorama of
// sign-in and setup is covered in auth-flows.mock.spec.ts).
for (const scheme of ["dark", "light"] as const) {
  test(`not found (${scheme}): no layout shift, no CSP violation, axe clean`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    const violations = await recordCspViolations(page);
    const shifts = await recordLayoutShifts(page);
    await page.goto("/no-such-page?mock=servers");
    await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
    await expect(page.locator('[data-illustration="not-found"] img')).toHaveAttribute("alt", "");
    expect(await shifts()).toBe(0);
    await expectNoAxeViolations(page);
    await expectNoHorizontalScroll(page);
    expect(await violations()).toEqual([]);
  });
}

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
        await expect(image).toHaveAttribute("height", "267");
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

// The dashboard's answers arrive one after another; the panels that nearly
// always follow keep their place from the first paint on.
test.describe("the dashboard while it loads", () => {
  for (const { who, scenario, titles } of [
    {
      who: "an admin",
      scenario: "servers",
      titles: ["Resource usage", "Servers", "Recent activity"],
    },
    { who: "somebody without admin rights", scenario: "subuser", titles: ["Your servers"] },
  ]) {
    for (const width of [1440, 390]) {
      test(`${who} at ${width} px: the panels do not move`, async ({ page }) => {
        await page.setViewportSize({ width, height: 900 });
        const shifts = await recordLayoutShifts(page);
        await page.addInitScript(() => {
          const real = window.fetch.bind(window);
          const answer = new Promise<void>((resolve) => {
            Object.assign(window, { __answer: resolve });
          });
          window.fetch = async (input, init) => {
            const url = new URL(
              input instanceof Request ? input.url : String(input),
              location.href,
            );
            const response = await real(input, init);
            // Without a silent node there is no incident above the panels.
            if (url.pathname === "/api/application/nodes" && response.ok) {
              const list = await response.json();
              for (const node of list.data) {
                Object.assign(node, {
                  status: "online",
                  last_outage_started_at: null,
                  last_outage_ended_at: null,
                });
              }
              return Response.json(list);
            }
            // One line per event: a very long name wraps and makes its row higher.
            if (url.pathname === "/api/application/activity" && response.ok) {
              const list = await response.json();
              for (const event of list.data) {
                for (const subject of event.subjects) subject.name = "Lobby";
              }
              return Response.json(list);
            }
            if (url.pathname !== "/api/application/dashboard") return response;
            await answer;
            if (!response.ok) return response;
            // Nothing to do and nothing wrong: most installations have no notice.
            const data = await response.json();
            for (const key of Object.keys(data)) {
              if (key.startsWith("onboarding_")) data[key] = false;
            }
            data.admins_without_mfa = 0;
            data.health = { status: "ok", failed_count: 0, stale: false };
            return Response.json(data);
          };
        });
        await page.goto(`/admin?mock=${scenario}`);
        const loading = page.locator("[data-dashboard=loading]");
        await expect(loading.getByText(titles[0] ?? "", { exact: true })).toBeVisible();
        expect(await loading.locator("h2").allTextContents()).toEqual(titles);
        const tops = () =>
          page.evaluate(
            (names) =>
              names.map((name) => {
                const title = [...document.querySelectorAll("main h2")].find(
                  (heading) => heading.textContent === name,
                );
                return title === undefined ? null : Math.round(title.getBoundingClientRect().top);
              }),
            titles,
          );
        const before = await tops();
        await page.evaluate(() => (window as unknown as { __answer: () => void }).__answer());
        await expect(loading).toHaveCount(0);
        await expect(page.locator("[data-server-row]").first()).toBeVisible();
        if (scenario === "servers") {
          await expect(page.locator("[data-usage-history]")).toBeVisible();
          await expect(page.locator("[data-activity-event]").first()).toBeVisible();
        }
        const after = await tops();
        // On a phone the activity follows the servers, whose number is not known yet.
        const fixed = width < 781 ? titles.filter((title) => title !== "Recent activity") : titles;
        for (const [index, title] of titles.entries()) {
          if (fixed.includes(title)) expect(after[index], title).toBe(before[index]);
        }
        expect(await shifts()).toBeLessThan(0.02);
      });
    }
  }
});
