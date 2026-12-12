// TASK-0490 AC-04 (FT-P1 admin part, PRIV-NC): "Export data" on the admin
// user page in the mock build — keyboard only through the sudo confirmation to
// the downloaded JSON file; a role holder without admin.activity.ips
// (`?mock=users-export`) who gets the IPs redacted for a user they dominate,
// sees the action unavailable with its reason before sudo for a user with
// rights they lack, and gets the panel's 403 target_not_dominated where the
// page cannot see the reason (subuser access); 429 with one budget shared
// with the own export, and 404; axe in light and dark, and reflow at 320 CSS
// px with German text in the formal "Sie". TASK0490_SHOTS=<dir> saves
// screenshots of each state.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const PLAYER = "/admin/users/usr_01jd0000000000000000000002";
/** No roles, no servers: dominated by the `users-export` role holder. */
const SUSPENDED_ID = "usr_01jd0000000000000000000007";
const SUSPENDED = `/admin/users/${SUSPENDED_ID}`;
/** A subuser on Lobby (node-1): needs admin.servers.read there, which the page cannot see. */
const SUBUSER = "/admin/users/usr_01jd0000000000000000000005";
/** The "Frankfurt operators" role: admin keys the `users-export` role holder lacks. */
const PROTECTED = "/admin/users/usr_01jd0000000000000000000008";
const SUCCESS = "The data of player was exported. Keep the file safe: it contains personal data.";
const REDACTED_NOTE =
  "The export hides the IP addresses of sessions, activity and API keys (including their allowlists) because you do not have permission to see them. Addresses of server allocations in activity events stay in the file.";
const NOT_DOMINATED_REASON =
  "You cannot export the data of this user: they hold rights that you do not hold (on some node or server).";
const LIMITED =
  /^You have used your data exports for this hour \(at most 5, your own export included\)\. Try again in \d+ minutes\.$/;

interface ExportFile {
  format: string;
  account: { username: string };
  ip_redacted?: true;
  sessions: { ip: string | null }[];
  api_keys: { allowed_ips: string[]; allowed_ips_redacted?: true; last_used_ip: string | null }[];
}

async function shot(page: Page, name: string) {
  const dir = process.env.TASK0490_SHOTS;
  if (dir === undefined) return;
  await waitForAnimations(page);
  await page.screenshot({ path: join(dir, `${name}.png`), fullPage: false });
}

