// TASK-0594: the page of a user in the mock build. AC-01: keys, linked
// accounts, reset mail, suspension of all servers and the account fields with
// their sudo prompt, the result and a refusal. AC-02: every question names the
// person and the number. Also keyboard and focus, reflow at 320 CSS px in German
// and axe in both colour schemes, with screenshots for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const user = (n: number) => `/admin/users/usr_01jd000000000000000000000${n}?mock=servers`;
const PLAYER = user(2);
const SETUP_PENDING = user(5);
const MANAGED = user(7);
const PROTECTED = user(8);

async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await dialog
    .getByLabel("Password", { exact: true })
    .and(page.locator("input[type=password]"))
    .fill(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

/** The player gets the servers of the mock, so there is something to suspend. */
async function giveServers(page: Page) {
  await page.goto(PLAYER);
  await expect(page.getByRole("heading", { level: 1, name: "player" })).toBeVisible();
  const count = await page.evaluate(async () => {
    const list = (await (await fetch("/api/application/servers")).json()) as {
      data: { id: string }[];
    };
    for (const { id } of list.data) {
      await fetch(`/api/application/servers/${id}/details`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ owner_id: "usr_01jd0000000000000000000002" }),
      });
    }
    return list.data.length;
  });
  // Without `?mock=`, which would start the scenario again.
  await page.goto(PLAYER.replace("?mock=servers", ""));
  return count;
}

const section = (page: Page, name: string) => page.getByRole("region", { name, exact: true });

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0594 AC-01
  test("deletes an API key after sudo and moves the focus to the next one", async ({ page }) => {
    await page.goto(PLAYER);
    const keys = section(page, "API and SSH keys");
    const summary = keys.locator("summary", { hasText: "Show API keys" });
    await summary.focus();
    await page.keyboard.press("Enter");
    await keys.getByRole("button", { name: "Delete API key Nächtliche Sicherung" }).focus();
    await page.keyboard.press("Enter");
    const question = page.getByRole("alertdialog", {
      name: "Delete the API key “Nächtliche Sicherung” of player?",
    });
    await expect(question).toContainText("2 other API keys stay.");
    await expect(question).toContainText("player is signed out everywhere at once");
    await question.getByRole("button", { name: "Delete key" }).click();
    await confirmSudo(page);
    await expect(question).toBeHidden();
    await expect(keys.getByRole("status")).toHaveText(
      "The API key “Nächtliche Sicherung” was deleted. player was signed out everywhere.",
    );
    await expect(keys.getByRole("button", { name: /^Delete API key Statistik/ })).toBeFocused();
  });

  // Task: TASK-0594 AC-01, AC-02
  test("unlinks an account after sudo, but not the last way to sign in", async ({ page }) => {
    await page.goto(PLAYER);
    const accounts = section(page, "Linked accounts");
    await accounts.getByRole("button", { name: "Unlink Discord" }).focus();
    await page.keyboard.press("Enter");
    const question = page.getByRole("alertdialog", { name: "Unlink Discord from player?" });
    await expect(question).toContainText("1 other linked account stays.");
    await question.getByRole("button", { name: "Unlink" }).click();
    await confirmSudo(page);
    await expect(accounts.getByRole("status")).toHaveText(
      "Discord was unlinked. player was signed out everywhere.",
    );
    await expect(accounts.getByRole("button", { name: /^Unlink Anmeldedienst/ })).toBeFocused();

    await page.goto(MANAGED.replace("?mock=servers", ""));
    await accounts.getByRole("button", { name: "Unlink Kundenkonto" }).click();
    const last = page.getByRole("alertdialog", { name: "Unlink Kundenkonto from gesperrt?" });
    await expect(last).toContainText("gesperrt has no password.");
    await last.getByRole("button", { name: "Unlink" }).click();
    await expect(last.getByRole("alert")).toContainText(
      "This is the last way gesperrt can sign in. First set a password",
    );
  });

  // Task: TASK-0594 AC-01, AC-02
  test("suspends every server and lifts the suspension again", async ({ page }) => {
    const count = await giveServers(page);
    expect(count).toBeGreaterThan(1);
    const end = section(page, "Status and deletion");
    await end.getByRole("button", { name: "Suspend all servers", exact: true }).click();
    const suspend = page.getByRole("alertdialog", { name: "Suspend all servers of player?" });
    await expect(suspend.locator("[data-affected]")).toContainText("affected:");
    await suspend.getByRole("button", { name: "Suspend all servers", exact: true }).click();
    await confirmSudo(page);
    await expect(end.getByText("Every server of player is suspended.")).toBeVisible();
    // The button that asked is gone, so the one that is left has the focus.
    const lift = end.getByRole("button", { name: "Unsuspend all servers" });
    await expect(
      end.getByRole("button", { name: "Suspend all servers", exact: true }),
    ).toBeHidden();
    await expect(lift).toBeFocused();
    await page.keyboard.press("Enter");
    const unsuspend = page.getByRole("alertdialog", { name: "Unsuspend all servers of player?" });
    await expect(unsuspend.locator("[data-affected]")).toHaveAttribute(
      "data-affected",
      String(count),
    );
    await unsuspend.getByRole("button", { name: "Unsuspend all servers" }).click();
    await expect(end.getByText(/^No server of player is suspended any more/)).toBeVisible();
  });

  // Task: TASK-0594 AC-01
  test("sends the reset mail, but not while the setup is open", async ({ page }) => {
    await page.goto(PLAYER);
    const access = section(page, "Access");
    const button = access.getByRole("button", { name: "Send reset mail" });
    await button.click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Send reset mail" }).click();
    await confirmSudo(page);
    await expect(access.getByRole("status")).toHaveText(
      /^A mail to reset the password was sent to /,
    );
    await expect(button).toBeFocused();
    await page.goto(SETUP_PENDING);
    await expect(section(page, "Account setup")).toBeVisible();
    await expect(page.getByRole("button", { name: "Send reset mail" })).toHaveCount(0);
  });

  // Task: TASK-0594 AC-01
  test("says who can change a user with more rights", async ({ page }) => {
    await page.goto(PROTECTED);
    await section(page, "Status and deletion")
      .getByRole("button", { name: "Suspend user" })
      .click();
    const question = page.getByRole("alertdialog", { name: "Suspend betreiberin-frankfurt?" });
    await question.getByRole("button", { name: "Suspend user" }).click();
    await expect(question.getByRole("alert")).toContainText(
      "Only an admin with at least the same rights can change this user",
    );
  });

  test("unlocks an account another system manages", async ({ page }) => {
    await page.goto(MANAGED);
    const form = page.getByRole("form", { name: "Account" });
    const email = form.getByLabel("Email address");
    await expect(email).not.toBeEditable();
    await form.getByRole("checkbox", { name: "Managed by another system" }).press("Space");
    await expect(email).toBeEditable();
    await form.getByLabel("External ID").fill("");
    await form.getByRole("button", { name: "Save account" }).click();
    await expect(form.getByRole("status")).toHaveText("The account of gesperrt was saved.");
    await page.goto(MANAGED.replace("?mock=servers", ""));
    await expect(page.getByText("Managed externally")).toHaveCount(0);
    await expect(form.getByLabel("External ID")).toHaveValue("");
  });

  test("saves language and time zone", async ({ page }) => {
    await page.goto(PLAYER);
    const form = page.getByRole("form", { name: "Language and time zone" });
    await form.getByLabel("Language").selectOption("en");
    await form.getByRole("button", { name: "Save language and time zone" }).click();
    await expect(form.getByRole("status")).toHaveText(
      "Language and time zone of player were saved.",
    );
  });
});

