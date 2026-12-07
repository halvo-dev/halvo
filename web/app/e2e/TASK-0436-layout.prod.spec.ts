import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`captcha failure (${colorScheme})`, () => {
    test.use({ viewport: { width: 390, height: 844 }, locale: "de-DE", hasTouch: true });
    // Task: TASK-0436 AC-04
    test("keeps login anchored, announces failure and retries without bypassing the check", async ({
      page,
    }, testInfo) => {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
      let release = () => {};
      const gate = new Promise<void>((resolve) => {
        release = resolve;
      });
      let requests = 0;
      let loginRequests = 0;
      await page.route("**/api/client/auth/session", (route) =>
        route.fulfill({ status: 401, json: { code: "unauthorized" } }),
      );
      await page.route("**/api/client/auth/oauth/providers", (route) =>
        route.fulfill({ json: { data: [] } }),
      );
      await page.route("**/api/client/auth/login", async (route) => {
        loginRequests += 1;
        await route.fulfill({ status: 401, json: { code: "unauthorized" } });
      });
      await page.route("**/api/client/auth/captcha?*", async (route) => {
        requests += 1;
        await gate;
        await route.fulfill({ status: 500, json: { code: "internal_error" } });
      });
      await page.goto("/login");
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      const identifier = page.getByLabel("Benutzername oder E-Mail-Adresse");
      const before = await identifier.boundingBox();
      await page.evaluate(() => {
        const shifts: number[] = [];
        Object.defineProperty(window, "__task0436Shifts", { value: shifts });
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            const shift = entry as PerformanceEntry & { value: number; hadRecentInput: boolean };
            if (!shift.hadRecentInput) shifts.push(shift.value);
          }
        }).observe({ type: "layout-shift" });
      });
      release();
      const check = page.getByRole("group", { name: "Sicherheitsprüfung" });
      await expect(check).toHaveAttribute("data-captcha-state", "failed");
      await expect(check.getByRole("status")).toContainText("Verbindung");
      // Let layout and the PerformanceObserver delivery finish, without sleeps.
      await page.evaluate(
        () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
      );
      const cls = await page.evaluate(() =>
        (window as unknown as { __task0436Shifts: number[] }).__task0436Shifts.reduce(
          (a, b) => a + b,
          0,
        ),
      );
      const after = await identifier.boundingBox();
      console.log({ colorScheme, cls, before, after });
      expect(cls).toBeLessThan(0.1);
      expect(after?.y).toBe(before?.y);
      await expectNoAxeViolations(page);
      await expectNoHorizontalScroll(page);
      await identifier.fill("admin");
      await page.getByLabel("Passwort", { exact: true }).fill("fixture password");
      await page.getByRole("button", { name: "Anmelden", exact: true }).click();
      // Metadata failed before the panel identified the captcha kind: the
      // existing contract lets the server enforce it. A refused login must
      // keep the visitor here, with the security failure and retry intact.
      await expect.poll(() => loginRequests).toBe(1);
      await expect(page).toHaveURL(/\/login$/);
      await check.getByRole("button").focus();
      await expect(check.getByRole("button")).toBeFocused();
      await page.screenshot({
        path: testInfo.outputPath(`captcha-failure-${colorScheme}.png`),
        fullPage: true,
      });
      const beforeRetry = requests;
      await page.keyboard.press("Enter");
      await expect.poll(() => requests).toBeGreaterThan(beforeRetry);
    });
  });
}
