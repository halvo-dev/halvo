// TASK-0596: the operations of a node in the mock build. AC-01: the daemon
// settings with every state of a change and its reason. AC-02: removing images
// after a confirmation with the space that was freed, and the diagnostics bundle
// that names what it blacks out. Also the readings of the host and the addresses
// of the node when ports are created. Reflow at 320 CSS px in German and axe in
// both colour schemes, with screenshots for the task's Results.
import { expect, type Page, test } from "@playwright/test";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
  waitForAnimations,
} from "./axe";
import { MOCK_PASSWORD } from "./helpers";

const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const OVERVIEW = `${NODE}?mock=servers`;
const SETTINGS = `${NODE}?tab=settings&mock=servers`;
const PORTS = `${NODE}/allocations?mock=servers`;

const state = (page: Page, name: string) => page.locator(`[data-daemon-state=${name}]`);
const group = (page: Page, name: string) => page.locator(`[data-node-daemon=${name}]`);

/** The node panel asks again every two seconds while a run or a change is open. */
const RESULT = { timeout: 20_000 };

async function confirmSudo(page: Page, password: string) {
  const dialog = page.getByRole("dialog");
  await dialog
    .getByLabel(password, { exact: true })
    .and(page.locator("input[type=password]"))
    .fill(MOCK_PASSWORD);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
}

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0596 AC-01
  test("a refused change names its field, and the corrected one is applied", async ({ page }) => {
    await page.goto(SETTINGS);
    await expect(state(page, "applied")).toBeVisible();
    const containers = group(page, "containers");
    const zone = containers.getByLabel("Time zone of the servers");
    await zone.fill("Mars/Olympus");
    await page.keyboard.press("Enter");
    await expect(state(page, "pending")).toBeVisible();
    await expect(state(page, "rejected")).toBeVisible(RESULT);
    await expect(state(page, "rejected").locator("[data-rejected-field=timezone]")).toContainText(
      "Time zone of the servers: ",
    );
    await expect(containers.locator("[data-rejected=timezone]")).toBeVisible();

    // Another edit is not lost while the change is on its way.
    const files = group(page, "files");
    await files.getByLabel("Time limit of a download from a URL (seconds)").fill("1800");
    await zone.fill("Europe/Berlin");
    await page.keyboard.press("Escape");
    await containers.getByRole("button", { name: "Save containers and logs" }).click();
    await expect(state(page, "applied")).toBeVisible(RESULT);
    await expect(zone).toHaveValue("Europe/Berlin");
    await expect(files.getByLabel("Time limit of a download from a URL (seconds)")).toHaveValue(
      "1800",
    );
  });

  // Task: TASK-0596 AC-01
  test("a change that cuts the node off is taken back", async ({ page }) => {
    await page.goto(SETTINGS);
    const listeners = group(page, "listeners");
    const address = listeners.getByLabel("Address for console and files");
    await address.fill(":9999");
    // The first Escape closes the suggestions, not more.
    await page.keyboard.press("Escape");
    await expect(address).toHaveValue(":9999");
    await listeners.getByRole("button", { name: "Save addresses" }).click();
    await expect(state(page, "disconnected")).toContainText("the result of the change is open");
    await expect(state(page, "rolled_back")).toContainText(
      "could not reach the panel for five minutes",
      RESULT,
    );
    await expect(state(page, "rolled_back").locator("[data-not-applied=listen]")).toContainText(
      ":9999",
    );
    await expect(listeners.getByRole("status")).toBeEmpty();
  });

  // Task: TASK-0596 AC-02
  test("removing images shows the space that was freed", async ({ page }) => {
    await page.goto(OVERVIEW);
    const card = page.locator("[data-docker-storage]");
    await expect(card.locator("[data-docker-usage=measured]")).toContainText("5 of 9 in use");
    const trigger = card.getByRole("button", { name: "Remove unused images" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText(
      "Images pulled by hand are removed too when their name starts with an allowed prefix and no container uses them.",
    );
    await dialog.getByRole("button", { name: "Show what would be removed" }).click();
    await expect(dialog.getByRole("status")).toContainText("4 images would be removed", RESULT);
    await dialog.getByRole("button", { name: "Remove images" }).click();
    await expect(dialog).toBeHidden();
    await expect(trigger).toBeFocused();
    // The page stays usable during the run.
    await expect(page.getByRole("tab", { name: "Settings" })).toBeEnabled();
    await expect(card.locator("[data-docker-freed]")).toHaveText(
      "Up to 3.6 GiB freed, 4 images removed.",
      RESULT,
    );
  });

  // Task: TASK-0596 AC-02
  test("the bundle names what it blacks out before and after it is made", async ({ page }) => {
    await page.goto(OVERVIEW);
    const card = page.locator("[data-diagnostics]");
    await expect(card).toContainText("Always passwords, tokens, keys, paths");
    await expect(card.getByRole("link", { name: "Download bundle" })).toHaveCount(0);
    await card.getByLabel("Log lines (1 to 500)").fill("100");
    await page.keyboard.press("Enter");
    await confirmSudo(page, "Password");
    await expect(card.locator("[data-redacted]")).toContainText("URL of the panel", RESULT);
    // A download goes past the service worker of the mock build, so the file is read here.
    const link = card.getByRole("link", { name: "Download bundle" });
    await expect(link).toHaveAttribute("download", "");
    const text = await link.evaluate(async (element) =>
      (await fetch((element as HTMLAnchorElement).href)).text(),
    );
    expect(text).toContain("panel: [redacted]");
  });

  // Task: TASK-0596 (F2-AO-04)
  test("ports take an address of the node from the list, by keyboard and pointer", async ({
    page,
  }) => {
    await page.goto(PORTS);
    await page.getByRole("button", { name: "Create ports" }).click();
    const dialog = page.getByRole("dialog");
    const address = dialog.getByRole("combobox").first();
    await address.focus();
    await page.keyboard.press("ArrowDown");
    const options = dialog.getByRole("option");
    await expect(options).toHaveCount(4);
    await expect(options.filter({ hasText: "203.0.113.5" })).toContainText("ports");
    await expectNoAxeViolationsWithOpenMenu(page);
    await address.fill("10.");
    await expect(options).toHaveCount(1);
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(address).toHaveValue("10.20.0.4");
    await expect(dialog).toBeVisible();

    await dialog.getByRole("button", { name: "Show the addresses of the node" }).click();
    await options.filter({ hasText: "203.0.113.6" }).click();
    await expect(address).toHaveValue("203.0.113.6");
    // Free text stays.
    await address.fill("198.51.100.0/30");
    await expect(address).toHaveValue("198.51.100.0/30");
  });
});

