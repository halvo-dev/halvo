// TASK-0255 (audit J-03, SPEC-0012 D52): the node-trust hint in the file
// manager. The mock panel serves files from its own cleartext origin, so this
// spec rewrites the files token to an HTTPS node and makes every request to
// that node fail like an untrusted certificate does (fetch rejects with a
// TypeError). The user agent picks the Safari or the general instructions.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";

const FILES = "/servers/srv_01jd0000000000000000000001/files?path=.&mock=servers";
const NODE = "https://node-1.example.com:8443";
const SAFARI_MAC =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.1 Safari/605.1.15";
const CHROME_MAC =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36";

async function untrustedNode(page: Page): Promise<void> {
  await page.addInitScript((node) => {
    const original = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      if (url.startsWith(node)) throw new TypeError("Load failed");
      const response = await original(input, init);
      if (!/\/files-token$/.test(new URL(url, location.href).pathname) || !response.ok) {
        return response;
      }
      const token = (await response.json()) as { base_url: string };
      token.base_url = token.base_url.replace(/^https?:\/\/[^/]+/, node);
      return new Response(JSON.stringify(token), {
        status: response.status,
        headers: response.headers,
      });
    };
  }, NODE);
}

test.describe("Safari on a Mac", () => {
  test.use({ userAgent: SAFARI_MAC });

  // Task: TASK-0308 AC-01
  // Task: TASK-0308 AC-04
  test("is one compact banner with the keychain steps behind a disclosure", async ({ page }) => {
    await untrustedNode(page);
    await page.goto(FILES);
    const hint = page.getByRole("alert").filter({ hasText: "does not trust this node yet" });
    await expect(hint).toBeVisible();
    await expect(hint).toHaveAttribute("data-node-trust-browser", "safari-macos");
    await expect(hint.getByText("trust its certificate in your Mac's keychain once")).toBeVisible();
    await expect(
      hint.getByRole("link", { name: /Open node-1\.example\.com:8443 in a new tab/ }),
    ).toHaveAttribute("href", NODE);
    await expect(hint.getByRole("button", { name: "Try again" })).toBeVisible();

    // TASK-0308: collapsed by default; compact at the reference viewport.
    const steps = hint.locator("[data-node-trust-steps=safari]");
    await expect(steps).toBeHidden();
    await expect(hint.getByText('"Always Trust"')).toBeHidden();
    expect((await hint.boundingBox())?.height ?? 0).toBeLessThan(140);
    await expectNoAxeViolations(page);

    // Keyboard: the summary is in the tab order and opens with Enter.
    const summary = hint.locator("summary", { hasText: "How to fix this" });
    await summary.focus();
    await page.keyboard.press("Enter");
    await expect(steps).toBeVisible();
    await expect(hint).toContainText("accepting the certificate in a new tab is not enough");
    await expect(hint).toContainText("Compare the SHA-256 fingerprint");
    await expect(hint).toContainText("security add-trusted-cert -r trustRoot");
    await expect(hint).toContainText("Let's Encrypt");
    await expect(steps.getByRole("listitem")).toHaveCount(5);

    // Still failing after "Try again": the hint stays, the steps stay open.
    await pressButton(page, "Try again");
    await expect(hint).toBeVisible();
    await expect(steps).toBeVisible();
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectNoAxeViolations(page);
    }
    await page.setViewportSize({ width: 320, height: 720 });
    await expectNoHorizontalScroll(page);
  });
});

test.describe("other browsers", () => {
  test.use({ userAgent: CHROME_MAC });

  // Task: TASK-0308 AC-01
  test("keep the accept-in-a-new-tab steps behind the disclosure", async ({ page }) => {
    await untrustedNode(page);
    await page.goto(FILES);
    const hint = page.getByRole("alert").filter({ hasText: "does not trust this node yet" });
    await expect(hint).toBeVisible();
    await expect(hint).toHaveAttribute("data-node-trust-browser", "other");
    await expect(hint.getByText("Accept its certificate once in a new tab")).toBeVisible();
    await expect(hint.getByText("Accept the certificate there")).toBeHidden();
    await hint.getByText("How to fix this").click();
    await expect(hint.getByText("Accept the certificate there")).toBeVisible();
    await expect(hint).toContainText("compare it before you accept");
    await expect(hint).not.toContainText("keychain");
    await expect(hint).not.toContainText("Let's Encrypt");
    await page.setViewportSize({ width: 320, height: 720 });
    await expectNoHorizontalScroll(page);
    await page.emulateMedia({ colorScheme: "dark" });
    await expectNoAxeViolations(page);
  });
});
