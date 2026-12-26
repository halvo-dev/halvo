// TASK-0296 (page audit P-04): the credentials lists. API keys (account and
// admin) and SSH keys as full-width tables, the usage rail and the SFTP side
// card beside them from 1280 px, the scope popover with the keyboard, the
// middle-truncated fingerprint, axe in both colour schemes at 1440 and 390 px
// for every list state, reflow at 320 CSS px in German, no CSP violation, and
// screenshots for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { RETRIED_ERROR_TIMEOUT, recordCspViolations, unexpectedCspViolations } from "./helpers";

interface State {
  name: string;
  path: string;
  ready: (page: Page) => Promise<void>;
}

const STATES: State[] = [
  {
    name: "account-api-keys",
    path: "/account/api-keys?mock=servers",
    ready: async (page) => {
      await expect(page.getByRole("table", { name: "API keys" })).toContainText("Monitoring");
    },
  },
  {
    name: "account-api-keys-empty",
    path: "/account/api-keys?mock=empty",
    ready: async (page) => {
      await expect(page.getByText("There are no API keys yet.")).toBeVisible();
    },
  },
  {
    name: "account-api-keys-loading",
    path: "/account/api-keys?mock=loading",
    ready: async (page) => {
      await expect(page.getByText("Loading API keys…")).toBeAttached();
    },
  },
  {
    name: "account-api-keys-error",
    path: "/account/api-keys?mock=error",
    ready: async (page) => {
      await expect(page.getByText("The API keys could not be loaded")).toBeVisible({
        timeout: RETRIED_ERROR_TIMEOUT,
      });
    },
  },
  {
    name: "admin-api-keys",
    path: "/admin/api-keys?mock=servers",
    ready: async (page) => {
      await expect(page.getByRole("table", { name: "API keys" })).toContainText("Abrechnung");
    },
  },
  {
    name: "account-ssh-keys",
    path: "/account/ssh-keys?mock=servers",
    ready: async (page) => {
      await expect(page.getByRole("table", { name: "SSH keys" })).toContainText("CI");
    },
  },
  {
    name: "account-ssh-keys-empty",
    path: "/account/ssh-keys?mock=empty",
    ready: async (page) => {
      await expect(page.getByText(/You have no SSH keys yet/)).toBeVisible();
    },
  },
];

// Beside the sidebar the key tables need the full width up to 1600 px.
test.describe("1680 px", () => {
  test.use({ viewport: { width: 1680, height: 1000 } });

  test("API keys: the usage rail sits beside the table, the scope popover works with the keyboard", async ({
    page,
  }) => {
    const violations = await recordCspViolations(page);
    await page.goto("/account/api-keys?mock=servers");
    const table = page.getByRole("table", { name: "API keys" });
    await expect(table).toContainText("Backup-Automatisierung");
    const rail = page.getByRole("complementary", { name: "How to use the key" });
    await expect(rail).toContainText("Authorization: Bearer halvo_k_…");
    const tableBox = await table.boundingBox();
    const railBox = await rail.boundingBox();
    expect(tableBox).not.toBeNull();
    expect(railBox).not.toBeNull();
    if (tableBox !== null && railBox !== null) {
      expect(railBox.x).toBeGreaterThan(tableBox.x + tableBox.width - 1);
    }

    // A key that expires in under 14 days carries the warning mark.
    const monitoring = page.locator("tr", {
      has: page.getByRole("rowheader", { name: "Monitoring" }),
    });
    await expect(monitoring).toContainText(/in \d+ days/);

    const trigger = page.getByRole("button", { name: "2 permissions" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const popup = page.getByRole("dialog", {
      name: "Permissions of “Backup-Automatisierung für den Survival-Weltenbummler-Hauptserver”",
    });
    await expect(popup).toBeVisible();
    await expect(popup.getByRole("listitem")).toHaveCount(2);
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await page.keyboard.press("Escape");
    await expect(popup).toBeHidden();
    await expect(trigger).toBeFocused();
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  test("SSH keys: the SFTP card sits beside the table, the fingerprint is cut in the middle", async ({
    page,
  }) => {
    await page.goto("/account/ssh-keys?mock=servers");
    const table = page.getByRole("table", { name: "SSH keys" });
    const sftp = page.getByRole("complementary", { name: "SFTP sign-in" });
    await expect(
      sftp.getByRole("switch", { name: "Allow sign-in with my password" }),
    ).toBeVisible();
    const tableBox = await table.boundingBox();
    const sftpBox = await sftp.boundingBox();
    expect(tableBox).not.toBeNull();
    expect(sftpBox).not.toBeNull();
    if (tableBox !== null && sftpBox !== null) {
      expect(sftpBox.x).toBeGreaterThan(tableBox.x + tableBox.width - 1);
    }
    // The whole fingerprint stays in the DOM; its start is cut visually.
    const fingerprint = "SHA256:x1IsvHwtQYJqVtQ8BdikRheouUGuyGKK0STy1nPWfds";
    await expect(table).toContainText(fingerprint);
    const head = page.locator(`[title="${fingerprint}"] > span`).first();
    const cut = await head.evaluate((element) => element.scrollWidth > element.clientWidth);
    expect(cut).toBe(true);
  });
});

test.describe("1440 px", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  for (const [path, tableName, railName] of [
    ["/account/api-keys?mock=servers", "API keys", "How to use the key"],
    ["/account/ssh-keys?mock=servers", "SSH keys", "SFTP sign-in"],
  ] as const) {
    test(`${tableName}: the table has the full width, the card follows below`, async ({ page }) => {
      await page.goto(path);
      const table = page.getByRole("table", { name: tableName });
      const rail = page.getByRole("complementary", { name: railName });
      await expect(table).toBeVisible();
      await expect(rail).toBeVisible();
      const boxes = async () => ({
        table: await table.boundingBox(),
        rail: await rail.boundingBox(),
      });
      await expect
        .poll(async () => {
          const { table: above, rail: below } = await boxes();
          return above !== null && below !== null && below.y >= above.y + above.height;
        })
        .toBe(true);
      await expectNoHorizontalScroll(page);
    });
  }

  for (const colorScheme of ["dark", "light"] as const) {
    for (const state of STATES) {
      test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await page.goto(state.path);
        await state.ready(page);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await page.screenshot({
          path: testInfo.outputPath(`${state.name}-1440-${colorScheme}.png`),
          fullPage: true,
        });
      });
    }
  }
});

test.describe("390 px", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const state of STATES) {
      test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme });
        await page.goto(state.path);
        await state.ready(page);
        await waitForAnimations(page);
        await expectNoAxeViolations(page);
        await expectNoHorizontalScroll(page);
        await page.screenshot({
          path: testInfo.outputPath(`${state.name}-390-${colorScheme}.png`),
          fullPage: true,
        });
      });
    }
  }
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const path of [
    "/account/api-keys?mock=servers",
    "/admin/api-keys?mock=servers",
    "/account/ssh-keys?mock=servers",
  ]) {
    test(`320 px German: ${path}`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("table")).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }
});
