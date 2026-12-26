// What is on the screen while a page loads stays where it is when the data
// arrives (CLS at most 0.1), on a phone, where everything is one column.
import { expect, test } from "@playwright/test";

test.use({ viewport: { width: 390, height: 844 } });

const PAGES = [
  { name: "health", path: "/admin/health?mock=servers", api: "/api/application/health" },
  { name: "API keys", path: "/admin/api-keys?mock=servers", api: "/api/application/api-keys" },
];

for (const { name, path, api } of PAGES) {
  test(`${name}: nothing jumps when the data arrives`, async ({ page }) => {
    await page.addInitScript((slow) => {
      const state = window as unknown as { __shift: number; __arrived: boolean };
      state.__shift = 0;
      state.__arrived = false;
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          const shift = entry as unknown as { value: number; hadRecentInput: boolean };
          if (!shift.hadRecentInput) state.__shift += shift.value;
        }
      }).observe({ type: "layout-shift", buffered: true });
      const send = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const url = new URL(input instanceof Request ? input.url : input, location.href);
        if (url.pathname !== slow) return send(input, init);
        // Long enough for the loading state to be painted.
        await new Promise((resolve) => setTimeout(resolve, 700));
        const answer = await send(input, init);
        state.__arrived = true;
        return answer;
      };
    }, api);
    await page.goto(path);
    await page.waitForFunction(() => (window as unknown as { __arrived: boolean }).__arrived);
    await expect(page.getByRole("main").locator("[aria-busy=true]")).toHaveCount(0);
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))),
    );
    const shift = await page.evaluate(() => (window as unknown as { __shift: number }).__shift);
    expect(shift).toBeLessThanOrEqual(0.1);
  });
}
