// Pictures of accounts, the sign-in with Facebook, X and Bitbucket, and the
// reCAPTCHA check in the mock build (SPEC-0009 AC-34). The preview sends the
// panel's CSP without the hosts of a third party, so Google's script cannot
// load here: the check has to say so. Task: TASK-0601.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const LOBBY = "srv_01jd0000000000000000000001";
const PLAYER = "usr_01jd0000000000000000000002";

/** Every request of the page to another host than its own. */
function recordForeign(page: Page): string[] {
  const seen: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.protocol.startsWith("http") && url.hostname !== "localhost") seen.push(url.href);
  });
  return seen;
}

const avatar = (page: Page, within: string) => page.locator(`${within} [data-slot=avatar]`);

/** The picture is painted, not only requested. */
async function expectPicture(page: Page, within: string) {
  await expect(page.locator(`${within} [data-slot=avatar][data-picture]`).first()).toBeVisible();
}

test.describe("pictures of accounts", () => {
  // Task: TASK-0601 AC-01
  test("the shell and the account page show the own picture", async ({ page }) => {
    await page.goto("/account?mock=avatars");
    await expectPicture(page, "[data-account-block]");
    await expectPicture(page, "[data-account-identity]");
  });

  // Task: TASK-0601 AC-01
  test("a picture that is gone leaves the initials in the same place", async ({ page }) => {
    await page.goto(`/servers/${LOBBY}/subusers?mock=avatars`);
    const shown = page.locator("[data-subuser=sub_01jd0000000000000000000001]");
    const gone = page.locator("[data-subuser=sub_01jd0000000000000000000002]");
    await expect(shown.locator("[data-slot=avatar]")).toHaveAttribute("data-picture", "");
    await expect(gone.locator("[data-slot=avatar]")).toHaveText("MF");
    await expect(gone.locator("[data-slot=avatar] img")).toHaveCount(0);
    const [a, b] = await Promise.all(
      [shown, gone].map((row) => row.locator("[data-slot=avatar]").boundingBox()),
    );
    expect([a?.x, a?.width, a?.height]).toEqual([b?.x, b?.width, b?.height]);
  });

  // Task: TASK-0601 AC-01
  test("the user page and the activity show it beside the name", async ({ page }) => {
    await page.goto(`/admin/users/${PLAYER}?mock=avatars`);
    await expectPicture(page, "[data-slot=page-header]");
    await page.goto("/admin/activity");
    await expectPicture(page, "[data-event='admin:settings.update']");
  });

  // Task: TASK-0601 AC-01
  test("on a phone the picture stays on the line of a long address", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/servers/${LOBBY}/activity?mock=avatars`);
    const entry = page.getByRole("article").filter({ hasText: "moderatorin.fuer.die" }).first();
    const picture = await entry.locator("[data-slot=avatar]").first().boundingBox();
    const name = await entry
      .locator("strong")
      .first()
      .evaluate((element) => {
        const line = element.getClientRects()[0];
        return line === undefined ? undefined : { top: line.top, left: line.left };
      });
    expect(Math.abs((name?.top ?? 1000) - (picture?.y ?? 0))).toBeLessThan(8);
    expect(name?.left ?? 0).toBeGreaterThan((picture?.x ?? 0) + (picture?.width ?? 0));
  });

  // Task: TASK-0601 AC-01
  test("a panel without pictures gets the initials and no request for one", async ({ page }) => {
    const pictures: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes("/avatars/")) pictures.push(request.url());
    });
    await page.goto("/account?mock=servers");
    await expect(avatar(page, "[data-account-identity]")).toHaveText("AD");
    await expect(avatar(page, "[data-account-block]")).toHaveText("AD");
    await page.goto("/admin/activity");
    await expect(page.locator("[data-event='admin:settings.update']")).toBeVisible();
    await expect(avatar(page, "[data-event]")).toHaveCount(0);
    expect(pictures).toEqual([]);
  });
});

test.describe("the login page", () => {
  // Task: TASK-0601 AC-02
  test("with captcha and providers off nothing goes to a third party", async ({ page }) => {
    const foreign = recordForeign(page);
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("button", { name: "Sign in", exact: true })).toBeVisible();
    await page.waitForLoadState("networkidle");
    await expect(page.getByRole("link", { name: /^Sign in with/ })).toHaveCount(0);
    await expect(page.getByRole("group", { name: "Security check" })).toHaveCount(0);
    expect(foreign).toEqual([]);
  });

  // Task: TASK-0601 AC-02
  test("offers the configured providers and contacts none before the click", async ({ page }) => {
    const foreign = recordForeign(page);
    await page.goto("/login?mock=login-providers");
    const others = page.getByRole("region", { name: "Other ways to sign in" });
    await expect(others.getByRole("link")).toHaveText([
      "Sign in with Facebook",
      "Sign in with X",
      "Sign in with Bitbucket",
    ]);
    await page.waitForLoadState("networkidle");
    expect(foreign).toEqual([]);
  });

  for (const path of ["/login", "/password-reset", "/account-setup"]) {
    // Task: TASK-0601 AC-02
    test(`${path}: a reCAPTCHA that cannot load says so and can be tried again`, async ({
      page,
    }) => {
      const foreign = recordForeign(page);
      await page.goto(`${path}?mock=captcha-recaptcha`);
      const check = page.getByRole("group", { name: "Security check" });
      await expect(check).toHaveAttribute("data-captcha-state", "failed");
      await expect(check.getByText(/provided by Google reCAPTCHA/)).toBeVisible();
      // The live region a screen reader follows.
      await expect(check.getByRole("status")).toContainText(
        "The Google security check could not be loaded.",
      );
      expect(new Set(foreign)).toEqual(
        new Set(["https://www.google.com/recaptcha/api.js?render=explicit&hl=en"]),
      );
      const before = foreign.length;
      await check.getByRole("button", { name: "Try the security check again" }).press("Enter");
      await expect.poll(() => foreign.length).toBeGreaterThan(before);
      await expect(check).toHaveAttribute("data-captcha-state", "failed");
    });
  }

  // Task: TASK-0601 AC-02
  test("a required reCAPTCHA that cannot load sends nothing", async ({ page }) => {
    const posts: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes("/auth/login")) {
        posts.push(request.url());
      }
    });
    await page.goto("/login?mock=captcha-recaptcha");
    await page.getByLabel("Username or email address").fill("admin");
    await page.getByLabel("Password").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    await expect(page.getByRole("alert")).toContainText(
      "Not signed in: the security check did not work. Try it again below.",
    );
    await expect(page.getByRole("button", { name: "Try the security check again" })).toBeFocused();
    expect(posts).toEqual([]);
  });
});

/**
 * Stands in for Google's script, which cannot load here (see above): the element
 * the app adds for it "loads" at once. The badge has Google's size, and the
 * check answers only when the test calls `window.passRecaptcha`.
 */
function installFakeGoogle() {
  const widgets: { callback: (token: string) => void }[] = [];
  const google = {
    ready: (callback: () => void) => callback(),
    render: (element: HTMLElement, options: { callback: (token: string) => void }) => {
      const badge = document.createElement("div");
      badge.style.width = "256px";
      badge.style.height = "60px";
      badge.textContent = "badge";
      element.append(badge);
      return widgets.push(options) - 1;
    },
    execute: (id: number) => {
      const passRecaptcha = () => widgets[id]?.callback("token-of-the-mock");
      Object.assign(window, { passRecaptcha });
    },
    reset: () => {},
  };
  const append = Element.prototype.append;
  Element.prototype.append = function (...nodes) {
    const [node] = nodes;
    if (node instanceof HTMLScriptElement && node.dataset.captcha === "recaptcha") {
      Object.assign(window, { grecaptcha: google });
      node.dispatchEvent(new Event("load"));
      return;
    }
    append.apply(this, nodes);
  };
}

test.describe("reCAPTCHA with a script that loads", () => {
  test.beforeEach(({ page }) => page.addInitScript(installFakeGoogle));

  async function send(page: Page) {
    await page.goto("/login?mock=captcha-recaptcha");
    const check = page.getByRole("group", { name: "Security check" });
    await expect(check).toContainText("The security check runs when you continue.");
    await page.getByLabel("Username or email address").fill("admin");
    await page.getByLabel("Password").fill(MOCK_PASSWORD);
    await page.keyboard.press("Enter");
    return check;
  }
  const pass = (page: Page) =>
    page.evaluate(() => (window as unknown as { passRecaptcha: () => void }).passRecaptcha());

  // Task: TASK-0601 AC-02
  test("checks when the form is sent and signs in", async ({ page }) => {
    const check = await send(page);
    await expect(check).toContainText("The security check is running.");
    await pass(page);
    await expect(page).not.toHaveURL(/login/);
  });

  // Task: TASK-0601 AC-02
  test("a closed task leaves a way on, by keyboard and announced", async ({ page }) => {
    const check = await send(page);
    await expect(check.getByRole("status")).toContainText("Google may show you a task now.");
    await expectNoAxeViolations(page);
    await check.getByRole("button", { name: "Try the security check again" }).press("Enter");
    await expect(page.getByRole("alert")).toContainText("Complete the security check first.");
    await expect(check).toBeFocused();
    await page.getByLabel("Password").press("Enter");
    await expect(check).toContainText("The security check is running.");
    await pass(page);
    await expect(page).not.toHaveURL(/login/);
  });

  test.describe("320 CSS px, German", () => {
    test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
    // Task: TASK-0601 AC-02
    test("the badge fits the form", async ({ page }) => {
      await page.goto("/login?mock=captcha-recaptcha");
      const badge = page.getByText("badge", { exact: true });
      await expect(badge).toBeVisible();
      // Nothing of it is cut off: its place clips what is wider.
      const cut = await badge.evaluate((element) => {
        const place = element.parentElement?.parentElement;
        if (place == null) throw new Error("no place");
        return place.scrollWidth - place.clientWidth;
      });
      expect(cut).toBe(0);
      await expectNoHorizontalScroll(page);
    });
  });
});

const views: { name: string; path: string; ready: (page: Page) => Promise<void> }[] = [
  {
    name: "account",
    path: "/account?mock=avatars",
    ready: (page) => expectPicture(page, "[data-account-identity]"),
  },
  {
    name: "subusers",
    path: `/servers/${LOBBY}/subusers?mock=avatars`,
    ready: (page) => expectPicture(page, "[data-subuser]"),
  },
  {
    name: "user page",
    path: `/admin/users/${PLAYER}?mock=avatars`,
    ready: (page) => expectPicture(page, "[data-slot=page-header]"),
  },
  {
    name: "activity",
    path: "/admin/activity?mock=avatars",
    ready: (page) => expectPicture(page, "[data-event]"),
  },
  {
    name: "login with providers",
    path: "/login?mock=login-providers",
    ready: (page) => expect(page.getByRole("link", { name: /Bitbucket/ })).toBeVisible(),
  },
  {
    name: "login with reCAPTCHA",
    path: "/login?mock=captcha-recaptcha",
    ready: (page) => expect(page.locator("[data-captcha-state=failed]")).toBeVisible(),
  },
];

for (const view of views) {
  for (const theme of ["light", "dark"] as const) {
    // Task: TASK-0601 AC-01, AC-02
    test(`axe: ${view.name} (${theme})`, async ({ page }) => {
      // The stored choice decides, not the system (theme.ts).
      await page.addInitScript((value) => localStorage.setItem("halvo.theme", value), theme);
      await page.goto(view.path);
      await view.ready(page);
      await expect(page.locator("html.dark")).toHaveCount(theme === "dark" ? 1 : 0);
      await expectNoAxeViolations(page);
    });
  }

  test.describe("320 CSS px, German", () => {
    test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
    // Task: TASK-0601 AC-01, AC-02
    test(`${view.name} does not scroll sideways`, async ({ page }) => {
      await page.goto(view.path);
      await view.ready(page);
      await expectNoHorizontalScroll(page);
    });
  });
}
