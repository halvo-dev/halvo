// SPEC-0009 AC-15 (TASK-0154), D15, D48, D59: the captcha on login, password
// reset and account setup in the mock build. The proof of work runs in the
// real Web Worker of the bundle against real v1 challenges (difficulty 18);
// Cloudflare is never contacted while Turnstile is off (network assertion).
// Keyboard only, axe in light and dark, reflow at 320 CSS px with German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, recordCspViolations, signInWithKeyboard } from "./helpers";

const CLOUDFLARE = /cloudflare/i;

/** Every request of the page and its workers to a Cloudflare host, by two independent means. */
function recordCloudflare(page: Page): () => Promise<string[]> {
  const seen: string[] = [];
  page.on("request", (request) => {
    if (CLOUDFLARE.test(new URL(request.url()).hostname)) seen.push(request.url());
  });
  return async () => [
    ...seen,
    ...(await page.evaluate(() =>
      performance
        .getEntriesByType("resource")
        .map((entry) => entry.name)
        .filter((name) => /cloudflare/i.test(new URL(name).hostname)),
    )),
    ...(await page.evaluate(() =>
      [...document.querySelectorAll("script[src], iframe[src]")]
        .map((element) => element.getAttribute("src") ?? "")
        .filter((src) => /cloudflare/i.test(src)),
    )),
  ];
}

function check(page: Page) {
  return page.getByRole("group", { name: "Security check" });
}

/** The visible status line of the check (the live region only announces what needs attention). */
function statusLine(page: Page) {
  return check(page).locator("[data-captcha-status]");
}

async function expectCaptchaState(page: Page, state: string) {
  await expect(check(page)).toHaveAttribute("data-captcha-state", state, { timeout: 30_000 });
}

test.describe("captcha off (default, D59)", () => {
  for (const path of ["/login", "/password-reset", "/account-setup"]) {
    // AC: SPEC-0009 AC-15
    test(`${path} shows no check and contacts no Cloudflare host`, async ({ page }) => {
      const cloudflare = recordCloudflare(page);
      await page.goto(`${path}?mock=fresh`);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await page.waitForLoadState("networkidle");
      await expect(check(page)).toHaveCount(0);
      expect(await cloudflare()).toEqual([]);
    });
  }
});

test.describe("proof of work (D48)", () => {
  // AC: SPEC-0009 AC-15
  test("solves in a Web Worker, contacts no Cloudflare host, and signs in with the keyboard", async ({
    page,
  }) => {
    const cloudflare = recordCloudflare(page);
    const csp = await recordCspViolations(page);
    const worker = page.waitForEvent("worker");
    await page.goto("/login?mock=captcha-pow");
    expect((await worker).url()).toMatch(/pow\.worker/);
    // The page stays usable while the worker searches.
    await page.getByLabel("Username or email address").focus();
    await page.keyboard.type("admin");
    await expect(page.getByLabel("Username or email address")).toHaveValue("admin");
    await expectCaptchaState(page, "solved");
    await expect(statusLine(page)).toHaveText("Security check passed.");
    // The routine pass on page load is not announced (it would interrupt reading the form).
    await expect(check(page).getByRole("status")).toBeEmpty();

    await page.keyboard.press("Tab");
    await page.keyboard.type(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/servers$/);
    expect(await cloudflare()).toEqual([]);
    expect(await csp()).toEqual([]);
  });

  // AC: SPEC-0009 AC-15
  test("a wrong password spends the proof; the next attempt solves a fresh one", async ({
    page,
  }) => {
    await page.goto("/login?mock=captcha-pow");
    await expectCaptchaState(page, "solved");
    await page.getByLabel("Username or email address").fill("admin");
    await page.getByLabel("Password").fill("not the password");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("alert")).toContainText("not correct");
    await expectCaptchaState(page, "solved");
    await page.getByLabel("Password").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/servers$/);
  });

  // AC: SPEC-0009 AC-15
  test("an expired proof is replaced when the form is sent (retry on expiry)", async ({ page }) => {
    await page.clock.install();
    await page.goto("/login?mock=captcha-pow");
    await expectCaptchaState(page, "solved");
    await page.clock.fastForward("05:00");
    await expectCaptchaState(page, "expired");
    await expect(statusLine(page)).toHaveText(
      "The security check has expired. It runs again when you continue.",
    );
    await expect(check(page).getByRole("status")).toHaveText(
      "The security check has expired. It runs again when you continue.",
    );
    await expectNoAxeViolations(page);
    await signInWithKeyboard(page);
    await expect(page).toHaveURL(/\/servers$/);
  });

  // AC: SPEC-0009 AC-15
  test("a failed check offers Try again with the keyboard", async ({ page }) => {
    await page.goto("/login?mock=captcha-limited");
    await expectCaptchaState(page, "failed");
    await expect(check(page).getByRole("status")).toHaveText(
      "Too many security checks were requested. Try again in 2 seconds.",
    );
    const retry = page.getByRole("button", { name: "Try the security check again" });
    // Password → "stay signed in" → the check's retry button.
    await page.getByLabel("Password").focus();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Tab");
    await expect(retry).toBeFocused();
    // Until the Retry-After has passed the button does nothing (the panel would refuse).
    await expect(retry).toHaveAttribute("aria-disabled", "true");
    await expect(retry).not.toHaveAttribute("aria-disabled", "true", { timeout: 10_000 });
    await page.keyboard.press("Enter");
    await expectCaptchaState(page, "solved");
  });

  // AC: SPEC-0009 AC-15
  test("password reset and account setup send their own proof", async ({ page }) => {
    await page.goto("/password-reset?mock=captcha-pow");
    await expectCaptchaState(page, "solved");
    await page.getByLabel("Email address").focus();
    await page.keyboard.type("admin@example.com");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "Check your inbox" })).toBeFocused();

    await page.goto("/account-setup");
    await expectCaptchaState(page, "solved");
    await page.getByLabel("Email address").focus();
    await page.keyboard.type("new.player@example.com");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "Check your inbox" })).toBeFocused();
  });
});