const openLists = async (page: Page) => {
  await page.getByText("API-Schlüssel anzeigen").click();
  await expect(page.getByText("Nächtliche Sicherung")).toBeVisible();
  await page.getByText("SSH-Schlüssel anzeigen").click();
  await expect(page.getByText("Arbeitsplatzrechner")).toBeVisible();
};

const STATES: { name: string; open: (page: Page) => Promise<void>; dialog?: true }[] = [
  {
    name: "user-page",
    open: async (page) => {
      await giveServers(page);
      await openLists(page);
      await expect(
        page.getByRole("button", { name: "Alle Server sperren", exact: true }),
      ).toBeVisible();
    },
  },
  {
    name: "user-managed",
    open: async (page) => {
      await page.goto(MANAGED);
      await expect(page.locator("[data-managed]")).toBeVisible();
    },
  },
  {
    name: "user-new",
    open: async (page) => {
      await page.goto("/admin/users/new?mock=servers");
      await page.getByText("Name und externe ID (optional)").click();
      await page.getByLabel("Externe ID").fill("nicht erlaubt");
      await page.getByRole("button", { name: "Benutzer anlegen" }).click();
      await expect(page.getByRole("alert")).toBeVisible();
    },
  },
  {
    name: "user-delete-key",
    dialog: true,
    open: async (page) => {
      await page.goto(PLAYER);
      await openLists(page);
      await page.getByRole("button", { name: /Statistik-Abruf/ }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "user-unlink",
    dialog: true,
    open: async (page) => {
      await page.goto(MANAGED);
      await page.getByRole("button", { name: "Kundenkonto trennen" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "user-suspend-servers",
    dialog: true,
    open: async (page) => {
      await giveServers(page);
      await page.getByRole("button", { name: "Alle Server sperren", exact: true }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "user-delete",
    dialog: true,
    open: async (page) => {
      await giveServers(page);
      await page.getByRole("button", { name: "Benutzer löschen" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
];

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const entry of STATES) {
    test(`no horizontal scroll: ${entry.name}`, async ({ page }) => {
      await entry.open(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator("main section, [role=alertdialog]")
        .evaluateAll((boxes) =>
          boxes
            .filter((box) => box.scrollWidth > box.clientWidth + 1)
            .map((box) => box.textContent?.slice(0, 80)),
        );
      expect(cut).toEqual([]);
    });
  }
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const entry of STATES) {
        test(`axe and screenshot: ${entry.name} (${colorScheme})`, async ({ page }, testInfo) => {
          await page.emulateMedia({ colorScheme });
          await entry.open(page);
          await waitForAnimations(page);
          await page.screenshot({
            path: testInfo.outputPath(`${entry.name}-${width}-${colorScheme}.png`),
            fullPage: entry.dialog !== true,
          });
          await expectNoAxeViolations(page);
        });
      }
    }
  });
}
