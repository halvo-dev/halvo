// TASK-0598: the mail transports, the Servers area, the integrations (paste
// target, telemetry with its payload, profile pictures, reCAPTCHA) and the
// sign-in providers. `integrations=on` shows in the preview what a real panel
// hides until it implements it. Each view: axe in light and dark, no
// horizontal scroll at 320 CSS px with German text, the main path by keyboard.
//
// HALVO_SHOTS=<dir> also writes screenshots (1280 and 390 px, light and dark).
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const MAIL = "/admin/settings/mail?mock=servers";
const SERVERS = "/admin/settings?mock=servers#servers";
const INTEGRATIONS = "/admin/settings?mock=servers&integrations=on#integrations";
const STALE = "/admin/settings?mock=servers&integrations=stale#integrations";
const PROVIDER = "/admin/identity-providers/new?mock=servers&integrations=on";
const TARGET = "https://telemetry.example.com/v1";
const SHOTS = process.env.HALVO_SHOTS;

async function shoot(page: Page, name: string) {
  if (SHOTS === undefined) return;
  for (const width of [1280, 390]) {
    await page.setViewportSize({ width, height: width === 1280 ? 800 : 844 });
    await waitForAnimations(page);
    await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }));
    const dialog = (await page.getByRole("alertdialog").count()) > 0;
    await page.screenshot({
      path: `${SHOTS}/${name}-${width}.png`,
      fullPage: !dialog,
      animations: "disabled",
    });
  }
  await page.setViewportSize({ width: 1280, height: 800 });
}

