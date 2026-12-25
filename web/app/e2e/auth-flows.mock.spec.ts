// SPEC-0008 AC-14 (auth part, TASK-0100): password reset, account setup with
// resend, and the account activity in the mock build — keyboard only, axe in
// light and dark, reflow at 320 CSS px with German text.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, RETRIED_ERROR_TIMEOUT, recordCspViolations } from "./helpers";

/** Must match MOCK_RESET_TOKEN and MOCK_SETUP_TOKEN in src/mocks/auth-flows.ts (fixtures). */
const RESET_TOKEN = "mock-reset-token-0123456789abcdefghijklmnopqrstuv";
const SETUP_TOKEN = "mock-setup-token-0123456789abcdefghijklmnopqrstuv";
const NEW_PASSWORD = "a brand new passphrase for the panel";

/** Tabs forward until `target` has focus (at most 30 steps). */
async function tabTo(page: Page, target: ReturnType<Page["getByRole"]>) {
  for (let step = 0; step < 30; step += 1) {
    if (await target.evaluate((element) => element === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  await expect(target).toBeFocused();
}

// AC: SPEC-0008 AC-14
test("forgot password: request and confirm with the keyboard only, then sign in", async ({
  page,
}) => {
  await page.goto("/login?mock=fresh");
  const forgot = page.getByRole("link", { name: "Forgot your password?" });
  await tabTo(page, forgot);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Reset your password" })).toBeFocused();

  await tabTo(page, page.getByLabel("Email address"));
  await page.keyboard.type("admin@example.com");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Check your inbox" })).toBeFocused();
  await expectNoAxeViolations(page);

  // The link of the reset mail; the token leaves the address bar at once.
  await page.goto(`/password-reset/confirm#token=${RESET_TOKEN}`);
  await expect(page.getByLabel("New password", { exact: true })).toBeVisible();
  await expect.poll(() => page.url()).not.toContain(RESET_TOKEN);
  await tabTo(page, page.getByLabel("New password", { exact: true }));
  await page.keyboard.type(NEW_PASSWORD);
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Repeat the new password")).toBeFocused();
  await page.keyboard.type(NEW_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Your password was reset" })).toBeFocused();
  const storage = await page.evaluate(() =>
    JSON.stringify({ ...window.sessionStorage, ...window.localStorage }),
  );
  expect(storage).not.toContain(RESET_TOKEN);

  await tabTo(page, page.getByRole("link", { name: "Sign in" }));
  await page.keyboard.press("Enter");
  await page.getByLabel("Username or email address").fill("admin");
  await page.getByLabel("Password").fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("not correct");
  await page.getByLabel("Password").fill(NEW_PASSWORD);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page).toHaveURL(/\/servers$/);
});

// AC: SPEC-0008 AC-14
test("account setup with a used link falls back to the resend form", async ({ page }) => {
  await page.goto("/account-setup?mock=fresh#token=already-used-token");
  await page.getByLabel("New password", { exact: true }).fill(NEW_PASSWORD);
  await page.getByLabel("Repeat the new password").fill(NEW_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "This setup link does not work" })).toBeFocused();
  await page.getByLabel("Email address").fill("new.player@example.com");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Check your inbox" })).toBeFocused();
});

// AC: SPEC-0008 AC-14
test("a token in the query is refused and leaves the address bar", async ({ page }) => {
  const sent: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST") sent.push(request.postData() ?? "");
  });
  await page.goto(`/password-reset/confirm?token=${RESET_TOKEN}`);
  await expect(page.getByRole("heading", { name: "This reset link does not work" })).toBeVisible();
  await expect.poll(() => page.url()).not.toContain(RESET_TOKEN);
  expect(sent.join("\n")).not.toContain(RESET_TOKEN);
});

// AC: SPEC-0008 AC-14
test("account setup with a working link", async ({ page }) => {
  await page.goto(`/account-setup?mock=fresh#token=${SETUP_TOKEN}`);
  await expect.poll(() => page.url()).not.toContain(SETUP_TOKEN);
  await page.getByLabel("New password", { exact: true }).fill(NEW_PASSWORD);
  await page.getByLabel("Repeat the new password").fill(NEW_PASSWORD);
  await page.getByRole("button", { name: "Set up account" }).press("Enter");
  await expect(page.getByRole("heading", { name: "Your account is set up" })).toBeFocused();
});