async function confirmSudo(
  page: Page,
  labels = { title: "Confirm it is you", password: "Password" },
) {
  const dialog = page.getByRole("dialog", { name: labels.title });
  await expect(dialog).toBeVisible();
  const password = dialog
    .getByLabel(labels.password, { exact: true })
    .and(page.locator("input[type=password]"));
  await password.focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

function section(page: Page, name = "Export data") {
  return page.getByRole("region", { name });
}

test("a root admin exports a user's data after sudo, keyboard only", async ({ page }) => {
  await page.goto(`${PLAYER}?mock=servers`);
  const region = section(page);
  await expect(region.getByText(/permission to see IP addresses/)).toHaveCount(0);
  const button = region.getByRole("button", { name: "Export data" });
  await button.focus();
  const download = page.waitForEvent("download");
  await page.keyboard.press("Enter");
  await confirmSudo(page);
  const file = await download;
  expect(file.suggestedFilename()).toMatch(/^halvo-account-export-player-\d{4}-\d{2}-\d{2}\.json$/);
  const data = JSON.parse(await readFile(await file.path(), "utf8")) as ExportFile;
  expect(data.format).toBe("halvo.account-export.v1");
  expect(data.account.username).toBe("player");
  expect(data.ip_redacted).toBeUndefined();
  expect(data.sessions[0]?.ip).toBe("198.51.100.23");
  await expect(region.getByRole("status")).toHaveText(SUCCESS);
  await expect(button).toBeFocused();
  await expectNoAxeViolations(page);
  await region.scrollIntoViewIfNeeded();
  await shot(page, "export-done-1440");
});

test("an admin without admin.activity.ips gets the IPs redacted for a user they dominate", async ({
  page,
}) => {
  await page.goto(`${SUSPENDED}?mock=users-export`);
  const region = section(page);
  await expect(region).toContainText(
    "You do not have permission to see IP addresses, so the export hides the IP addresses of sessions, activity and API keys (including their allowlists). Addresses of server allocations in activity events stay.",
  );
  const download = page.waitForEvent("download");
  await region.getByRole("button", { name: "Export data" }).click();
  await confirmSudo(page);
  const data = JSON.parse(await readFile(await (await download).path(), "utf8")) as ExportFile;
  expect(data.account.username).toBe("gesperrt");
  expect(data.ip_redacted).toBe(true);
  expect(data.sessions[0]?.ip).toBeNull();
  expect(data.api_keys[0]).toMatchObject({
    allowed_ips: [],
    allowed_ips_redacted: true,
    last_used_ip: null,
  });
  await expect(region.getByRole("status")).toContainText(
    "The data of gesperrt was exported. Keep the file safe: it contains personal data.",
  );
  await expect(region.getByRole("status")).toContainText(REDACTED_NOTE);
  await expectNoAxeViolations(page);
  await region.getByRole("status").scrollIntoViewIfNeeded();
  await shot(page, "export-redacted-1440");
});

test("a user with rights the admin lacks is explained before sudo, without an attempt", async ({
  page,
}) => {
  const exports: string[] = [];
  page.on("request", (request) => {
    if (/\/api\/application\/users\/[^/]+\/export$/.test(request.url()))
      exports.push(request.url());
  });
  await page.goto(`${PROTECTED}?mock=users-export`);
  const region = section(page);
  const button = region.getByRole("button", { name: "Export data" });
  await expect(button).toHaveAttribute("aria-disabled", "true");
  await expect(button).toHaveAccessibleDescription(NOT_DOMINATED_REASON);
  await expect(region.getByText(NOT_DOMINATED_REASON)).toBeVisible();
  await button.focus();
  await page.keyboard.press("Enter");
  // Playwright waits for aria-disabled controls; a pointer click must do nothing too.
  await button.click({ force: true });
  await expect(page.getByRole("dialog", { name: "Confirm it is you" })).toHaveCount(0);
  await expect(button).toBeFocused();
  expect(exports).toEqual([]);
  await expectNoAxeViolations(page);
  await region.scrollIntoViewIfNeeded();
  await shot(page, "export-not-dominated-before-sudo-1440");
});

test("the panel's 403 target_not_dominated is explained where the page cannot see the reason", async ({
  page,
}) => {
  // The role holder lacks admin.servers.read: the target's subuser access on
  // node-1 is invisible to the page, so only the panel can refuse.
  await page.goto(`${SUBUSER}?mock=users-export`);
  const region = section(page);
  const button = region.getByRole("button", { name: "Export data" });
  await expect(button).not.toHaveAttribute("aria-disabled", "true");
  await button.click();
  await confirmSudo(page);
  await expect(region.getByRole("alert")).toHaveText(
    "You cannot export the data of moderatorin: this user holds rights that you do not hold (on some node or server). Only an admin with at least the same rights can export this user.",
  );
  await expect(button).toBeFocused();
  await expectNoAxeViolations(page);
  await region.getByRole("alert").scrollIntoViewIfNeeded();
  await shot(page, "export-not-dominated-1440");
});

test("the sixth export in an hour is refused with the wait (429)", async ({ page }) => {
  await page.goto(`${PLAYER}?mock=servers`);
  const region = section(page);
  const button = region.getByRole("button", { name: "Export data" });
  for (let attempt = 1; attempt <= 5; attempt += 1) {
    const download = page.waitForEvent("download");
    await button.click();
    if (attempt === 1) await confirmSudo(page);
    await download;
    await expect(region.getByRole("status")).toHaveText(SUCCESS);
  }
  await button.click();
  await expect(region.getByRole("alert")).toHaveText(LIMITED);
  await expect(region.getByRole("status")).toHaveText("");
  await expect(button).toBeFocused();
  await region.scrollIntoViewIfNeeded();
  await shot(page, "export-rate-limited-1440");
});

test("the own export and the admin export share one budget", async ({ page }) => {
  await page.goto("/account?mock=servers");
  const own = page.getByRole("region", { name: "Export your data" });
  for (let attempt = 1; attempt <= 5; attempt += 1) {
    const download = page.waitForEvent("download");
    await own.getByRole("button", { name: "Export my data" }).click();
    if (attempt === 1) await confirmSudo(page);
    await download;
  }
  // The same session (no ?mock: the stored mock state goes on).
  await page.goto(PLAYER);
  const region = section(page);
  await region.getByRole("button", { name: "Export data" }).click();
  await expect(region.getByRole("alert")).toHaveText(LIMITED);
  await expect(page.getByRole("dialog", { name: "Confirm it is you" })).toHaveCount(0);
});

test("a user deleted meanwhile is explained with a way back (404)", async ({ page }) => {
  await page.goto(`/admin/users/${SUSPENDED_ID}?mock=servers`);
  const region = section(page);
  await expect(region).toBeVisible();
  // Another admin deletes the user while this page is open.
  const status = await page.evaluate(
    async (id) => (await fetch(`/api/application/users/${id}`, { method: "DELETE" })).status,
    SUSPENDED_ID,
  );
  expect(status).toBe(204);
  await region.getByRole("button", { name: "Export data" }).click();
  await confirmSudo(page);
  const alert = region.getByRole("alert");
  await expect(alert).toHaveText("This user does not exist (any more). Back to all users");
  await expect(alert.getByRole("link", { name: "Back to all users" })).toHaveAttribute(
    "href",
    "/admin/users",
  );
  await expectNoAxeViolations(page);
  await region.scrollIntoViewIfNeeded();
  await shot(page, "export-not-found-1440");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`axe: admin user export section, available and unavailable (${colorScheme})`, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await page.goto(`${SUSPENDED}?mock=users-export`);
    await expect(section(page).getByRole("button", { name: "Export data" })).toBeVisible();
    await expectNoAxeViolations(page);
    await page.goto(`${PROTECTED}?mock=users-export`);
    await expect(section(page).getByText(NOT_DOMINATED_REASON)).toBeVisible();
    await expectNoAxeViolations(page);
  });
}

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  test("the export section after a redacted export and with a user the admin cannot export", async ({
    page,
  }) => {
    await page.goto(`${SUSPENDED}?mock=users-export`);
    const region = section(page, "Daten exportieren");
    const download = page.waitForEvent("download");
    await region.getByRole("button", { name: "Daten exportieren" }).click();
    await confirmSudo(page, { title: "Bestätigen Sie, dass Sie es sind", password: "Passwort" });
    await download;
    await expect(region.getByRole("status")).toContainText(
      "Die Daten von gesperrt wurden exportiert. Bewahren Sie die Datei sicher auf: Sie enthält personenbezogene Daten.",
    );
    await expect(region.getByRole("status")).toContainText(
      "Adressen der Server-Ports in Aktivitätsereignissen bleiben in der Datei.",
    );
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await region.getByRole("status").scrollIntoViewIfNeeded();
    await shot(page, "export-redacted-de-320");

    await page.goto(`${PROTECTED}?mock=users-export`);
    const refused = section(page, "Daten exportieren");
    const reason =
      "Sie können die Daten dieses Benutzers nicht exportieren: Er hat Rechte, die Sie nicht haben (auf einem Knoten oder Server).";
    await expect(refused.getByText(reason)).toBeVisible();
    await expect(
      refused.getByRole("button", { name: "Daten exportieren" }),
    ).toHaveAccessibleDescription(reason);
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await refused.getByText(reason).scrollIntoViewIfNeeded();
    await shot(page, "export-not-dominated-de-320");
  });
});