const STATES = [
  {
    name: "node-overview",
    path: OVERVIEW,
    ready: async (page: Page) => {
      await expect(page.locator("[data-host-usage]")).toBeVisible();
      await expect(page.locator("[data-docker-usage=measured]")).toBeVisible();
      await expect(page.locator("[data-diagnostics] form")).toBeVisible();
    },
  },
  {
    name: "node-prune-dialog",
    path: OVERVIEW,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Ungenutzte Images entfernen" }).click();
      const dialog = page.getByRole("alertdialog");
      await dialog.getByRole("button", { name: "Anzeigen, was entfernt würde" }).click();
      await expect(dialog.getByRole("status")).toContainText("4 Images würden entfernt", RESULT);
      await dialog.getByText("Images, die entfernt würden").click();
    },
  },
  {
    name: "node-runs-done",
    path: OVERVIEW,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Ungenutzte Images entfernen" }).click();
      const dialog = page.getByRole("alertdialog");
      await dialog.getByRole("button", { name: "Images entfernen" }).click();
      await expect(page.locator("[data-docker-freed]")).toBeVisible(RESULT);
      const card = page.locator("[data-diagnostics]");
      await card.getByRole("button", { name: "Paket zusammenstellen" }).click();
      await confirmSudo(page, "Passwort");
      await expect(card.locator("[data-redacted]")).toBeVisible(RESULT);
      await card.getByText("Text anzeigen").click();
    },
  },
  {
    name: "node-prune-failed",
    path: SETTINGS,
    ready: async (page: Page) => {
      // In the mock build a node with this log level stops midway.
      const containers = group(page, "containers");
      await containers.getByLabel("Protokollstufe des Daemons").selectOption("error");
      await containers.getByRole("button", { name: "Container und Protokolle speichern" }).click();
      await expect(state(page, "pending")).toBeVisible();
      await expect(state(page, "applied")).toBeVisible(RESULT);
      await page.getByRole("tab", { name: "Übersicht" }).click();
      await page.getByRole("button", { name: "Ungenutzte Images entfernen" }).click();
      await page.getByRole("button", { name: "Images entfernen", exact: true }).click();
      await expect(page.locator("[data-docker-storage]").getByRole("alert")).toContainText(
        "Einige Images sind möglicherweise schon entfernt",
        RESULT,
      );
    },
  },
  {
    name: "node-daemon-settings",
    path: SETTINGS,
    ready: async (page: Page) => {
      await expect(state(page, "applied")).toBeVisible();
      await page.locator("[data-daemon-values] summary").click();
    },
  },
  {
    name: "node-daemon-rejected",
    path: SETTINGS,
    ready: async (page: Page) => {
      const containers = group(page, "containers");
      await containers.getByLabel("Zeitzone der Server").fill("Mars/Olympus");
      await containers.getByLabel(/^Arbeitsspeicher für Installationen/).fill("16384");
      await containers.getByRole("button", { name: "Container und Protokolle speichern" }).click();
      await expect(state(page, "rejected")).toBeVisible(RESULT);
    },
  },
  {
    name: "node-daemon-disconnected",
    path: SETTINGS,
    ready: async (page: Page) => {
      const listeners = group(page, "listeners");
      await listeners.getByLabel("Adresse für Konsole und Dateien").fill(":9999");
      // The addresses of the node with this port are offered.
      await page.keyboard.press("Escape");
      await listeners.getByRole("button", { name: "Adressen speichern" }).click();
      await expect(state(page, "disconnected")).toBeVisible();
    },
  },
  {
    name: "node-daemon-rolled-back",
    path: SETTINGS,
    ready: async (page: Page) => {
      const listeners = group(page, "listeners");
      await listeners.getByLabel("Adresse für Konsole und Dateien").fill(":9999");
      // The addresses of the node with this port are offered.
      await page.keyboard.press("Escape");
      await listeners.getByRole("button", { name: "Adressen speichern" }).click();
      await expect(state(page, "rolled_back")).toBeVisible(RESULT);
    },
  },
  {
    name: "ports-address",
    path: PORTS,
    ready: async (page: Page) => {
      await page.getByRole("button", { name: "Ports anlegen" }).click();
      const dialog = page.getByRole("dialog");
      await dialog.getByRole("button", { name: "Adressen des Knotens anzeigen" }).click();
      await expect(dialog.getByRole("option")).toHaveCount(4);
    },
    popup: true,
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const entry of STATES) {
    test(`no horizontal scroll: ${entry.name}`, async ({ page }) => {
      await page.goto(entry.path);
      await entry.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator(
          "[role=dialog] form, [role=alertdialog], [data-host-usage], [data-docker-storage], [data-diagnostics], [data-node-daemon], [data-daemon-values], [data-daemon-state]",
        )
        .evaluateAll((boxes) =>
          boxes
            .filter((box) => box.scrollWidth > box.clientWidth + 1)
            // Names what sticks out, not only the box.
            .flatMap((box) => {
              const edge = box.getBoundingClientRect().right + 1;
              return [...box.querySelectorAll("*")]
                .filter((inner) => inner.getBoundingClientRect().right > edge)
                .map((inner) => `${inner.tagName} ${inner.textContent}`);
            }),
        );
      expect(cut).toEqual([]);
    });
  }
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  test.describe(`${width} px`, () => {
    test.use({ viewport: { width, height }, locale: "de-DE" });
    for (const colorScheme of ["dark", "light"] as const) {
      for (const entry of STATES) {
        test(`axe and screenshot: ${entry.name} (${colorScheme})`, async ({ page }, testInfo) => {
          await page.emulateMedia({ colorScheme });
          await page.goto(entry.path);
          await entry.ready(page);
          await waitForAnimations(page);
          await page.screenshot({
            path: testInfo.outputPath(`${entry.name}-${width}-${colorScheme}.png`),
            fullPage: true,
          });
          if ("popup" in entry) await expectNoAxeViolationsWithOpenMenu(page);
          else await expectNoAxeViolations(page);
        });
      }
    }
  });
}
