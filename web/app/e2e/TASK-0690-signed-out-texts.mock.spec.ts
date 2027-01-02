// Task: TASK-0690 AC-01, AC-02
// The pages without a session load only their own texts. The others are held back
// or fail here, and no page may show the id of a text or the wrong language.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type BrowserContext, expect, type Page, test } from "@playwright/test";
import { parseCatalog } from "../scripts/i18n-catalogs";
import { MOCK_PASSWORD } from "./helpers";

const SRC = join(import.meta.dirname, "../src");
const catalog = (locale: string) =>
  parseCatalog(locale, readFileSync(join(SRC, `locales/${locale}/messages.po`), "utf8"));

/** One address for every route outside `_app`; a new one needs an entry here. */
const PAGES: Record<string, string[]> = {
  "account-setup": ["/account-setup?mock=fresh"],
  "account/deleted": ["/account/deleted?mock=fresh"],
  "account/email/confirm": ["/account/email/confirm?mock=fresh"],
  index: ["/?mock=fresh"],
  "login/index": ["/login?mock=fresh", "/login?mock=fresh#error=oauth_failed"],
  "login/mfa": ["/login/mfa?mock=fresh"],
  "login/setup": ["/login/setup?mock=fresh"],
  "password-reset/confirm": ["/password-reset/confirm?mock=fresh"],
  "password-reset/index": ["/password-reset?mock=fresh"],
  recover: ["/recover?mock=fresh"],
  setup: ["/setup?mock=setup", "/setup?mock=setup-completed"],
};

/** Holds back the texts of the signed-in pages until the returned function is called. */
async function holdSignedInTexts(context: BrowserContext) {
  let release = () => {};
  const released = new Promise<void>((resolve) => {
    release = resolve;
  });
  const requested: string[] = [];
  await context.route("**/assets/messages-signed-in-*.js", async (route) => {
    requested.push(route.request().url());
    await released;
    await route.continue().catch(() => undefined);
  });
  return { release, requested };
}

/** Records every text the page shows at any time, and the names of its controls. */
async function recordTexts(page: Page) {
  await page.addInitScript(() => {
    const texts = new Set<string>();
    Object.defineProperty(window, "__texts", { value: texts });
    const read = (node: Node) => {
      if (node instanceof Element) {
        if (node.matches("script, style")) return;
        for (const name of ["aria-label", "placeholder", "title", "alt"]) {
          texts.add(node.getAttribute(name) ?? "");
        }
        for (const child of node.childNodes) read(child);
      } else if (node.nodeType === Node.TEXT_NODE) texts.add(node.textContent?.trim() ?? "");
    };
    new MutationObserver((changes) => {
      for (const { target, addedNodes } of changes) {
        if (addedNodes.length === 0) read(target);
        for (const node of addedNodes) read(node);
      }
    }).observe(document, {
      subtree: true,
      childList: true,
      characterData: true,
      attributes: true,
      attributeFilter: ["aria-label", "placeholder", "title", "alt"],
    });
  });
  return () => page.evaluate(() => [...(window as unknown as { __texts: Set<string> }).__texts]);
}

/** What of `texts` is the id of a message, or English on a German page. */
async function wrongTexts(texts: string[], locale: "en" | "de") {
  const [english, german] = await Promise.all([catalog("en"), catalog("de")]);
  const translations = new Set(Object.values(german).map((message) => message.translation));
  const untranslated = new Set(
    Object.values(english)
      .map((message) => message.translation ?? "")
      .filter((text) => text !== "" && !translations.has(text)),
  );
  expect(untranslated.size).toBeGreaterThan(1000);
  return texts
    .map((text) => text.trim())
    .filter(
      (text) =>
        text.split(/\s+/).some((word) => Object.hasOwn(english, word)) ||
        (locale === "de" && untranslated.has(text)),
    );
}

async function signIn(page: Page, names: { user: string; password: string; submit: string }) {
  await page.getByLabel(names.user).fill("admin");
  await page.getByLabel(names.password, { exact: true }).fill(MOCK_PASSWORD);
  await page.getByRole("button", { name: names.submit, exact: true }).click();
}
const ENGLISH = { user: "Username or email address", password: "Password", submit: "Sign in" };
const GERMAN = {
  user: "Benutzername oder E-Mail-Adresse",
  password: "Passwort",
  submit: "Anmelden",
};

test("every route without a session is among the pages below", () => {
  const routes = readdirSync(join(SRC, "routes"), { recursive: true, encoding: "utf8" })
    .filter((file) => file.endsWith(".tsx") && !/^_app[./]|(?:^|\/)(?:-|__root)/.test(file))
    .map((file) => file.replace(/\.tsx$/, ""));
  expect(routes.sort()).toEqual(Object.keys(PAGES).sort());
});

