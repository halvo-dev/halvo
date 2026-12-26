// SPEC-0008 AC-14 (activity and webhook part), TASK-0074: axe on the server
// activity, the audit log and the webhook pages in both color schemes (every
// state the mock can show: lists, filters, validation errors, the secret shown
// once, a deactivated webhook, an opened payload, the delete dialog), reflow at
// 320 CSS px with long German text, keyboard-only flows (create with the secret
// panel, test send, "load older" focus) and no CSP violation by the CodeMirror
// template editor.
import { expect, type Page, test } from "@playwright/test";
import type { WebhookMockState } from "../src/mocks/activity-webhooks";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { pressButton, recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "srv_01jd0000000000000000000001";
const DISCORD = "whk_01jd0000000000000000000001";
const MONITORING = "whk_01jd0000000000000000000002";
const GLOBAL = "whk_01jd0000000000000000000003";
const SERVER_WEBHOOKS = `/servers/${LOBBY}/webhooks`;

interface PageState {
  name: string;
  open: (page: Page) => Promise<void>;
}

async function createServerWebhook(page: Page) {
  await page.goto(`${SERVER_WEBHOOKS}/new?mock=servers`);
  await page.getByLabel("Name", { exact: true }).fill("Status-Kanal");
  await page.getByLabel("Endpoint URL").fill("https://discord.com/api/webhooks/1/token");
  await page.locator('input[data-event="server:crashed"]').check();
  await page.getByRole("button", { name: "Create webhook" }).click();
  await expect(page.getByRole("heading", { name: "Signing secret" })).toBeVisible();
}

const states: PageState[] = [
  {
    name: "server activity",
    open: async (page) => {
      await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
      await expect(page.getByRole("list", { name: "Activity of Lobby" })).toBeVisible();
    },
  },
  {
    name: "server activity filtered to nothing",
    open: async (page) => {
      await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
      await page.getByLabel("Event").selectOption("server:install.finish");
      await expect(page.getByText(/No events of this kind yet/)).toBeVisible();
    },
  },
  {
    name: "audit log with a field error",
    open: async (page) => {
      await page.goto("/admin/activity?mock=servers");
      await expect(page.getByRole("list", { name: "Audit log" })).toBeVisible();
      await page.getByLabel("Search by ID").fill("lobby");
      await page.getByRole("button", { name: "Search", exact: true }).click();
      await expect(page.getByText(/Enter a full ID such as srv_01jd/)).toBeVisible();
    },
  },
  {
    name: "server webhooks",
    open: async (page) => {
      await page.goto(`${SERVER_WEBHOOKS}?mock=servers`);
      await expect(page.getByRole("table", { name: "Webhooks of Lobby" })).toBeVisible();
      await expect(page.locator('[data-health="loading"]')).toHaveCount(0);
    },
  },
  {
    name: "new webhook with errors, a header and the template editor",
    open: async (page) => {
      await page.goto(`${SERVER_WEBHOOKS}/new?mock=servers`);
      await page.getByRole("button", { name: "Add header" }).click();
      await page.getByLabel("Header name").fill("Cookie");
      await page.getByLabel("Send a custom payload").check();
      await page.getByRole("button", { name: "Create webhook" }).click();
      await expect(page.getByText("Enter a name.")).toBeVisible();
      await expect(page.locator("[data-template]")).toBeVisible();
    },
  },
  {
    name: "secret shown once",
    open: createServerWebhook,
  },
  {
    name: "deactivated webhook with template, headers and an open payload",
    open: async (page) => {
      await page.goto(`${SERVER_WEBHOOKS}/${MONITORING}?mock=servers`);
      await expect(page.getByText("This webhook was turned off")).toBeVisible();
      await page
        .getByRole("button", { name: /^Details of / })
        .first()
        .click();
      await expect(page.locator("pre").first()).toBeVisible();
    },
  },
  {
    // TASK-0312: the edit form lives in a side sheet.
    name: "webhook edit sheet",
    open: async (page) => {
      await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
      await page.getByRole("button", { name: "Edit webhook" }).click();
      await expect(page.getByRole("dialog", { name: /^Edit “/ })).toBeVisible();
      await expect(page.getByLabel("Name", { exact: true })).toBeFocused();
    },
  },
  {
    name: "webhook with a test result and the delete dialog",
    open: async (page) => {
      await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
      await page.getByRole("button", { name: "Send a test event" }).click();
      await expect(page.locator("[data-test-result]")).toBeVisible();
      await page.getByRole("button", { name: "Delete webhook" }).click();
      await expect(page.getByRole("alertdialog")).toBeVisible();
    },
  },
  {
    name: "global webhooks",
    open: async (page) => {
      await page.goto("/admin/webhooks?mock=servers");
      await expect(page.getByRole("link", { name: "Audit-Export" })).toBeVisible();
      await expect(page.getByText("No deliveries yet")).toBeVisible();
    },
  },
  {
    name: "global webhook",
    open: async (page) => {
      await page.goto(`/admin/webhooks/${GLOBAL}?mock=servers`);
      await expect(page.getByRole("heading", { level: 1, name: "Audit-Export" })).toBeVisible();
      const technical = page.locator('[data-slot="technical-details"]').first();
      await technical.getByText("Technical details").click();
      await expect(technical.getByText("admin:server.create", { exact: true })).toBeVisible();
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

  // TASK-0191 AC-03 (D67).

  // AC: SPEC-0008 AC-14
  test("redelivery action and status", async ({ page }, testInfo) => {
    await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
    const original = page
      .getByRole("table", { name: "Zustellprotokoll" })
      .locator("tbody tr[data-delivery]")
      .first();
    const sourceId = await original.getAttribute("data-delivery");
    const item = page.locator(`[data-delivery="${sourceId}"]`);
    const action = item.getByRole("button", { name: "Erneut zustellen", exact: true });
    await action.focus();
    await page.keyboard.press("Enter");
    await expect(item.getByRole("status")).toHaveText("Eine neue Zustellung wurde eingeplant.");
    await expect(action).toBeFocused();
    await expectNoHorizontalScroll(page);
    await expectNoAxeViolations(page);
    await action.scrollIntoViewIfNeeded();
    await page.screenshot({ path: testInfo.outputPath("redelivery-de-320.png") });
  });

  // AC: SPEC-0008 AC-14
  test("server activity", async ({ page }) => {
    await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
    await expect(page.getByRole("list", { name: "Aktivität von Lobby" })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0008 AC-14
  test("audit log", async ({ page }) => {
    await page.goto("/admin/activity?mock=servers");
    await expect(page.getByRole("list", { name: "Auditprotokoll" })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0008 AC-14
  test("webhook list and a webhook with a long name", async ({ page }) => {
    await page.goto(`${SERVER_WEBHOOKS}?mock=servers`);
    await expect(page.getByRole("table", { name: "Webhooks von Lobby" })).toBeVisible();
    await expect(page.getByText("7 von 9 erfolgreich")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.goto(`${SERVER_WEBHOOKS}/${MONITORING}?mock=servers`);
    await expect(page.getByText("Dieser Webhook wurde ausgeschaltet")).toBeVisible();
    await page
      .getByRole("button", { name: /^Details zu / })
      .first()
      .click();
    await expectNoHorizontalScroll(page);
  });

  // AC: SPEC-0008 AC-14
  test("new webhook with a header, the template editor and the secret", async ({ page }) => {
    await page.goto(`${SERVER_WEBHOOKS}/new?mock=servers`);
    await page.getByRole("button", { name: "Header hinzufügen" }).click();
    await page.getByLabel("Eigene Payload senden").check();
    await expect(page.locator("[data-template]")).toBeVisible();
    await expectNoHorizontalScroll(page);
    await page.getByLabel("Name", { exact: true }).fill("Status");
    await page.getByLabel("Endpunkt-URL").fill("https://discord.com/api/webhooks/1/token");
    await page.locator('input[data-event="server:crashed"]').check();
    await page.getByLabel("Eigene Payload senden").uncheck();
    await page.getByRole("button", { name: "Entfernen" }).click();
    await page.getByRole("button", { name: "Webhook anlegen" }).click();
    await expect(page.getByRole("heading", { name: "Signaturgeheimnis" })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

test.describe("keyboard only", () => {
  for (const [scope, path] of [
    ["server", `${SERVER_WEBHOOKS}/${DISCORD}`],
    ["global", `/admin/webhooks/${GLOBAL}`],
  ] as const) {
    // TASK-0191 AC-03 (D67).
    // AC: SPEC-0008 AC-14
    test(`redeliver ${scope} webhook by keyboard`, async ({ page }, testInfo) => {
      await page.emulateMedia({ reducedMotion: "reduce" });
      await page.goto(`${path}?mock=servers`);
      if (scope === "global") {
        // The default global fixture deliberately has an empty delivery log.
        await expect(page.getByRole("heading", { level: 1, name: "Audit-Export" })).toBeVisible();
        await page.evaluate(
          ({ globalId, serverId }) => {
            const raw = sessionStorage.getItem("halvo.mock-panel");
            if (raw === null) throw new Error("mock state missing");
            const state = JSON.parse(raw) as { webhooks: WebhookMockState };
            const source = state.webhooks.deliveries[serverId]?.[0];
            if (source === undefined) throw new Error("source delivery fixture missing");
            state.webhooks.deliveries[globalId] = [
              {
                ...source,
                id: "whd_01jd0000000000000000000999",
                event: "admin:server.create",
                payload: JSON.stringify({ event: "admin:server.create" }),
                state: "failed",
                status_code: 503,
              },
            ];
            sessionStorage.setItem("halvo.mock-panel", JSON.stringify(state));
          },
          { globalId: GLOBAL, serverId: DISCORD },
        );
        await page.goto(path); // no mock query: load the saved fixture
      }
      const original = page
        .getByRole("table", { name: "Delivery log" })
        .locator("tbody tr[data-delivery]")
        .first();
      const sourceId = await original.getAttribute("data-delivery");
      expect(sourceId).toBeTruthy();
      const item = page.locator(`[data-delivery="${sourceId}"]`);
      const action = item.getByRole("button", { name: "Redeliver", exact: true });
      await expectNoAxeViolations(page);
      await action.focus();
      await page.keyboard.press("Enter");
      await expect(item.getByRole("status")).toHaveText("A new delivery was queued.");
      await expect(action).toBeFocused();
      await expectNoAxeViolations(page);
      await expectNoHorizontalScroll(page);
      await page.setViewportSize({ width: 320, height: 640 });
      // Chromium applies the page header's container units up to 0.3 s after a
      // live resize; what counts is that nothing scrolls sideways once it has.
      await expect(() => expectNoHorizontalScroll(page)).toPass({ timeout: 3000 });
      await action.scrollIntoViewIfNeeded();
      await page.screenshot({ path: testInfo.outputPath(`redelivery-${scope}-320.png`) });
    });
  }

  // AC: SPEC-0008 AC-14
  test("create a webhook, see the secret once, open it and send a test", async ({ page }) => {
    const violations = await recordCspViolations(page);
    await page.goto(`${SERVER_WEBHOOKS}?mock=servers`);
    const newLink = page.getByRole("link", { name: "New webhook" });
    await newLink.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { level: 1 })).toBeFocused();

    await page.getByLabel("Name", { exact: true }).focus();
    await page.keyboard.type("Status-Kanal");
    await page.keyboard.press("Tab");
    await expect(page.getByLabel("Description (optional)")).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(page.getByLabel("Endpoint URL")).toBeFocused();
    await page.keyboard.type("https://discord.com/api/webhooks/1/token");
    await expect(page.getByLabel("Discord message")).toBeChecked();

    // N4: the Tab order through the picker: filter, Select all, Clear, first event.
    await page.getByLabel("Filter events").focus();
    await page.keyboard.press("Tab");
    await expect(
      page.getByRole("button", { name: /^Select all\s*: Server events$/ }),
    ).toBeFocused();
    await page.keyboard.press("Tab");
    const clear = page.getByRole("button", { name: /^Clear\s*: Server events$/ });
    await expect(clear).toBeFocused();
    await expect(clear).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Tab");
    await expect(page.locator('input[data-event="server:allocation.create"]')).toBeFocused();

    const crashed = page.locator('input[data-event="server:crashed"]');
    await crashed.focus();
    await page.keyboard.press("Space");
    await expect(crashed).toBeChecked();

    // The template editor (CodeMirror in a shadow root) works under the CSP and Esc, Tab leaves it.
    const template = page.getByLabel("Send a custom payload");
    await template.focus();
    await page.keyboard.press("Space");
    const editor = page.getByRole("textbox", { name: "Payload template (JSON)" });
    await expect(editor).toBeVisible();
    await editor.focus();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Tab");
    await expect(editor).not.toBeFocused();
    await expect(page.locator("[data-template=valid]")).toBeVisible();

    await pressButton(page, "Create webhook");
    const heading = page.getByRole("heading", { name: "Signing secret" });
    await expect(heading).toBeFocused();
    const secret = page.getByLabel("Secret (version 1)");
    await expect(secret).toHaveValue(/^[A-Za-z0-9_-]{43}$/);
    const value = await secret.inputValue();
    // The secret never reaches storage or the URL (S-13).
    const stored = await page.evaluate(() =>
      JSON.stringify({ ...window.sessionStorage, ...window.localStorage }),
    );
    expect(stored).not.toContain(value);
    expect(page.url()).not.toContain(value);

    await pressButton(page, "I have stored the secret, open the webhook");
    await expect(page.getByRole("heading", { level: 1 })).toBeFocused();
    await expect(page.getByLabel(/Secret \(version/)).toHaveCount(0);
    await expect(page.getByText(value)).toHaveCount(0);

    await pressButton(page, "Send a test event");
    await expect(page.locator("[data-test-result=ok]")).toContainText("HTTP 204");
    expect(unexpectedCspViolations(await violations())).toEqual([]);
  });

  // AC: SPEC-0008 AC-14
  test("load older deliveries and activity keeps the focus on the first new entry", async ({
    page,
  }) => {
    await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
    // TASK-0312: ten rows at a time; past the loaded page "Show more" loads older deliveries.
    const deliveries = page
      .getByRole("table", { name: "Delivery log" })
      .locator("tbody tr[data-delivery]");
    await expect(deliveries).toHaveCount(10);
    for (let shown = 10; shown < 50; shown += 10) {
      await pressButton(page, "Show more deliveries");
      await expect(deliveries).toHaveCount(shown + 10);
      await expect(deliveries.nth(shown)).toBeFocused();
    }
    await pressButton(page, "Show more deliveries");
    await expect(deliveries).toHaveCount(60);
    await expect(deliveries.nth(50)).toBeFocused();

    await page.goto(`/servers/${LOBBY}/activity?mock=servers`);
    const activity = page.getByRole("list", { name: "Activity of Lobby" });
    await expect(activity.getByRole("article")).toHaveCount(50);
    await pressButton(page, "Load older activity");
    await expect(activity.getByRole("article")).toHaveCount(62);
    // TASK-0286: the first new entry's details button takes the focus.
    await expect(
      activity
        .getByRole("article")
        .nth(50)
        .getByRole("button", { name: /^Details:/ }),
    ).toBeFocused();
  });

  // Task: TASK-0312 AC-03
  test("the edit sheet: focus in the first field, Escape returns it to Edit, Save closes", async ({
    page,
  }) => {
    await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
    const edit = page.getByRole("button", { name: "Edit webhook" });
    await edit.focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: /^Edit “/ });
    await expect(sheet).toBeVisible();
    const name = sheet.getByLabel("Name", { exact: true });
    await expect(name).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(edit).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(name).toBeFocused();
    await page.keyboard.press("End");
    await page.keyboard.type(" (neu)");
    await pressButton(page, "Save changes");
    await expect(sheet).toBeHidden();
    await expect(edit).toBeFocused();
    await expect(page.getByText(/were saved/)).toBeVisible();
  });

  // AC: SPEC-0008 AC-14
  test("rotating the secret returns the focus to the new secret", async ({ page }) => {
    await page.goto(`/admin/webhooks/${GLOBAL}?mock=servers`);
    await pressButton(page, "Rotate the secret");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "Rotate the secret" }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "New signing secret" })).toBeFocused();
    await expect(page.getByLabel("Secret (version 2)")).toHaveValue(/^[A-Za-z0-9_-]{43}$/);
    // M2: closing the panel moves the focus to the section, never to <body>.
    await pressButton(page, "I have stored the new secret");
    // Also when the dialog was still fading out: it must not take the focus back.
    await expect(dialog).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "Signing secret", exact: true })).toBeFocused();
    await expect(page.getByLabel(/Secret \(version/)).toHaveCount(0);
    await expect(page.getByText(/signed with secret version 2/)).toBeVisible();
  });
});

// TASK-0295 (page audit P-05): the lists with delivery health and the
// two-column detail, at 1440 and 390 in both schemes (screenshots for the
// task's Results), plus the raw data behind the disclosure by keyboard.
test.describe("webhooks with delivery health (P-05)", () => {
  test.use({ locale: "de-DE" });

  for (const colorScheme of ["dark", "light"] as const) {
    for (const width of [1440, 390] as const) {
      test(`screens ${width} ${colorScheme}`, async ({ page }, testInfo) => {
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ colorScheme });
        const shots: [string, string, () => Promise<void>][] = [
          [
            "server-webhooks",
            `${SERVER_WEBHOOKS}?mock=servers`,
            async () => {
              await expect(page.getByText("7 von 9 erfolgreich")).toBeVisible();
            },
          ],
          [
            "admin-webhooks",
            "/admin/webhooks?mock=servers",
            async () => {
              await expect(page.getByText("Noch keine Zustellungen")).toBeVisible();
            },
          ],
          [
            "server-webhook-detail",
            `${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`,
            async () => {
              await expect(page.getByText("7 von 9 erfolgreich")).toBeVisible();
            },
          ],
          [
            "admin-webhook-detail",
            `/admin/webhooks/${GLOBAL}?mock=servers`,
            async () => {
              await expect(
                page.getByText("Noch keine Zustellungen", { exact: false }),
              ).toBeVisible();
            },
          ],
        ];
        for (const [name, url, ready] of shots) {
          await page.goto(url);
          await ready();
          await expectNoHorizontalScroll(page);
          await page.screenshot({
            path: testInfo.outputPath(`${name}-${width}-${colorScheme}.png`),
            fullPage: true,
          });
          await page.screenshot({
            path: testInfo.outputPath(`${name}-${width}-${colorScheme}-view.png`),
          });
        }
      });
    }
  }

  test("detail: summary, then its three actions in one row at 1440, deliveries below, raw data by keyboard", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${SERVER_WEBHOOKS}/${DISCORD}?mock=servers`);
    const config = page.locator('[data-column="configuration"]');
    const actions = page.locator('[data-column="actions"]');
    const deliveries = page.locator('[data-column="deliveries"]');
    await expect(deliveries.getByText("7 von 9 erfolgreich")).toBeVisible();
    // The summary takes the full width; test, secret and delete share one row
    // below it, so no half of the page stays empty (TASK-0640, was a rail).
    const summary = await config.boundingBox();
    const row = await actions.boundingBox();
    const below = await deliveries.boundingBox();
    expect(summary && row && row.y >= summary.y + summary.height).toBe(true);
    expect(summary && row && Math.abs(row.width - summary.width) < 1).toBe(true);
    const parts = await actions
      .locator("section")
      .evaluateAll((sections) =>
        sections.map((section) => Math.round(section.getBoundingClientRect().top)),
      );
    expect(parts).toHaveLength(3);
    expect(new Set(parts).size).toBe(1);
    expect(row && below && below.y >= row.y + row.height).toBe(true);
    // Identity, state and the Edit action are visible without scrolling (density rule 1).
    await expect(page.getByRole("button", { name: "Webhook bearbeiten" })).toBeInViewport();
    // The overview names the events; their keys show once the disclosure opens.
    const technical = config.locator('[data-slot="technical-details"]').first();
    await expect(technical.getByText("server:power.start", { exact: true })).toBeHidden();
    await technical.locator("summary").focus();
    await page.keyboard.press("Enter");
    await expect(technical.getByText("server:power.start", { exact: true })).toBeVisible();
  });
});
