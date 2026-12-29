// TASK-0593: the admin node and allocation parity views in the mock build.
// AC-01: the node fields save from the keyboard; a bulk address change shows
// its diff before it is applied. AC-02: bulk power lists the result of every
// server. AC-03: the database list of a host pages and links to the server.
// Reflow at 320 CSS px in German and axe in both colour schemes cover the
// new views, with screenshots for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";
import { clickMenuItem } from "./helpers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const SETTINGS = `${NODE}?tab=settings&mock=servers`;
const SERVERS = `${NODE}?tab=servers&mock=servers`;
const PORTS = `${NODE}/allocations?mock=servers`;
const HOSTS = "/admin/database-hosts?mock=servers";
const HOST_NAME = "MariaDB auf Knoten 1";
const ORPHAN_HOST = "Externer MySQL-Cluster im Rechenzentrum Frankfurt (Produktion)";

async function openHostDatabases(page: Page, name: string) {
  await page.getByRole("button", { name: `Details of ${name}` }).click();
  return page.getByRole("region", { name: `Databases on ${name}` });
}

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test("AC-01: node details, CPU and SFTP fields save with the keyboard", async ({ page }) => {
    await page.goto(SETTINGS);
    const description = page.getByLabel("Description");
    await description.focus();
    await page.keyboard.type("Frankfurt, Ryzen 9 7950X");
    await page.keyboard.press("Tab");
    await expect(page.getByRole("switch", { name: /Public: automatic placement/ })).toBeFocused();
    await page.keyboard.press("Space");
    await page.keyboard.press("Tab");
    await page.keyboard.type("bad host!");
    await page.keyboard.press("Enter");
    const alias = page.getByLabel("SFTP alias");
    await expect(alias).toBeFocused();
    await expect(alias).toHaveAttribute("aria-invalid", "true");
    await alias.fill("files.example.com");
    await page.keyboard.press("Enter");
    await expect(page.getByText("The details were saved.")).toBeVisible();
    await expect(page.getByText("Not public", { exact: true })).toBeVisible();

    const capacity = page.getByLabel("CPU capacity (%)");
    await capacity.fill("1600");
    await page.keyboard.press("Enter");
    await expect(page.getByText("The settings were saved.")).toBeVisible();

    const sessions = page.getByLabel("SFTP sessions per user and server");
    await sessions.fill("0");
    await page.keyboard.press("Enter");
    await expect(sessions).toBeFocused();
    await expect(sessions).toHaveAttribute("aria-invalid", "true");
    await sessions.fill("6");
    await page.getByRole("switch", { name: "SFTP with SSH keys only" }).check();
    await page.getByRole("button", { name: "Save SFTP and uploads" }).click();
    await expect(page.getByText("The SFTP and upload settings were saved.")).toBeVisible();

    // The panel's answer is what the page shows: the overview lists the description,
    // with the facts of the host in the folded technical details.
    await page.getByRole("tab", { name: "Overview" }).click();
    await page.locator("[data-node-details] summary").click();
    await expect(page.getByText("Frankfurt, Ryzen 9 7950X")).toBeVisible();
    await page.getByRole("tab", { name: "Settings" }).click();
    await expect(page.getByLabel("SFTP alias")).toHaveValue("files.example.com");
    await expect(page.getByLabel("CPU capacity (%)")).toHaveValue("1600");
    await expect(page.getByLabel("SFTP sessions per user and server")).toHaveValue("6");
    await expect(page.getByRole("switch", { name: "SFTP with SSH keys only" })).toBeChecked();
  });

  test("AC-01: port flags and a bulk address change with its preview", async ({ page }) => {
    await page.goto(PORTS);
    const table = page.getByRole("table", { name: "Ports of node-1" });
    const menu = table.getByRole("button", { name: "Actions for 203.0.113.5:25566" });
    await menu.click();
    await clickMenuItem(page, "Edit port");
    const edit = page.getByRole("dialog", { name: "Edit 203.0.113.5:25566" });
    await edit.getByRole("checkbox", { name: "Locked" }).check();
    await edit.getByRole("checkbox", { name: "Show the port in the address" }).uncheck();
    await edit.getByRole("button", { name: "Save port" }).click();
    await expect(edit).toBeHidden();
    await expect(menu).toBeFocused();
    const row = table.getByRole("row").filter({ hasText: ":25566" });
    await expect(row.locator("[data-badge=locked]")).toBeVisible();
    await expect(row.locator("[data-badge=port-hidden]")).toBeVisible();

    // 203.0.113.5 holds assigned ports: the preview blocks the change.
    const trigger = page.getByRole("button", { name: "Change address: 203.0.113.5" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Change the address 203.0.113.5" });
    await expect(dialog.getByLabel("New address")).toBeFocused();
    await page.keyboard.type("198.51.100.20");
    await page.keyboard.press("Enter");
    await expect(dialog.locator("[data-ip-preview]")).toBeVisible();
    await expect(dialog.locator("[data-ip-blocked]")).toBeVisible();
    await expect(dialog.getByRole("button", { name: "Change address" })).toBeDisabled();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();

    // A free address: create ports there, then move them with the preview.
    await page.getByRole("button", { name: "Create ports" }).click();
    const create = page.getByRole("dialog", { name: "Create ports on node-1" });
    await create.getByLabel("Address, CIDR or hostname").fill("203.0.113.7");
    await page.keyboard.press("Tab");
    await page.keyboard.type("27000-27002");
    await page.keyboard.press("Enter");
    await expect(create).toBeHidden();
    await page.getByRole("button", { name: "Change address: 203.0.113.7" }).click();
    const move = page.getByRole("dialog", { name: "Change the address 203.0.113.7" });
    await move.getByLabel("New address").fill("198.51.100.20");
    await move.getByRole("button", { name: "Show preview" }).click();
    await expect(move.locator("[data-ip-summary]")).toHaveText(
      "3 ports move from 203.0.113.7 to 198.51.100.20.",
    );
    await expect(move.locator("[data-ip-row=move]")).toHaveCount(3);
    await move.getByRole("button", { name: "Change address" }).click();
    await expect(move).toBeHidden();
    await expect(
      page
        .getByRole("status")
        .filter({ hasText: "Ports moved from 203.0.113.7 to 198.51.100.20: 3." }),
    ).toBeVisible();
    await expect(page.locator('[data-address="198.51.100.20"]')).toBeVisible();
    await expect(page.locator('[data-address="203.0.113.7"]')).toHaveCount(0);
    await expect(page.getByRole("heading", { level: 2, name: "Ports" })).toBeFocused();
  });

  test("AC-02: bulk power shows the result of every server", async ({ page }) => {
    await page.goto(SERVERS);
    const section = page.getByRole("region", { name: "Power for all servers" });
    await section.getByLabel("Action").selectOption("start");
    const send = section.getByRole("button", { name: "Send to all servers" });
    await send.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog", { name: "Start the servers on node-1?" });
    await expect(dialog).toContainText("The node has 3 servers.");
    await dialog.getByRole("button", { name: "Start" }).click();
    await expect(section.getByText("The command was queued for 1 server.")).toBeVisible();
    const results = section.getByRole("region", { name: "Results: Start" });
    const rows = results.getByRole("listitem");
    await expect(rows).toHaveCount(3);
    await expect(results.locator('[data-power-result="succeeded"]')).toHaveCount(1, {
      timeout: 20_000,
    });
    await expect(results.locator('[data-power-result="untouched"]')).toHaveCount(2);
    await expect(results.locator("[data-power-summary]")).toHaveText(
      "1 done, 0 failed, 0 in progress.",
    );
  });

  test("AC-03: the databases of a host page and link to their server", async ({ page }) => {
    await page.goto(HOSTS);
    const section = await openHostDatabases(page, HOST_NAME);
    const rows = section.getByRole("listitem");
    await expect(rows).toHaveCount(2);
    const more = section.getByRole("button", { name: "Load more databases" });
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(rows).toHaveCount(3);
    await expect(more).toBeHidden();
    await expect(section.getByRole("link").first()).toHaveAttribute(
      "href",
      "/admin/servers/srv_01jd0000000000000000000001",
    );
    // A database whose server was removed is marked, without a link.
    const orphans = await openHostDatabases(page, ORPHAN_HOST);
    await expect(orphans.locator("[data-badge=orphaned]")).toBeVisible();
    await expect(orphans.getByRole("link")).toHaveCount(0);
  });
});

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const [path, text] of [
    [SETTINGS, "SFTP und Uploads"],
    [SERVERS, "Ein/Aus für alle Server"],
    [PORTS, "Adresse ändern"],
  ] as const) {
    test(`no horizontal scroll: ${path}`, async ({ page }) => {
      await page.goto(path);
      // The settings name the group in their closed list of sections too.
      await expect(page.getByText(text).filter({ visible: true }).first()).toBeVisible();
      await expectNoHorizontalScroll(page);
    });
  }
  test("no horizontal scroll: host databases", async ({ page }) => {
    await page.goto(HOSTS);
    await page.getByRole("button", { name: `Details zu ${HOST_NAME}` }).click();
    await expect(page.getByRole("region", { name: `Datenbanken auf ${HOST_NAME}` })).toBeVisible();
    await expectNoHorizontalScroll(page);
  });
});

