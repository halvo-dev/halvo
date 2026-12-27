// SPEC-0013 AC-06 (TASK-0125 AC 1, negative case 1; D10–D12, D31–D34): the
// five egg feature dialogs with and without permissions, the macvlan pool and
// network mode forms — keyboard only, axe in light and dark, reflow at
// 320 CSS px, and (project mock-en-XA) no truncated text under the
// pseudo-locale. T-E01: nothing opens or acts without an explicit key press,
// and console text is never rendered as HTML.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton } from "./helpers";
import { expectNoTruncation, uiText } from "./layout";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const SURVIVAL_ADMIN = "/admin/servers/srv_01jd0000000000000000000002";
const FEATURES = ["eula", "java_version", "gsl_token", "pid_limit", "steam_disk_space"] as const;

async function openConsole(page: Page, scenario: "features" | "features-subuser") {
  await page.goto(`${LOBBY}?mock=${scenario}`);
  // D34: the detected features follow the backlog of the console.
  for (const feature of FEATURES) {
    await expect(page.locator(`[data-feature="${feature}"]`)).toBeVisible();
  }
}

/** Opens a feature's dialog with the keyboard. */
async function review(
  page: Page,
  feature: (typeof FEATURES)[number],
  text: (s: string) => string | RegExp,
) {
  const button = page
    .locator(`[data-feature="${feature}"]`)
    .getByRole("button", { name: text("Review") });
  await button.focus();
  await page.keyboard.press("Enter");
  const dialog = page.locator(`[data-feature-dialog="${feature}"]`);
  await expect(dialog).toBeVisible();
  return dialog;
}

test.describe("egg feature dialogs (admin)", () => {
  // AC: SPEC-0013 AC-06
  test("nothing opens by itself and console text stays text", async ({ page }) => {
    await openConsole(page, "features");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    // The mock prints "<b>Invalid server login token</b>" into the console.
    await expect(page.locator("b", { hasText: "Invalid server login token" })).toHaveCount(0);
  });

  // AC: SPEC-0013 AC-06
  test("EULA: accept writes eula.txt and restarts, focus moves to the outcome", async ({
    page,
  }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features");
    const dialog = await review(page, "eula", text);
    await expect(
      dialog.getByRole("link", { name: text("Read the Minecraft EULA (opens in a new tab)") }),
    ).toHaveAttribute("href", "https://aka.ms/MinecraftEULA");
    await pressButton(page, text("I accept the EULA, restart the server"));
    await expect(dialog).toBeHidden();
    const outcome = page.locator('[data-feature-outcome="eula"]');
    await expect(outcome).toHaveText(text("The EULA was accepted and the server is restarting."));
    await expect(outcome).toBeFocused();
    await expect(page.locator('[data-feature="eula"]')).toHaveCount(0);
  });

  // AC: SPEC-0013 AC-06
  test("Java version: switching the image restarts the server", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features");
    const dialog = await review(page, "java_version", text);
    const other = dialog.locator('input[type=radio][value="Java 17"]');
    await other.focus();
    await page.keyboard.press("Space");
    await expect(other).toBeChecked();
    await pressButton(page, text("Switch the image and restart"));
    await expect(dialog).toBeHidden();
    await expect(page.locator('[data-feature-outcome="java_version"]')).toHaveText(
      text("The image was changed and the server is restarting."),
    );
  });

  // AC: SPEC-0013 AC-06
  test("GSLT: the token is set through the startup variable", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features");
    const dialog = await review(page, "gsl_token", text);
    // Enter without a token: the field error, focus stays on the field.
    await pressButton(page, text("Save the token and restart"));
    const field = dialog.getByLabel("Steam game server login token");
    await expect(field).toBeFocused();
    await expect(dialog.getByRole("alert")).toHaveText(text("Enter the token."));
    await page.keyboard.type("EXAMPLE-GSLT-TOKEN");
    await pressButton(page, text("Save the token and restart"));
    await expect(dialog).toBeHidden();
    await expect(page.locator('[data-feature-outcome="gsl_token"]')).toHaveText(
      text("The token was saved and the server is restarting."),
    );
  });

  // AC: SPEC-0013 AC-06
  test("PID limit and disk space: information with the admin link", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features");
    for (const feature of ["pid_limit", "steam_disk_space"] as const) {
      const dialog = await review(page, feature, text);
      await expect(
        dialog.getByRole("link", { name: text("Open the server's resources") }),
      ).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
      // Focus returns to the notice's button.
      await expect(
        page.locator(`[data-feature="${feature}"]`).getByRole("button", { name: text("Review") }),
      ).toBeFocused();
    }
  });

  // AC: SPEC-0013 AC-06
  test("a hidden notice stays hidden; a new page gets every feature again", async ({
    page,
  }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features");
    await page
      .locator('[data-feature="pid_limit"]')
      .getByRole("button", { name: text("Hide until the next start") })
      .focus();
    await page.keyboard.press("Enter");
    await expect(page.locator('[data-feature="pid_limit"]')).toHaveCount(0);
    // D34: a later subscriber (here: the next page view) gets the set after the backlog.
    await page.reload();
    await expect(page.locator('[data-feature="pid_limit"]')).toBeVisible();
  });
});