test.describe("Turnstile (D59)", () => {
  // AC: SPEC-0009 AC-15
  test("shows the Cloudflare notice and loads the script only now", async ({ page }) => {
    const cloudflare = recordCloudflare(page);
    await page.goto("/login?mock=captcha-turnstile");
    await expect(check(page).getByText(/provided by Cloudflare Turnstile/)).toBeVisible();
    await expect
      .poll(cloudflare)
      .toContain("https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit");
    // The preview's CSP is the panel's (script-src 'self'): the script cannot load
    // there, and the page says so instead of hanging.
    await expectCaptchaState(page, "failed");
    await expect(check(page).getByRole("status")).toContainText(
      "contact an administrator of this panel",
    );
    await expect(
      check(page).getByRole("link", { name: "Cloudflare's privacy policy" }),
    ).toBeVisible();
    const posts: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes("/auth/login"))
        posts.push(request.url());
    });
    await page.getByLabel("Username or email address").fill("admin");
    await page.getByLabel("Password").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    // D94: the required check failed again, so nothing is sent; focus goes to Try again.
    await expect(page.getByRole("alert")).toContainText(
      "Not signed in: the security check did not work. Try it again below.",
    );
    await expect(page.getByRole("button", { name: "Try the security check again" })).toBeFocused();
    expect(posts).toEqual([]);
  });
});

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "/login solving",
    open: async (page) => {
      await page.goto("/login?mock=captcha-pow");
      await expect(check(page)).toBeVisible();
    },
  },
  {
    name: "/login solved",
    open: async (page) => {
      await page.goto("/login?mock=captcha-pow");
      await expectCaptchaState(page, "solved");
    },
  },
  {
    name: "/login failed",
    open: async (page) => {
      await page.goto("/login?mock=captcha-limited");
      await expectCaptchaState(page, "failed");
    },
  },
  {
    name: "/login Turnstile notice",
    open: async (page) => {
      await page.goto("/login?mock=captcha-turnstile");
      await expectCaptchaState(page, "failed");
      await expect(check(page).getByText(/provided by Cloudflare Turnstile/)).toBeVisible();
    },
  },
  {
    name: "/password-reset solved",
    open: async (page) => {
      await page.goto("/password-reset?mock=captcha-pow");
      await expectCaptchaState(page, "solved");
    },
  },
  {
    name: "/account-setup solved",
    open: async (page) => {
      await page.goto("/account-setup?mock=captcha-pow");
      await expectCaptchaState(page, "solved");
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0009 AC-15
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  for (const [path, state] of [
    ["/login?mock=captcha-pow", "solved"],
    ["/login?mock=captcha-limited", "failed"],
    ["/login?mock=captcha-turnstile", "failed"],
    ["/password-reset?mock=captcha-pow", "solved"],
    ["/account-setup?mock=captcha-limited", "failed"],
  ] as const) {
    // AC: SPEC-0009 AC-15
    test(`${path} (${state}) does not scroll horizontally`, async ({ page }) => {
      await page.goto(path);
      const group = page.getByRole("group", { name: "Sicherheitsprüfung" });
      await expect(group).toHaveAttribute("data-captcha-state", state, { timeout: 30_000 });
      await expectNoHorizontalScroll(page);
      const box = await group.boundingBox();
      expect(box?.x ?? -1).toBeGreaterThanOrEqual(0);
      expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(320);
      // German copy uses the formal "Sie" (SPEC-0009 D81).
      expect((await group.textContent()) ?? "").not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
    });
  }
});

test.describe("admin captcha setting (D15, D59)", () => {
  // AC: SPEC-0009 AC-15
  test("explains the choices and warns about Cloudflare", async ({ page }) => {
    await page.goto("/admin/settings?mock=servers#sign-in");
    const section = page.getByRole("region", { name: "Sign-in protection" });
    // Task: TASK-0305 AC-01
    // The choices are explained behind a disclosure (density rule 5).
    await section.getByText("What the choices mean").click();
    await expect(section.getByText(/no third party is involved/)).toBeVisible();
    await section.getByLabel("Captcha", { exact: true }).selectOption("turnstile");
    await expect(section.locator("[data-warning=captcha-turnstile]")).toBeVisible();
    await expectNoAxeViolations(page);
  });

  // AC: SPEC-0009 AC-15
  test("saves the root-only captcha setting through the sudo dialog (D49)", async ({ page }) => {
    await page.goto("/admin/settings?mock=servers#sign-in");
    const section = page.getByRole("region", { name: "Sign-in protection" });
    await section.getByLabel("Captcha", { exact: true }).selectOption("pow");
    await page
      .getByRole("region", { name: "Unsaved changes" })
      .getByRole("button", { name: "Save" })
      .focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
    await expect(dialog).toBeVisible();
    await dialog
      .getByLabel("Password", { exact: true })
      .and(page.locator("input[type=password]"))
      .focus();
    await page.keyboard.type(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("status").filter({ hasText: "Settings saved." })).toBeVisible();

    // The public pages now ask for the proof of work (the mock reads the same store).
    await page.goto("/password-reset");
    await expect(check(page)).toHaveAttribute("data-captcha-kind", "pow", { timeout: 30_000 });
  });
});
