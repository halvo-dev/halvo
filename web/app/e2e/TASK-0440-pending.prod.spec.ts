import { expect, type Locator, type Page, test } from "@playwright/test";
import { makeAccount, makeEggRecord, makeSession } from "../src/mocks/fixtures";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

/** Hold a real mutation pending until the assertions finish, then expose its error state. */
async function holdMutation(page: Page, path: string, method: string) {
  let release = () => {};
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  let requests = 0;
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() !== method) return route.fallback();
    requests += 1;
    await gate;
    await route.fulfill({ status: 500, json: { code: "internal" } });
  });
  return { release, requests: () => requests };
}

async function surface(button: Locator) {
  return button.evaluate((element) => {
    const style = getComputedStyle(element);
    return { background: style.backgroundColor, color: style.color, opacity: style.opacity };
  });
}

async function submitPending(page: Page, button: Locator, pendingName: string) {
  await button.focus();
  await page.mouse.move(0, 0);
  const before = await surface(button);
  expect(before.background).not.toBe("rgba(0, 0, 0, 0)");
  await page.keyboard.press("Enter");
  const pending = page.getByRole("button", { name: pendingName, exact: true });
  await expect(pending).toHaveAttribute("aria-busy", "true");
  await expect(pending).toBeDisabled();
  await expect(pending).toHaveCSS("cursor", "progress");
  await expect.poll(() => surface(pending)).toEqual(before);
  await expectNoAxeViolations(page);
  await expectNoHorizontalScroll(page);
  return pending;
}

test.beforeEach(async ({ page }) => {
  await page.route("**/api/**", (route) =>
    route.fulfill({ status: 404, json: { code: "not_found" } }),
  );
  await page.route("**/api/application/nodes?*", (route) =>
    route.fulfill({ json: { data: [], next_cursor: null } }),
  );
  await page.route("**/api/client/auth/session", (route) => route.fulfill({ json: makeSession() }));
  await page.route("**/api/client/account", (route) => route.fulfill({ json: makeAccount() }));
  await page.route("**/api/client/account/admin-grants", (route) =>
    route.fulfill({ json: { root: true, grants: [], auth_version: 1 } }),
  );
});

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(colorScheme, () => {
    test.beforeEach(async ({ page }) => {
      await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    });

    // Task: TASK-0440 AC-01
    // Task: TASK-0440 AC-03
    // Task: TASK-0440 AC-04
    test("settings save keeps its accent during the mutation", async ({ page }) => {
      const mutation = await holdMutation(page, "/api/client/account", "PATCH");
      await page.goto("/account/preferences");
      await page.getByLabel("Email me when my sign-in changes").uncheck();
      const bar = page.getByRole("region", { name: "Unsaved changes" });
      try {
        const pending = await submitPending(
          page,
          bar.getByRole("button", { name: "Save", exact: true }),
          "Saving…",
        );
        await expect(pending).toBeFocused();
        await page.keyboard.press("Enter");
        expect(mutation.requests()).toBe(1);
      } finally {
        mutation.release();
      }
      await expect(bar.getByRole("button", { name: "Save", exact: true })).toHaveAttribute(
        "aria-busy",
        "false",
      );
      await expect(bar.getByRole("alert")).not.toBeEmpty();
    });

    // Task: TASK-0440 AC-03
    test("create form keeps its accent during the mutation", async ({ page }) => {
      const mutation = await holdMutation(page, "/api/application/nodes", "POST");
      await page.goto("/admin/nodes");
      await page.getByRole("button", { name: "Add a node", exact: true }).first().click();
      const dialog = page.getByRole("dialog", { name: "Add a node" });
      await dialog.getByLabel("Name", { exact: true }).fill("pending-node");
      await dialog.getByLabel("Public URL", { exact: true }).fill("https://node.example.com:8443");
      try {
        await submitPending(
          page,
          dialog.getByRole("button", { name: "Create node", exact: true }),
          "Creating…",
        );
        expect(mutation.requests()).toBe(1);
      } finally {
        mutation.release();
      }
      await expect(dialog.getByRole("button", { name: "Create node" })).toHaveAttribute(
        "aria-busy",
        "false",
      );
      await expect(dialog.getByRole("alert")).toBeVisible();
    });

    // Task: TASK-0440 AC-03
    test("dialog confirm keeps its danger accent during the mutation", async ({ page }) => {
      const egg = makeEggRecord({ server_count: 0 });
      const path = `/api/application/eggs/${egg.id}`;
      await page.route(`**${path}`, (route) => route.fulfill({ json: egg }));
      const mutation = await holdMutation(page, path, "DELETE");
      await page.goto(`/admin/eggs/${egg.id}`);
      await page.getByRole("button", { name: "Delete egg", exact: true }).click();
      const dialog = page.getByRole("alertdialog");
      try {
        await submitPending(
          page,
          dialog.getByRole("button", { name: "Delete egg", exact: true }),
          "Deleting…",
        );
        await page.keyboard.press("Escape");
        await expect(dialog).toBeVisible();
        expect(mutation.requests()).toBe(1);
      } finally {
        mutation.release();
      }
      await expect(dialog.getByRole("button", { name: "Delete egg", exact: true })).toHaveAttribute(
        "aria-busy",
        "false",
      );
      await expect(dialog.getByRole("alert")).toBeVisible();
      await dialog.getByRole("button", { name: "Cancel", exact: true }).focus();
      await page.keyboard.press("Enter");
      await expect(dialog).toBeHidden();
      await expect(page.getByRole("button", { name: "Delete egg", exact: true })).toBeFocused();
    });
  });
}