test.describe("egg feature dialogs without permissions", () => {
  // AC: SPEC-0013 AC-06
  test("each dialog explains whom to ask and offers no action", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    await openConsole(page, "features-subuser");
    const cases: [(typeof FEATURES)[number], string][] = [
      [
        "eula",
        "You cannot change files of this server. Ask the server's owner or an admin to accept the EULA.",
      ],
      [
        "java_version",
        "You cannot change the image of this server. Ask the server's owner or an admin to switch it to an image with a newer Java version.",
      ],
      [
        "gsl_token",
        "You cannot change the startup variables of this server. Ask the server's owner or an admin to set the token.",
      ],
      ["pid_limit", "Only an admin can change the limits of this server. Ask an admin for help."],
      [
        "steam_disk_space",
        "Only an admin can change the limits of this server. Ask an admin for help.",
      ],
    ];
    for (const [feature, ask] of cases) {
      const dialog = await review(page, feature, text);
      await expect(dialog.getByText(text(ask))).toBeVisible();
      // Only "Close" is offered.
      await expect(dialog.getByRole("button")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(dialog).toBeHidden();
    }
  });
});

test.describe("macvlan admin forms", () => {
  // AC: SPEC-0013 AC-06
  test("the pool is validated, saved and refused over a port allocation", async ({
    page,
  }, testInfo) => {
    const text = uiText(testInfo);
    await page.goto(`${NODE}?tab=ports&mock=servers`);
    const form = page.locator("form").filter({ has: page.locator('input[name="ip_range"]') });
    await expect(form).toBeVisible();
    const subnet = form.locator('input[name="subnet"]');
    await subnet.focus();
    await page.keyboard.type("192.168.10.1/24");
    await form.locator('input[name="gateway"]').focus();
    await page.keyboard.type("192.168.10.1");
    await form.locator('input[name="ip_range"]').focus();
    await page.keyboard.type("192.168.10.0/25");
    await pressButton(page, text("Set up the pool"));
    // Host bits in the subnet and a gateway inside the range: both fields, focus on the first.
    await expect(subnet).toBeFocused();
    await expect(subnet).toHaveAttribute("aria-invalid", "true");
    await expect(form.locator('input[name="gateway"]')).toHaveAttribute("aria-invalid", "true");
    await subnet.fill("");
    await page.keyboard.type("192.168.10.0/24");
    await form.locator('input[name="ip_range"]').fill("192.168.10.128/25");
    await pressButton(page, text("Set up the pool"));
    await expect(page.getByText(text("The macvlan pool was saved."))).toBeVisible();
    // A range over the node's port allocation 203.0.113.6 (mock): 409 allocation_conflict.
    await subnet.fill("203.0.113.0/24");
    await form.locator('input[name="gateway"]').fill("203.0.113.1");
    await form.locator('input[name="ip_range"]').fill("203.0.113.128/25");
    await pressButton(page, text("Save the pool"));
    await expect(page.locator('[data-failure="macvlan-pool"]')).toBeVisible();
  });

  // AC: SPEC-0013 AC-06
  test("the network mode needs a pool, then switches", async ({ page }, testInfo) => {
    const text = uiText(testInfo);
    /** Sets or removes the node's pool, as another admin would meanwhile. */
    const setPool = (pool: Record<string, string> | null) =>
      page.evaluate(async (change) => {
        const answer = await fetch("/api/application/nodes/node_01jd0000000000000000000001", {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ macvlan: { pool: change } }),
        });
        return answer.status;
      }, pool);
    const pool = {
      subnet: "192.168.10.0/24",
      gateway: "192.168.10.1",
      ip_range: "192.168.10.128/25",
    };

    // TASK-0597: without a pool the mode is not offered, with the reason.
    await page.goto(`${SURVIVAL_ADMIN}?tab=startup&mock=servers`);
    await expect(page.locator("[data-refused-modes]")).toBeVisible();
    const macvlan = page.locator('input[type=radio][value="macvlan"]');
    await expect(macvlan).toHaveCount(0);
    expect(await setPool(pool)).toBe(200);

    await page.goto(`${SURVIVAL_ADMIN}?tab=startup`);
    await macvlan.focus();
    await page.keyboard.press("Space");
    await expect(macvlan).toBeChecked();
    // The pool can disappear between loading and saving: the panel refuses.
    expect(await setPool(null)).toBe(200);
    // TASK-0435: the one startup editor saves through the settings save bar.
    await pressButton(page, text("Save startup settings"));
    await expect(
      page.getByText(
        text("The server's node has no macvlan pool. Set up the pool on the node page first."),
      ),
      // The admin page loads several queries; under a full parallel run the save can take longer.
    ).toBeVisible({ timeout: 15_000 });
    expect(await setPool(pool)).toBe(200);
    await pressButton(page, text("Save startup settings"));
    await expect(page.getByText(text("Startup saved. It applies at the next start."))).toBeVisible({
      timeout: 15_000,
    });
  });
});

