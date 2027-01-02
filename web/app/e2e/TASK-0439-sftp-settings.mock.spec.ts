import { expect, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { chooseLanguage } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";

test.use({ trace: "off", video: "off", reducedMotion: "reduce" });

for (const scheme of ["dark", "light"] as const) {
  // AC: SPEC-0003 AC-41
  // Task: TASK-0439 AC-03
  test(`SFTP fingerprint is reachable, copyable and accessible (${scheme})`, async ({
    page,
    context,
  }, testInfo) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto(`${SERVER}?mock=servers`);
    // Keyboard only: the menu of the server header, then its link.
    await page
      .getByRole("region", { name: "State and controls" })
      .getByRole("button", { name: /^More / })
      .focus();
    await page.keyboard.press("Enter");
    const connection = page.getByRole("menuitem", { name: "Connection (SFTP)" });
    await expect(connection).toBeVisible();
    for (let step = 0; step < 6; step += 1) {
      if (await connection.evaluate((item) => item === document.activeElement)) break;
      await page.keyboard.press("ArrowDown");
    }
    await expect(connection).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`${SERVER}/settings$`));
    const about = page.getByRole("region", { name: "About this server" });
    const sftp = about.getByRole("region", { name: "SFTP" });
    await expect(sftp.getByText(/^SHA256:/)).toBeVisible();
    await expect(
      sftp.getByText(
        "Compare the host key fingerprint when your SFTP client connects for the first time.",
      ),
    ).toBeVisible();
    const username = sftp.getByRole("button", { name: "Copy username" });
    const fingerprint = sftp.getByRole("button", { name: "Copy host key fingerprint" });
    await username.focus();
    await page.keyboard.press("Tab");
    await expect(fingerprint).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(fingerprint).toBeFocused();
    await expect(sftp.getByText("Copied")).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
      await sftp.getByText(/^SHA256:/).textContent(),
    );

    const measurements = [];
    for (const viewport of [
      { width: 1440, height: 900 },
      { width: 1280, height: 800 },
      { width: 390, height: 844 },
      { width: 320, height: 700 },
    ]) {
      await page.setViewportSize(viewport);
      await expectNoHorizontalScroll(page);
      await expectNoAxeViolations(page);
      measurements.push({
        ...viewport,
        ratio: await page.evaluate(() => document.documentElement.scrollHeight / innerHeight),
      });
      if (viewport.width === 1440 || viewport.width === 390) {
        await page.screenshot({
          path: testInfo.outputPath(`sftp-${scheme}-${viewport.width}.png`),
          fullPage: true,
        });
      }
    }
    await testInfo.attach("layout-measurements", {
      body: JSON.stringify({ scheme, measurements }, null, 2),
      contentType: "application/json",
    });

    // Long German labels and verification instructions also reflow at 320 CSS px.
    await page.getByRole("button", { name: "Open navigation" }).click();
    await page.getByRole("button", { name: "User menu" }).click();
    await chooseLanguage(page, "Deutsch");
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(
      page.getByRole("region", { name: "SFTP" }).getByRole("button", {
        name: "Hostschlüssel-Fingerabdruck kopieren",
      }),
    ).toBeVisible();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
  });
}