const STATES = [
  {
    name: "node-settings",
    path: SETTINGS,
    ready: async (page: Page) => {
      await expect(page.locator("[data-node-sftp]")).toBeVisible();
    },
  },
  {
    name: "node-power-results",
    path: SERVERS,
    ready: async (page: Page) => {
      const section = page.getByRole("region", { name: "Ein/Aus für alle Server" });
      await section.getByRole("button", { name: "An alle Server senden" }).click();
      await page.getByRole("alertdialog").getByRole("button", { name: "Neu starten" }).click();
      await expect(section.locator("[data-power-results]")).toBeVisible();
    },
  },
  {
    name: "ip-preview",
    path: PORTS,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Adresse ändern: 203.0.113.5" }).click();
      const dialog = page.getByRole("dialog");
      await dialog.getByLabel("Neue Adresse").fill("198.51.100.20");
      await dialog.getByRole("button", { name: "Vorschau anzeigen" }).click();
      await expect(dialog.locator("[data-ip-preview]")).toBeVisible();
    },
  },
  {
    name: "host-databases",
    path: HOSTS,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: `Details zu ${HOST_NAME}` }).click();
      await expect(page.locator("[data-host-database]").first()).toBeVisible();
    },
  },
] as const;

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const state of STATES) {
        test(`axe and screenshot: ${state.name} (${colorScheme})`, async ({ page }, testInfo) => {
          await page.emulateMedia({ colorScheme });
          await page.goto(state.path);
          await state.ready(page);
          await waitForAnimations(page);
          await expectNoAxeViolations(page);
          await page.screenshot({
            path: testInfo.outputPath(`${state.name}-${width}-${colorScheme}.png`),
            fullPage: true,
          });
        });
      }
    }
  });
}