for (const [language, locale] of [
  ["en-US", "en"],
  ["de-DE", "de"],
] as const) {
  test.describe(language, () => {
    test.use({ locale: language });

    for (const [route, addresses] of Object.entries(PAGES)) {
      test(`${route} needs no text of the signed-in pages`, async ({ context, page }) => {
        const { requested } = await holdSignedInTexts(context);
        const texts = await recordTexts(page);
        for (const address of addresses) {
          requested.length = 0;
          await page.goto(address);
          await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
          await expect(page.locator("html")).toHaveAttribute("lang", locale);
          // The page is complete, and asks for the others in the background.
          await expect.poll(() => requested.length).toBeGreaterThan(0);
          const shown = await texts();
          expect(shown.length).toBeGreaterThan(3);
          expect(await wrongTexts(shown, locale)).toEqual([]);
          await page.goto("about:blank");
        }
      });
    }

    test("the first page after a sign-in waits for its texts", async ({ context, page }) => {
      const { release, requested } = await holdSignedInTexts(context);
      const texts = await recordTexts(page);
      await page.goto("/login?mock=fresh");
      const account = page.waitForResponse(/\/api\/client\/account$/);
      await signIn(page, locale === "de" ? GERMAN : ENGLISH);
      await account;
      await expect.poll(() => requested.length).toBeGreaterThan(0);
      // Signed in, and still the sign-in page: no shell with ids.
      await expect(page.locator("input[name=password]")).toBeVisible();
      await expect(page.getByRole("navigation")).toHaveCount(0);
      release();
      await expect(page).toHaveURL(/\/servers$/);
      await expect(page.getByRole("navigation").first()).toBeVisible();
      await expect(page.locator("main [data-slot=skeleton]")).toHaveCount(0);
      expect(requested).toHaveLength(1);
      expect(await wrongTexts(await texts(), locale)).toEqual([]);
    });

    test("a signed-in page opened directly shows nothing before its texts", async ({
      context,
      page,
    }) => {
      const { release, requested } = await holdSignedInTexts(context);
      const texts = await recordTexts(page);
      await page.goto("/admin/nodes?mock=servers");
      await expect.poll(() => requested.length).toBeGreaterThan(0);
      await expect(page.getByRole("heading")).toHaveCount(0);
      release();
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expect(page.locator("main [data-slot=skeleton]")).toHaveCount(0);
      expect(await wrongTexts(await texts(), locale)).toEqual([]);
    });
  });
}

test("the setup follows the language chosen in it, without the other texts", async ({
  context,
  page,
}) => {
  await holdSignedInTexts(context);
  await page.goto("/setup?mock=setup");
  await page.getByLabel("Setup code").fill("ABCD-EFGH-2345");
  await page.getByRole("button", { name: "Start the setup" }).click();
  await page.locator("main select").first().selectOption("de");
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  await expect(page.getByRole("button", { name: "Weiter", exact: true })).toBeVisible();
  const shown = await page
    .locator("main :is(h1, h2, legend, label, p, span, button)")
    .allTextContents();
  expect(shown.length).toBeGreaterThan(5);
  expect(await wrongTexts(shown, "de")).toEqual([]);
});

test("the sign-in page opens in the language this browser has stored", async ({
  context,
  page,
}) => {
  await holdSignedInTexts(context);
  await page.addInitScript(() => window.localStorage.setItem("halvo.locale", "de"));
  const texts = await recordTexts(page);
  await page.goto("/login?mock=fresh");
  await expect(page.locator("html")).toHaveAttribute("lang", "de");
  await expect(page.getByLabel(GERMAN.user)).toBeVisible();
  expect(await wrongTexts(await texts(), "de")).toEqual([]);
});

test.describe("when the texts cannot be loaded", () => {
  test.use({ locale: "de-DE" });

  test("the app goes on in English", async ({ context, page }) => {
    const german = await signedInFile(page, "de");
    await context.route(german, (route) => route.abort());
    await page.goto("/login?mock=fresh");
    await signIn(page, GERMAN);
    await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
    await expect(page.locator("html")).toHaveAttribute("lang", "en");
  });

  test("the error page has its own texts", async ({ context, page }) => {
    await context.route("**/assets/messages-signed-in-*.js", (route) => route.abort());
    const texts = await recordTexts(page);
    await page.goto("/login?mock=fresh");
    await signIn(page, GERMAN);
    await expect(page.getByRole("button", { name: "Erneut versuchen" })).toBeVisible();
    expect(await wrongTexts(await texts(), "de")).toEqual([]);
  });
});

/** The address of a language's texts for the signed-in pages: the one a page in it asks for. */
async function signedInFile(page: Page, locale: string): Promise<string> {
  const request = page.waitForRequest(/\/assets\/messages-signed-in-[\w-]+\.js$/);
  await page.goto("/login?mock=fresh");
  await expect(page.locator("html")).toHaveAttribute("lang", locale);
  return (await request).url();
}
