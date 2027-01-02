import { expect, type Locator, type Page } from "@playwright/test";

/** Must match MOCK_PASSWORD in src/mocks/panel.ts (a fixture, not a credential). */
export const MOCK_PASSWORD = "correct horse battery staple";

/**
 * TASK-0333: a read that fails with a 5xx shows its error state only after the
 * query client's two retries (src/lib/query-client.ts: 1 s and 2 s backoff,
 * three round trips) on top of the app's cold start. On a CI runner
 * with four busy workers the cold start alone took up to 7 s, so the 10 s
 * expect budget left too little for that fixed wait. Only waits for such
 * a retried error state use it.
 */
export const RETRIED_ERROR_TIMEOUT = 20_000;

export interface CspViolation {
  directive: string;
  blocked: string;
  sample: string;
}

/** Records every CSP violation of the page (the preview sends the panel-like CSP). */
export async function recordCspViolations(page: Page): Promise<() => Promise<CspViolation[]>> {
  await page.addInitScript(() => {
    const store: { directive: string; blocked: string; sample: string }[] = [];
    Object.defineProperty(window, "__cspViolations", { value: store });
    document.addEventListener("securitypolicyviolation", (event) => {
      store.push({
        directive: event.effectiveDirective,
        blocked: event.blockedURI,
        sample: event.sample,
      });
    });
  });
  return () =>
    page.evaluate(() => (window as unknown as { __cspViolations: CspViolation[] }).__cspViolations);
}

/** Signs in through the login form with the keyboard only. */
export async function signInWithKeyboard(page: Page, identifier = "admin"): Promise<void> {
  await page.getByLabel("Username or email address").focus();
  await page.keyboard.type(identifier);
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Password")).toBeFocused();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
}

/** Activates a control with the keyboard (focus + Enter), never with the mouse. */
export async function pressButton(page: Page, name: string | RegExp): Promise<void> {
  const button = page.getByRole("button", { name, exact: typeof name === "string" });
  await expect(button).toBeEnabled();
  await button.focus();
  await page.keyboard.press("Enter");
}

/**
 * TASK-0253: opens the main-navigation group `name` by keyboard (its entries
 * start folded away), unless it is open already.
 */
export async function openNavGroup(page: Page, name: string | RegExp): Promise<void> {
  const group = page
    .getByRole("navigation", { name: /^(Main|Hauptnavigation)$/ })
    .locator("visible=true")
    .first()
    .getByRole("button", { name, exact: typeof name === "string" });
  if ((await group.getAttribute("aria-expanded")) === "true") return;
  await group.focus();
  await page.keyboard.press("Enter");
  await expect(group).toHaveAttribute("aria-expanded", "true");
}

/**
 * Opens every closed group of the main navigation `nav` (to read all of its
 * entries); a navigation without groups (the top bar, a non-admin) is left alone.
 */
export async function openAllNavGroups(nav: Locator): Promise<void> {
  const closed = nav.locator('button[data-nav-group][aria-expanded="false"]');
  for (let count = await closed.count(); count > 0; count = await closed.count()) {
    const group = closed.first();
    const id = await group.getAttribute("data-nav-group");
    await group.click();
    await expect(nav.locator(`button[data-nav-group="${id}"]`)).toHaveAttribute(
      "aria-expanded",
      "true",
    );
  }
}

/**
 * TASK-0754: opens every closed `<details>` in `scope`, also those that only
 * appear when another one opens. A part of the page with a request of its own
 * can come later than the rest and bring closed details with it, so nothing is
 * counted while something in `scope` still loads.
 */
export async function openAllDetails(scope: Locator): Promise<void> {
  const closed = scope.locator("details:not([open]) > summary");
  let opened: number;
  do {
    await expect(scope.locator('[aria-busy="true"]')).toHaveCount(0);
    // Some details render their content only on "toggle", which the browser
    // sends after the click.
    opened = await closed.evaluateAll(async (summaries: HTMLElement[]) => {
      await Promise.all(
        summaries.map(
          (summary) =>
            new Promise((resolve) => {
              summary.parentElement?.addEventListener("toggle", resolve, { once: true });
              summary.click();
            }),
        ),
      );
      return summaries.length;
    });
  } while (opened > 0);
}

/**
 * TASK-0754: clicks an entry of the open menu and never scrolls the page for it.
 * A menu that is still opening makes Playwright try again, and from the second
 * try on it scrolls the entry to the end, the middle or the start of the
 * window. The menu follows its button a frame later, so the click landed where
 * the entry had been and nothing was chosen. An open menu is always in view.
 */
export async function clickMenuItem(page: Page, name: string): Promise<void> {
  await page.getByRole("menuitem", { name, exact: true }).click({ scroll: "none" });
}

export async function followLink(page: Page, name: string | RegExp): Promise<void> {
  const link = page.getByRole("link", { name, exact: typeof name === "string" }).first();
  await link.focus();
  await page.keyboard.press("Enter");
}

/**
 * The only CSP violations allowed anywhere: xterm.js's runtime <style> elements
 * (empty, `.xterm-dom-renderer-owner-N …` or `.xterm .xterm-scrollable-element …`),
 * which the strict CSP blocks by design and terminal.css / terminal-colors.css
 * replace. No style attribute, script or connect violation is allowed.
 */
export function unexpectedCspViolations(violations: CspViolation[]): CspViolation[] {
  return violations.filter(
    (violation) =>
      !(
        violation.directive === "style-src-elem" &&
        violation.blocked === "inline" &&
        (violation.sample === "" ||
          violation.sample.startsWith(".xterm-dom-renderer-owner-") ||
          violation.sample.startsWith(".xterm .xterm-scrollable-element"))
      ),
  );
}

/**
 * Names the node in the page's policy, as the panel does for an enrolled node.
 * The policy of the preview has no node, and an address that is not in it counts
 * as one that changed after the page was loaded (TASK-0704).
 */
export async function allowNodeAddress(page: Page, origin: string): Promise<void> {
  await page.route(
    (url) => url.pathname.startsWith("/admin/nodes/"),
    async (route) => {
      const response = await route.fetch();
      const headers = response.headers();
      const policy = headers["content-security-policy"];
      if (policy === undefined) throw new Error("the preview sends no policy");
      headers["content-security-policy"] = policy.replace("connect-src", `connect-src ${origin}`);
      await route.fulfill({ response, headers });
    },
  );
}

/** Opens the list of languages in the open account menu, by keyboard. */
export async function openLanguageList(page: Page): Promise<Locator> {
  const entry = page
    .getByRole("menuitem", { expanded: false })
    .and(page.locator("[aria-haspopup]"));
  await entry.focus();
  await page.keyboard.press("Enter");
  const list = page.getByRole("menu").last();
  await expect(list.getByRole("menuitemradio").first()).toBeVisible();
  return list;
}

/** Chooses a language, by its own name, in the open account menu. */
export async function chooseLanguage(page: Page, name: string): Promise<void> {
  const list = await openLanguageList(page);
  await list.getByRole("menuitemradio", { name, exact: true }).focus();
  await page.keyboard.press("Enter");
}