/** The state in both color schemes: axe, then the screenshots. */
async function check(page: Page, name: string) {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    await waitForAnimations(page);
    await expectNoAxeViolations(page);
    await shoot(page, `${name}-${colorScheme}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
}

async function confirmSudo(page: Page, language: "en" | "de" = "en") {
  const dialog = page.getByRole("dialog", {
    name: language === "en" ? "Confirm it is you" : /Bestätigen Sie/,
  });
  await expect(dialog).toBeVisible();
  await dialog.locator("input[type=password]").focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

async function saveByKeyboard(page: Page) {
  await page.keyboard.press("Enter");
}

test.describe("mail transports", () => {
  // Task: TASK-0598 AC-01
  test("a mail service: who gets the mails, its write-only key and its error", async ({ page }) => {
    await page.goto(MAIL);
    const form = page.getByRole("region", { name: "Mail server" });
    await form.getByLabel("Mail transport").selectOption("postmark");
    await expect(form.locator("[data-warning=mail-service]")).toContainText(
      "Postmark receives every mail in full",
    );
    await form.getByLabel("Postmark server token", { exact: true }).fill("pm-Never-Shown-1");
    await saveByKeyboard(page);
    await confirmSudo(page);
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
    await expect(form.getByLabel("Postmark server token", { exact: true })).toHaveValue("");
    await expect(form.getByText("A value is stored.")).toBeVisible();
    expect(await page.content()).not.toContain("pm-Never-Shown-1");

    const mail = page.getByRole("region", { name: "Test mail" });
    await mail.getByLabel("Recipient").fill("fail@example.com");
    await page.keyboard.press("Enter");
    await expect(mail.locator("[data-test-detail]")).toHaveText(
      "The mail provider returned HTTP 401.",
    );
    await expect(mail.locator("[data-test-result=failed]")).toContainText(
      "Postmark refused the stored key.",
    );
    await check(page, "mail-service");
  });

  // Task: TASK-0598 AC-01
  test("not set up names what is missing", async ({ page }) => {
    await page.goto("/admin/settings/mail?mock=empty");
    await expect(page.locator("[data-empty=mail]")).toContainText(
      "Still missing: SMTP server and Sender address.",
    );
    await expect(page.locator("[data-mail-status=off]")).toBeVisible();
    await check(page, "mail-missing");
  });
});

test.describe("areas", () => {
  test("what applies to every server is one area", async ({ page }) => {
    await page.goto(SERVERS);
    await expect(page.getByRole("region", { name: "Game servers" })).toBeVisible();
    await page.getByRole("switch", { name: "Allow users to create databases" }).focus();
    await page.keyboard.press("Space");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();
    await expect(
      page.getByRole("switch", { name: "Allow users to create databases" }),
    ).not.toBeChecked();
    await check(page, "servers");
  });

  // Task: TASK-0598 AC-03
  test("a panel shows only the integrations it has", async ({ page }) => {
    await page.goto("/admin/settings?mock=servers#integrations");
    const nav = page.getByRole("navigation", { name: "Settings sections" });
    await expect(nav.getByRole("link", { name: "Integrations" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    // Task: TASK-0548 AC-01 AC-03. Paste and telemetry are still to come.
    await expect(page.getByLabel("Source of the pictures")).toBeVisible();
    await expect(page.locator("[data-settings-section]")).toHaveCount(1);
    await page.goto("/admin/settings?mock=servers#sign-in");
    await expect(page.getByLabel("Captcha", { exact: true }).locator("option")).toHaveCount(4);
    await page.goto("/admin/identity-providers/new?mock=servers");
    await expect(page.getByLabel("Kind").locator("option")).toHaveCount(4);
  });
});

test.describe("integrations", () => {
  // Task: TASK-0598 AC-03
  test("each is off and says what leaves the panel", async ({ page }) => {
    await page.goto(INTEGRATIONS);
    await expect(page.locator("[data-integration-state=off]")).toHaveCount(3);
    await expect(page.locator("[data-warning=paste]")).toBeVisible();
    await expect(page.locator("[data-warning=telemetry]")).toBeVisible();
    await check(page, "integrations");

    await page.getByLabel("Source of the pictures").selectOption("gravatar");
    await expect(page.locator("[data-warning=avatars-gravatar]")).toBeVisible();
    await expectNoAxeViolations(page);
  });

  // Task: TASK-0598 AC-02
  test("telemetry by keyboard: address, exact payload, on and off", async ({ page }) => {
    await page.goto(STALE);
    const section = page.getByRole("region", { name: "Telemetry", exact: true });
    const turnOn = section.getByRole("button", { name: "Turn telemetry on…" });
    await expect(turnOn).toHaveAttribute("aria-disabled", "true");
    await page.getByLabel("Address of the telemetry target").fill(TARGET);
    await saveByKeyboard(page);
    await confirmSudo(page);
    await expect(turnOn).toHaveAttribute("aria-disabled", "false");

    await turnOn.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Turn telemetry on?" });
    const payload = dialog.locator("[data-telemetry-payload]");
    await expect(payload).toContainText('"servers": 18');
    await expect(dialog).toContainText(TARGET);
    await check(page, "telemetry-dialog");

    // The instance changed meanwhile: the new payload, not a send.
    const confirm = dialog.getByRole("button", { name: "Turn telemetry on" });
    await confirm.focus();
    await page.keyboard.press("Enter");
    await expect(dialog.getByRole("alert")).toContainText("The data has changed since the preview");
    await expect(payload).toContainText('"servers": 19');
    await confirm.focus();
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(section.locator("[data-integration-state=on]")).toBeVisible();
    const turnOff = section.getByRole("button", { name: "Turn telemetry off" });
    await expect(turnOff).toBeFocused();
    await section.getByText("Show exactly what is sent").click();
    await check(page, "telemetry-on");

    await turnOff.focus();
    await page.keyboard.press("Enter");
    await expect(section.locator("[data-integration-state=off]")).toBeVisible();
    await expect(section.getByRole("button", { name: "Turn telemetry on…" })).toBeFocused();
  });

  // Task: TASK-0598 AC-03
  test("reCAPTCHA says what Google receives", async ({ page }) => {
    await page.goto("/admin/settings?mock=servers&integrations=on#sign-in");
    await page.getByLabel("Captcha", { exact: true }).selectOption("recaptcha");
    await expect(page.locator("[data-warning=captcha-recaptcha]")).toBeVisible();
    await expect(page.getByLabel("reCAPTCHA site key")).toBeVisible();
    await expect(page.getByLabel("Turnstile site key")).toBeHidden();
    await check(page, "recaptcha");
  });

  // Task: TASK-0598 AC-03
  test("a new sign-in provider names its addresses and drops what it cannot do", async ({
    page,
  }) => {
    await page.goto(PROVIDER);
    await page.getByLabel("Kind").selectOption("x");
    await expect(page.locator("[data-warning=idp]")).toContainText("api.x.com");
    await expect(page.getByLabel("Create an account for new users")).toHaveCount(0);
    await check(page, "provider-x");
  });
});

test.describe("German at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const [name, path] of [
    ["mail", MAIL],
    ["servers", SERVERS],
    ["integrations", INTEGRATIONS],
    ["captcha", "/admin/settings?mock=servers&integrations=on#sign-in"],
    ["provider", PROVIDER],
  ] as const) {
    test(`${name} does not scroll sideways and uses the formal address`, async ({ page }) => {
      await page.goto(path);
      const first = page.locator("[data-settings-section], form").first();
      await expect(first).toBeVisible();
      const closed = page.locator("main details:not([open]) > summary");
      for (let left = await closed.count(); left > 0; left -= 1) await closed.first().click();
      await expect(closed).toHaveCount(0);
      await expectNoHorizontalScroll(page);
      await expect(page.locator("main")).not.toContainText(/\b(du|dein|deine|dich|dir)\b/i);
      if (SHOTS !== undefined) await shoot(page, `de-${name}-light`);
    });
  }

  test("the telemetry dialog fits", async ({ page }) => {
    await page.goto(INTEGRATIONS);
    await page.getByLabel("Adresse des Telemetrie-Ziels").fill(TARGET);
    await saveByKeyboard(page);
    await confirmSudo(page, "de");
    await page.getByRole("button", { name: "Telemetrie einschalten …" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Telemetrie einschalten?" });
    await expect(dialog.locator("[data-telemetry-payload]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    const box = await dialog.boundingBox();
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(320);
    await expectNoAxeViolations(page);
  });
});
