// SPEC-0012 AC-08 (TASK-0118 AC-1, negative case 1), T-B07: the update page
// with the plain-text changelog, preflight, panel update progress, rollback
// results and node updates, the update banner, the maintenance notice with
// its Retry-After retry, the egg index into the import preview, the mail
// delivery status and the read-only release source in the mock build — axe
// in both colour schemes for every designed state, reflow at 320 CSS px with
// long German text (Sie), and the flows with the keyboard only.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { MOCK_PASSWORD, pressButton } from "./helpers";

const ROLLED_BACK_RUN = "/admin/updates/runs/upd_01jd0000000000000000000002";
/** The mock advances a started run one step per 2 s poll (nine panel steps). */
const FINISH = { timeout: 60_000 };

/** The mock panel answers sudo_required outside sudo mode; the sudo dialog asks once. */
async function confirmSudo(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it is you" });
  await expect(dialog).toBeVisible();
  await dialog
    .getByLabel("Password", { exact: true })
    .and(page.locator("input[type=password]"))
    .focus();
  await page.keyboard.type(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

const states: PageState[] = [
  {
    name: "update page with a new version, preflight, nodes and history",
    open: async (page) => {
      await page.goto("/admin/updates?mock=updates");
      await expect(page.locator("[data-changelog]")).toBeVisible();
      await expect(page.locator('[data-compatibility="outdated"]')).toBeVisible();
    },
  },
  {
    name: "update page blocked: Compose, untrusted index, failed checks, failed rollback, maintenance",
    open: async (page) => {
      await page.goto("/admin/updates?mock=updates-blocked");
      await expect(page.locator("[data-notice=rollback-failed]")).toBeVisible();
      await expect(page.locator('[data-preflight="failed"]')).toBeVisible();
    },
  },
  {
    name: "panel update confirmation",
    open: async (page) => {
      await page.goto("/admin/updates?mock=updates");
      await pressButton(page, "Update the panel to 1.1.0");
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "a rolled-back run with its output",
    open: async (page) => {
      await page.goto(`${ROLLED_BACK_RUN}?mock=updates`);
      await expect(page.locator("[data-outcome=rolled_back]")).toBeVisible();
      await page.getByText("Output of the failing step").click();
      await expect(page.locator("[data-run-detail]")).toBeVisible();
    },
  },
  {
    name: "update banner on the dashboard",
    open: async (page) => {
      await page.goto("/admin?mock=updates");
      await expect(page.locator("[data-banner=update-available]")).toBeVisible();
    },
  },
  {
    name: "egg index with signed and unsigned sources",
    open: async (page) => {
      await page.goto("/admin/egg-index?mock=updates");
      await expect(page.locator('[data-warning="unsigned"]')).toBeVisible();
      await expect(page.locator("[data-index-egg]").first()).toBeVisible();
    },
  },
  {
    name: "mail settings with failing delivery",
    open: async (page) => {
      await page.goto("/admin/settings/mail?mock=updates-blocked");
      await expect(page.locator("[data-mail-status=failing]")).toBeVisible();
    },
  },
  {
    name: "maintenance notice for a user",
    open: async (page) => {
      await page.goto("/servers?mock=maintenance");
      await expect(page.locator("[data-notice=maintenance]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0012 AC-08
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page);
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px with long German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });

  const pages: [string, string, (page: Page) => Promise<void>][] = [
    [
      "update page",
      "/admin/updates?mock=updates",
      async (page) => {
        await expect(
          page.getByText("Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02"),
        ).toBeVisible();
      },
    ],
    [
      "blocked update page",
      "/admin/updates?mock=updates-blocked",
      async (page) => {
        await expect(page.locator("[data-notice=rollback-failed]")).toBeVisible();
      },
    ],
    [
      "rolled-back run",
      `${ROLLED_BACK_RUN}?mock=updates`,
      async (page) => {
        await expect(page.locator("[data-outcome=rolled_back]")).toBeVisible();
      },
    ],
    [
      "egg index",
      "/admin/egg-index?mock=updates",
      async (page) => {
        await expect(
          page.getByText("Forge-Modpack-Server-mit-außergewöhnlich-langem-Namen"),
        ).toBeVisible();
      },
    ],
    [
      "maintenance notice",
      "/servers?mock=maintenance",
      async (page) => {
        await expect(page.locator("[data-notice=maintenance]")).toBeVisible();
      },
    ],
  ];
  for (const [name, path, ready] of pages) {
    // AC: SPEC-0012 AC-08
    test(`no horizontal scroll: ${name}`, async ({ page }) => {
      await page.goto(path);
      await ready(page);
      await expectNoHorizontalScroll(page);
    });
  }

  // AC: SPEC-0012 AC-08
  test("the German texts address the reader as Sie", async ({ page }) => {
    await page.goto("/admin/updates?mock=updates-blocked");
    await expect(page.locator("[data-notice=rollback-failed]")).toBeVisible();
    const text = (await page.locator("main").textContent()) ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

test.describe("keyboard only", () => {
  // AC: SPEC-0012 AC-08
  test("update the panel after sudo: progress, maintenance, the new version", async ({ page }) => {
    await page.goto("/admin/updates?mock=updates");
    await expect(page.locator("[data-installed-version]")).toHaveText("1.0.0");
    // The changelog is text: the markup in it creates no element (T-B07).
    await expect(page.locator("[data-changelog]")).toContainText('<img src=x onerror="alert(1)">');
    expect(await page.locator("[data-changelog] img").count()).toBe(0);
    await pressButton(page, "Update the panel to 1.1.0");
    const dialog = page.getByRole("alertdialog", { name: "Update the panel to 1.1.0?" });
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("button", { name: "Update the panel to 1.1.0" })).toBeFocused();
    await page.keyboard.press("Enter");
    await dialog.getByRole("button", { name: "Start the update" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(dialog).toBeHidden();
    await expect(
      page.getByRole("status").filter({ hasText: "The update to 1.1.0 was started." }),
    ).toBeVisible();
    await expect(page.locator("[data-panel-run]")).toBeVisible();
    await expect(page.locator("[data-notice=maintenance-on]")).toBeVisible(FINISH);
    await expect(page.locator("[data-installed-version]")).toHaveText("1.1.0", FINISH);
    await expect(page.locator("[data-notice=maintenance-on]")).toBeHidden();
    await expect(page.locator("[data-empty=available]")).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("update a node; the outdated node cannot be chosen", async ({ page }) => {
    await page.goto("/admin/updates?mock=updates");
    const outdated = page.locator('[data-node-update="node_01jd0000000000000000000002"]');
    await expect(outdated.getByRole("checkbox")).toHaveCount(0);
    await expect(outdated.locator("[data-hint=outdated]")).toBeVisible();
    await page.getByRole("checkbox", { name: "node-1" }).focus();
    await page.keyboard.press("Space");
    await expect(page.getByText("1 chosen")).toBeVisible();
    await pressButton(page, "Update the chosen nodes to 1.1.0");
    const dialog = page.getByRole("alertdialog", { name: "Update 1 node to 1.1.0?" });
    await dialog.getByRole("button", { name: "Update the nodes" }).focus();
    await page.keyboard.press("Enter");
    await confirmSudo(page);
    await expect(dialog).toBeHidden();
    await expect(page.getByRole("heading", { name: "Node updates" })).toBeFocused();
    const node = page.locator('[data-node-update="node_01jd0000000000000000000001"]');
    await expect(node.locator('[data-run-state="succeeded"]')).toBeVisible(FINISH);
    await expect(node).toContainText("Daemon 1.1.0");
  });

  // AC: SPEC-0012 AC-08
  test("check for updates now", async ({ page }) => {
    await page.goto("/admin/updates?mock=updates");
    await pressButton(page, "Check for updates now");
    await expect(
      page.getByRole("status").filter({ hasText: "The check was started." }),
    ).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("the maintenance notice names the wait and the page comes back by itself", async ({
    page,
  }) => {
    await page.goto("/servers?mock=maintenance");
    const notice = page.locator("[data-notice=maintenance]");
    await expect(notice).toContainText("tries again in 5 seconds");
    await expect(notice).toBeHidden({ timeout: 20_000 });
    await expect(page.getByRole("link", { name: /^Lobby/ }).first()).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("egg index: add a source, then import an egg into the preview", async ({ page }) => {
    await page.goto("/admin/egg-index?mock=updates");
    const form = page.getByRole("form", { name: "Add a source" });
    await pressButton(page, "Add source");
    await expect(form.getByLabel("Name")).toBeFocused();
    await page.keyboard.type("Mirror");
    await form.getByLabel("Index address").focus();
    await page.keyboard.type("https://eggs.example.net/index.json");
    await pressButton(page, "Add source");
    await expect(
      page.getByRole("status").filter({ hasText: "The source Mirror was added." }),
    ).toBeVisible();
    await expect(page.locator('[data-source-state="never_fetched"]')).toBeVisible();
    await pressButton(page, "Import Paper");
    await expect(page).toHaveURL(/\/admin\/eggs\/import\?preview=eim_/);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  test("the release download address is read-only", async ({ page }) => {
    await page.goto("/admin/settings?mock=updates");
    const field = page.getByLabel("Release download address");
    await expect(field).toHaveAttribute("readonly", "");
    await field.focus();
    await expect(field).toBeFocused();
    await expect(field).toHaveAccessibleDescription(/update configuration on the server/);
  });
});
