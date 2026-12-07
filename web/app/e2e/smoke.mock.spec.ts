import { expect, test } from "@playwright/test";
import {
  followLink,
  MOCK_PASSWORD,
  openNavGroup,
  recordCspViolations,
  signInWithKeyboard,
} from "./helpers";

test("without a session /servers redirects to /login and returns after sign-in", async ({
  page,
}) => {
  await page.goto("/servers?mock=fresh");
  await expect(page).toHaveURL(/\/login\?next=/);
  await expect(page.getByRole("heading", { level: 1, name: "Sign in to Halvo" })).toBeVisible();
  await signInWithKeyboard(page);
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  await expect(page).toHaveURL(/\/servers/);
  await expect(page).toHaveTitle("Servers · Halvo");
});

test("login shows invalid credentials and rate limiting distinctly", async ({ page }) => {
  await page.goto("/login?mock=fresh");
  await page.getByLabel("Username or email address").fill("admin");
  await page.getByLabel("Password").fill("not the password");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("alert")).toHaveText(
    "The username, email address or password is not correct.",
  );
  await page.getByLabel("Username or email address").fill("locked");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("alert")).toHaveText(
    "Too many sign-in attempts. Try again in 90 seconds.",
  );
});

test("a correct password of an account with a second factor continues at the second step", async ({
  page,
}) => {
  // SPEC-0009 D1: no silent success and no dead end; auth-account.mock.spec.ts drives the step.
  await page.goto("/login?mock=mfa");
  await page.getByLabel("Username or email address").fill("admin");
  await page.getByLabel("Password").fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page).toHaveURL(/\/login\/mfa$/);
  await expect(page.getByRole("heading", { level: 1, name: "Confirm it is you" })).toBeVisible();
});

test("sidebar navigation moves focus to the page heading", async ({ page }) => {
  await page.goto("/servers?mock=servers");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  const nav = page.getByRole("navigation", { name: "Main" });
  await openNavGroup(page, "Infrastructure");
  await nav.getByRole("link", { name: "Nodes" }).focus();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/admin\/nodes$/);
  const heading = page.getByRole("heading", { level: 1, name: "Nodes" });
  await expect(heading).toBeFocused();
  // The focus indicator is visible (keyboard navigation → :focus-visible):
  // a 2 px underline in the ring colour instead of a box (page audit §3.9).
  // The outline stays solid but transparent, so forced colours draw a ring.
  // Task: TASK-0282 AC-03
  await expect(heading).toHaveCSS("text-decoration-line", "underline");
  await expect(heading).toHaveCSS("text-decoration-thickness", "2px");
  await expect(heading).toHaveCSS("outline-style", "solid");
  await expect(heading).toHaveCSS("outline-color", "rgba(0, 0, 0, 0)");
  const ring = await heading.evaluate((element) =>
    getComputedStyle(element).getPropertyValue("--ring").trim(),
  );
  expect(ring).not.toBe("");
  const decoration = await heading.evaluate(
    (element) => getComputedStyle(element).textDecorationColor,
  );
  const ringColor = await heading.evaluate((element, value) => {
    const probe = document.createElement("span");
    probe.style.color = value;
    element.append(probe);
    const color = getComputedStyle(probe).color;
    probe.remove();
    return color;
  }, ring);
  expect(decoration).toBe(ringColor);
  await nav.getByRole("link", { name: "Servers", exact: true }).focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeFocused();
  await expect(nav.getByRole("link", { name: "Servers", exact: true })).toHaveAttribute(
    "aria-current",
    "page",
  );
});

test("the skip link moves focus to the main content", async ({ page }) => {
  await page.goto("/servers?mock=servers");
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "Skip to main content" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.locator("main#main")).toBeFocused();
});

test("unknown paths show the 404 page", async ({ page }) => {
  await page.goto("/does-not-exist?mock=servers");
  await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
  await followLink(page, "Go to servers");
  await expect(page).toHaveURL(/\/servers/);
});

test("the theme toggle switches to dark mode", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await page.goto("/servers?mock=servers");
  await expect(page.locator("html")).not.toHaveClass(/dark/);
  await page.getByRole("button", { name: "Theme" }).click();
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveClass(/dark/);
});

test("a normal owner sees why power is unavailable when the node is offline", async ({ page }) => {
  await page.goto("/servers?mock=owner-offline");
  await expect(page.getByRole("link", { name: "Nodes" })).toHaveCount(0);
  await followLink(page, "Lobby");
  await expect(page.getByRole("heading", { level: 1, name: "Lobby" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Start", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Stop", exact: true })).toBeDisabled();
  await expect(page.getByText(/The node is offline \(last seen/)).toBeVisible();
});

// TASK-0239 (TASK-0230 WEB-07 follow-up): the preview sends the panel's
// Trusted Types directives, so every mock e2e runs with them enforced; the
// MSW service worker registers through the app's "halvo" policy.
test("the preview enforces Trusted Types like the panel", async ({ page }) => {
  const violations = await recordCspViolations(page);
  const response = await page.goto("/servers?mock=servers");
  expect(response?.headers()["content-security-policy"]).toContain(
    "require-trusted-types-for 'script'; trusted-types halvo; object-src 'none'",
  );
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Lobby" })).toBeVisible();
  expect(await violations()).toEqual([]);
  // Enforced: a plain string at a sink is refused, and so is a second policy "halvo".
  const refused = await page.evaluate(() => {
    const results: string[] = [];
    try {
      document.createElement("div").innerHTML = "<b>x</b>";
    } catch (error) {
      results.push(error instanceof TypeError ? "sink" : String(error));
    }
    try {
      (
        window as unknown as {
          trustedTypes: { createPolicy: (name: string, rules: object) => void };
        }
      ).trustedTypes.createPolicy("halvo", {});
    } catch (error) {
      results.push(error instanceof TypeError ? "policy" : String(error));
    }
    return results;
  });
  expect(refused).toEqual(["sink", "policy"]);
});