interface State {
  name: string;
  open: (page: Page, text: (s: string) => string | RegExp) => Promise<void>;
}

const states: State[] = [
  {
    name: "console with all five feature notices",
    open: (page) => openConsole(page, "features"),
  },
  ...FEATURES.map((feature) => ({
    name: `the ${feature} dialog`,
    open: async (page: Page, text: (s: string) => string | RegExp) => {
      await openConsole(page, "features");
      await review(page, feature, text);
    },
  })),
  ...FEATURES.map((feature) => ({
    name: `the ${feature} dialog without permissions`,
    open: async (page: Page, text: (s: string) => string | RegExp) => {
      await openConsole(page, "features-subuser");
      await review(page, feature, text);
    },
  })),
  {
    name: "node page with the macvlan pool form",
    open: async (page) => {
      await page.goto(`${NODE}?tab=ports&mock=servers`);
      await expect(page.locator('input[name="ip_range"]')).toBeVisible();
    },
  },
  {
    name: "admin server page with the network mode",
    open: async (page) => {
      await page.goto(`${SURVIVAL_ADMIN}?tab=startup&mock=servers`);
      await expect(page.locator("[data-refused-modes]")).toBeVisible();
    },
  },
];

for (const colorScheme of ["light", "dark"] as const) {
  for (const state of states) {
    // AC: SPEC-0013 AC-06
    test(`axe: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme });
      await state.open(page, uiText(testInfo));
      await expectNoAxeViolations(page);
    });
  }
}

test.describe("reflow at 320 CSS px", () => {
  test.use({ viewport: { width: 320, height: 640 } });
  for (const state of states) {
    // AC: SPEC-0013 AC-06
    test(`320 px: ${state.name}`, async ({ page }, testInfo) => {
      await state.open(page, uiText(testInfo));
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});

test.describe("reflow at 320 CSS px with German text", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const feature of FEATURES) {
    // AC: SPEC-0013 AC-06
    test(`320 px German: the ${feature} dialog`, async ({ page }, testInfo) => {
      test.skip(testInfo.project.name !== "mock", "German runs once, in the mock project");
      await page.goto(`${LOBBY}?mock=features`);
      const button = page
        .locator(`[data-feature="${feature}"]`)
        .getByRole("button", { name: "Prüfen" });
      await button.focus();
      await page.keyboard.press("Enter");
      await expect(page.locator(`[data-feature-dialog="${feature}"]`)).toBeVisible();
      await expectNoHorizontalScroll(page);
      await expectNoTruncation(page);
    });
  }
});