// AC: SPEC-0008 AC-14
test("account activity: tabs, older events and values as text", async ({ page }) => {
  await page.goto("/account?mock=servers");
  const activity = page
    .getByRole("navigation", { name: "Account sections" })
    .getByRole("link", { name: "Activity" });
  await activity.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Account activity" })).toBeFocused();
  const list = page.getByRole("list", { name: "Account activity" });
  // TASK-0286: runs of identical sign-ins collapse, so 50 events give fewer rows.
  await expect(list.locator("[data-run]").first()).toBeVisible();
  // A recorded path with markup is shown as text (T-B07).
  await expect(list.getByText("<img src=x onerror=alert(1)>.yml", { exact: false })).toBeVisible();
  await expect(page.locator("main img")).toHaveCount(0);
  const more = page.getByRole("button", { name: "Load older activity" });
  await more.focus();
  await page.keyboard.press("Enter");
  await expect(more).toBeHidden();
  // The button left with the last page: focus is on the first new event (its details
  // button, or the toggle of the run it sits in), not on <body>.
  await expect(list.locator("article button:focus")).toHaveCount(1);
});

interface AuthState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: AuthState[] = [
  {
    name: "/password-reset with a field error",
    open: async (page) => {
      await page.goto("/password-reset?mock=fresh");
      await page.getByRole("button", { name: "Send reset link" }).click();
      await expect(page.getByLabel("Email address")).toHaveAttribute("aria-invalid", "true");
    },
  },
  {
    name: "/password-reset rate limited",
    open: async (page) => {
      await page.goto("/password-reset?mock=fresh");
      await page.getByLabel("Email address").fill("limited@example.com");
      await page.getByRole("button", { name: "Send reset link" }).click();
      await expect(page.getByRole("alert")).toContainText("Too many requests for links");
    },
  },
  {
    name: "/password-reset/confirm with field errors",
    open: async (page) => {
      await page.goto(`/password-reset/confirm?mock=fresh#token=${RESET_TOKEN}`);
      await page.getByLabel("New password", { exact: true }).fill("short");
      await page.getByRole("button", { name: "Save new password" }).click();
      await expect(page.getByLabel("New password", { exact: true })).toHaveAttribute(
        "aria-invalid",
        "true",
      );
    },
  },
  {
    name: "/password-reset/confirm without a token",
    open: async (page) => {
      await page.goto("/password-reset/confirm?mock=fresh");
      await expect(
        page.getByRole("heading", { name: "This reset link does not work" }),
      ).toBeVisible();
    },
  },
  {
    name: "/account-setup with a token",
    open: async (page) => {
      await page.goto(`/account-setup?mock=fresh#token=${SETUP_TOKEN}`);
      await expect(page.getByLabel("New password", { exact: true })).toBeVisible();
    },
  },
  {
    name: "/account-setup resend sent",
    open: async (page) => {
      await page.goto("/account-setup?mock=fresh");
      await page.getByLabel("Email address").fill("new.player@example.com");
      await page.getByRole("button", { name: "Send setup link" }).click();
      await expect(page.getByRole("heading", { name: "Check your inbox" })).toBeVisible();
    },
  },
  {
    name: "/account/activity filled",
    open: async (page) => {
      await page.goto("/account/activity?mock=servers");
      await expect(page.getByRole("list", { name: "Account activity" })).toBeVisible();
    },
  },
  {
    name: "/account/activity empty",
    open: async (page) => {
      await page.goto("/account/activity?mock=empty");
      await expect(page.getByText(/No activity recorded yet/)).toBeVisible();
    },
  },
  {
    name: "/account/activity loading",
    open: async (page) => {
      await page.goto("/account/activity?mock=loading");
      await expect(page.getByText("Loading account activity…")).toBeAttached();
    },
  },
  {
    name: "/account/activity error",
    open: async (page) => {
      await page.goto("/account/activity?mock=error");
      await expect(page.getByRole("alert")).toContainText(
        "The account activity could not be loaded",
        { timeout: RETRIED_ERROR_TIMEOUT },
      );
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0008 AC-14
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, (page: Page) => Promise<void>][] = [
    [
      "/password-reset?mock=fresh",
      async (page) => {
        await page
          .getByLabel("E-Mail-Adresse")
          .fill("ein.sehr.langer.name.mit.vielen.punkten@example.com");
        await page.getByRole("button", { name: "Link zum Zurücksetzen senden" }).click();
        await expect(
          page.getByRole("heading", { name: "Sehen Sie in Ihr Postfach" }),
        ).toBeVisible();
      },
    ],
    [
      `/password-reset/confirm?mock=fresh#token=${RESET_TOKEN}`,
      async (page) => {
        await page.getByRole("button", { name: "Neues Passwort speichern" }).click();
        await expect(page.getByLabel("Neues Passwort", { exact: true })).toHaveAttribute(
          "aria-invalid",
          "true",
        );
      },
    ],
    [
      "/password-reset/confirm?mock=fresh",
      async (page) => {
        await expect(
          page.getByRole("heading", { name: "Dieser Link zum Zurücksetzen funktioniert nicht" }),
        ).toBeVisible();
      },
    ],
    [
      "/account-setup?mock=fresh",
      async (page) => {
        await expect(page.getByLabel("E-Mail-Adresse")).toBeVisible();
      },
    ],
    [
      "/account/activity?mock=servers",
      async (page) => {
        // TASK-0286: the long server name is in the entry's details (a sheet at 320 px).
        await page
          .getByRole("button", { name: /^Details:/ })
          .first()
          .click();
        await expect(page.getByRole("dialog").getByText(/Survival-Weltenbummler/)).toBeVisible();
      },
    ],
  ];

  for (const [path, ready] of pages) {
    // AC: SPEC-0008 AC-14
    test(`${path} does not scroll horizontally`, async ({ page }) => {
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }
});

// Alpenglow: the panorama behind sign-in, the small auth pages and the setup.
test.describe("panorama scene", () => {
  const pages = [
    { url: "/login?mock=fresh", crop: "sign-in" },
    { url: "/password-reset?mock=fresh", crop: "calm" },
    { url: "/setup?mock=setup", crop: "calm" },
  ] as const;

  for (const { url, crop } of pages) {
    test(`${url}: decorative, behind the card, no layout shift, no CSP violation`, async ({
      page,
    }) => {
      const violations = await recordCspViolations(page);
      await page.addInitScript(() => {
        const shifts: number[] = [];
        Object.defineProperty(window, "__shifts", { value: shifts });
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            shifts.push((entry as PerformanceEntry & { value: number }).value);
          }
        }).observe({ type: "layout-shift", buffered: true });
      });
      await page.goto(url);
      await expect(page.locator("input").first()).toBeVisible();
      const scene = page.locator("[data-slot=panorama-scene]");
      await expect(scene).toHaveAttribute("aria-hidden", "true");
      await expect(scene).toHaveAttribute("data-crop", crop);
      const image = scene.locator("img");
      await expect(image).toHaveAttribute("alt", "");
      await expect
        .poll(() => image.evaluate((element: HTMLImageElement) => element.naturalWidth))
        .toBeGreaterThan(0);
      expect(
        await scene.evaluate((element) => {
          const style = getComputedStyle(element);
          return [style.position, style.pointerEvents, style.zIndex];
        }),
      ).toEqual(["fixed", "none", "-10"]);
      expect(
        await page.evaluate(() => (window as unknown as { __shifts: number[] }).__shifts),
      ).toEqual([]);
      expect(await violations()).toEqual([]);
    });
  }

  test("forced colours drop the picture", async ({ page }) => {
    await page.emulateMedia({ forcedColors: "active" });
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.locator("[data-slot=panorama-scene] img")).toBeHidden();
  });

  test("the inputs stay where they are when a late captcha error grows the card", async ({
    page,
  }) => {
    for (const viewport of [
      { width: 1440, height: 1000 },
      { width: 390, height: 844 },
    ]) {
      await page.setViewportSize(viewport);
      await page.goto("/login?mock=fresh");
      const input = page.locator("input[name=identifier]");
      await expect(input).toBeVisible();
      const before = await input.boundingBox();
      await page.goto("/login?mock=captcha-limited");
      await expect(page.locator("[data-captcha-state=failed]")).toBeVisible();
      expect(await input.boundingBox()).toEqual(before);
    }
  });
});
