// TASK-0592: the container limits in the mock build. AC-01: a server and a node
// edit, validate and show the defaults, from the keyboard. AC-02: a running
// server asks for a restart after the change. Reflow at 320 CSS px in German
// and axe in both colour schemes, with screenshots for the task's Results.
// TASK-0675 AC-04: the MTU of a node's server network, which waits for the node
// to recreate the network.
// TASK-0682 AC-01: the defaults that a node keeps at its own values.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

// The admin link opens the admin sections of the server page, folded for its owner.
const STARTUP = "/admin/servers/srv_01jd0000000000000000000001?tab=startup&mock=servers";
const NODE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings&mock=servers";
/** A node that keeps some of its container defaults and all console limits. */
const LOCKED_NODE = "/admin/nodes/node_01jd0000000000000000000001?tab=settings&mock=parity";
const CREATE = "/admin/servers/new?mock=servers";
const LONG_LABEL = "traefik.http.routers.rechenzentrum-frankfurt-nord-weltkarte.middlewares";
const LONG_VALUE = "weiterleitung-auf-https@docker,kopfzeilen-fuer-die-weltkarte@docker";

async function openSheet(page: Page, trigger = "Container-Limits bearbeiten") {
  await page.getByRole("button", { name: trigger }).click();
  const sheet = page.getByRole("dialog");
  await expect(sheet.locator("[data-container-fields]")).toBeVisible();
  return sheet;
}

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0592 AC-01, AC-02
  test("a running server takes new limits and then asks for a restart", async ({ page }) => {
    await page.goto(STARTUP);
    const section = page.locator("[data-container-limits]");
    await expect(section).toContainText("From the node");
    await expect(page.locator("[data-badge=restart-required]")).toHaveCount(0);

    const trigger = page.getByRole("button", { name: "Edit container limits" });
    await trigger.focus();
    await page.keyboard.press("Enter");
    const sheet = page.getByRole("dialog", { name: /^Container limits of / });
    const swap = sheet.getByLabel("Swap (MiB)");
    await expect(swap).toBeFocused();
    await swap.fill("-2");
    await page.keyboard.press("Enter");
    await expect(swap).toHaveAttribute("aria-invalid", "true");
    await expect(swap).toBeFocused();
    await expect(sheet.getByText("Enter a whole number from -1 to 1,048,576.")).toBeVisible();
    await swap.fill("-1");
    await page.keyboard.press("Tab");
    await expect(sheet.getByLabel("Process limit (with threads)")).toBeFocused();
    await page.keyboard.type("2048");
    await page.keyboard.press("Tab");
    await page.keyboard.type("256");
    await sheet.getByLabel("Run programs from /tmp").selectOption({ label: "Allowed" });
    await sheet.getByRole("button", { name: "Add label" }).focus();
    await page.keyboard.press("Enter");
    await expect(sheet.getByLabel("Label name")).toBeFocused();
    await page.keyboard.type("traefik.enable");
    await page.keyboard.press("Tab");
    await page.keyboard.type("true");
    await page.keyboard.press("Enter");
    await expect(sheet).toBeHidden();
    await expect(trigger).toBeFocused();

    await expect(page.locator("[data-badge=restart-required]").first()).toBeVisible();
    await expect(section).toContainText("Unlimited");
    await expect(section).toContainText("2,048");
    await expect(section).toContainText("256 MiB");
    await expect(section).toContainText("traefik.enable=true");

    // The set process limit stays: the panel can change it, not remove it.
    await trigger.click();
    const pids = sheet.getByLabel("Process limit (with threads)");
    await expect(pids).toHaveValue("2048");
    await pids.fill("");
    await page.keyboard.press("Enter");
    await expect(pids).toBeFocused();
    await expect(sheet.getByText(/can be changed, but not removed\. Enter/)).toBeVisible();
  });

  // Task: TASK-0592 AC-01
  test("the defaults of a node save and reach its servers", async ({ page }) => {
    await page.goto(NODE);
    const section = page.locator("[data-node-containers=containers]");
    const pids = section.getByLabel("Process limit per server");
    await expect(pids).toHaveValue("512");
    await pids.fill("0");
    await page.keyboard.press("Enter");
    await expect(pids).toBeFocused();
    await expect(pids).toHaveAttribute("aria-invalid", "true");
    await pids.fill("700");
    await section.getByRole("switch", { name: "Run programs from /tmp" }).check();
    const dns = section.getByLabel("DNS servers");
    await dns.fill("127.0.0.1");
    await section.getByRole("button", { name: "Save container defaults" }).click();
    await expect(dns).toBeFocused();
    await expect(section.getByText(/^127\.0\.0\.1 cannot be used/)).toBeVisible();
    await dns.fill("9.9.9.9\n2620:FE::FE");
    await section.getByRole("button", { name: "Save container defaults" }).click();
    await expect(section.getByText("The settings were saved.")).toBeVisible();
    await expect(dns).toHaveValue("9.9.9.9\n2620:fe::fe");

    // Daemons do not apply the console limits yet: the panel refuses other values.
    const console = page.locator("[data-node-containers=console]");
    await console.getByLabel("Console lines per second").fill("4000");
    await console.getByRole("button", { name: "Save console limits" }).click();
    await expect(console.getByRole("alert")).toContainText("nothing was saved");

    await page.goto(STARTUP.replace("&mock=servers", ""));
    const limits = page.locator("[data-container-limits]");
    await expect(limits).toContainText("700");
    await expect(limits).toContainText("Allowed");
  });

  // Task: TASK-0675 AC-04
  test("the MTU of the server network waits, and goes back to Docker's default", async ({
    page,
  }) => {
    await page.goto(NODE);
    const section = page.locator("[data-node-containers=network]");
    const waiting = section.locator("[data-mtu-state=waiting]");
    const mtu = section.getByLabel("MTU of the server network");
    await expect(mtu).toHaveValue("");
    await expect(waiting).toHaveCount(0);
    await mtu.fill("1400");
    await page.keyboard.press("Enter");
    await expect(section.getByText("The settings were saved.")).toBeVisible();
    await expect(waiting).toContainText("Waits for the network to be recreated");
    await expect(waiting).toContainText("keep Docker's default MTU");
    await waiting.getByText("How to have it sooner").focus();
    await page.keyboard.press("Enter");
    await expect(
      waiting.getByText(/^To have the new value sooner, stop all servers/),
    ).toBeVisible();

    // The browser reads "e" as an empty field; it must not become the default.
    await mtu.press("ControlOrMeta+a");
    await mtu.pressSequentially("e");
    await page.keyboard.press("Enter");
    await expect(mtu).toBeFocused();
    await expect(mtu).toHaveAttribute("aria-invalid", "true");
    await expect(section.getByText(/^Enter a whole number from 1,280 to 65,535/)).toBeVisible();

    await mtu.fill("");
    await section.getByRole("button", { name: "Save MTU" }).click();
    await expect(waiting).toHaveCount(0);
    await expect(mtu).toHaveAttribute("aria-invalid", "false");
  });

  // Task: TASK-0682 AC-01
  test("a node keeps its locked defaults and takes the others", async ({ page }) => {
    await page.goto(LOCKED_NODE);
    const containers = page.locator("[data-node-containers=containers]");
    const pids = containers.getByLabel("Process limit per server");
    await expect(pids).toHaveAttribute("readonly", "");
    await expect(pids).toHaveAccessibleDescription(/Locked by the node's configuration\.$/);
    await expect(containers.getByRole("switch", { name: "Run programs from /tmp" })).toBeDisabled();
    await expect(containers.getByLabel("DNS servers")).toHaveAttribute("readonly", "");
    const console = page.locator("[data-node-containers=console]");
    await expect(console.locator("[data-locked-field]")).toHaveCount(2);
    await expect(console.getByRole("button")).toHaveCount(0);
    const sftp = page.locator("[data-node-sftp]");
    await expect(sftp.locator("[data-locked-field=upload_limit_mib]")).toBeVisible();

    // The read-only field stays reachable, so its note can be read.
    await pids.focus();
    await page.keyboard.type("9");
    await expect(pids).toHaveValue("512");
    await page.keyboard.press("Tab");
    const size = containers.getByLabel("Size of /tmp (MiB)");
    await expect(size).toBeFocused();
    await size.fill("256");
    await page.keyboard.press("Enter");
    await expect(containers.getByText("The settings were saved.")).toBeVisible();
    await expect(size).toHaveValue("256");
    await expect(pids).toHaveValue("512");
  });

  // Task: TASK-0592 AC-01
  test("the create form shows the defaults of the chosen node", async ({ page }) => {
    await page.goto(CREATE);
    await page.getByLabel("Node", { exact: true }).selectOption({ index: 1 });
    await page.locator("details[data-optional] > summary").click();
    await expect(page.getByText(/follows its node, currently 512/)).toBeVisible();
    await expect(page.getByText(/-1 allows unlimited swap/)).toBeVisible();
  });
});

const STATES = [
  {
    name: "server-limits",
    path: STARTUP,
    ready: async (page: Page) => {
      await expect(page.locator("[data-container-limits]")).toBeVisible();
    },
  },
  {
    name: "server-sheet",
    path: STARTUP,
    ready: async (page: Page) => {
      const sheet = await openSheet(page);
      await sheet.getByRole("button", { name: "Label hinzufügen" }).click();
      await sheet.getByLabel("Name des Labels").fill(LONG_LABEL);
      await sheet.getByLabel("Wert", { exact: true }).fill(LONG_VALUE);
    },
  },
  {
    name: "server-sheet-errors",
    path: STARTUP,
    ready: async (page: Page) => {
      const sheet = await openSheet(page);
      await sheet.getByRole("button", { name: "Label hinzufügen" }).click();
      await sheet.getByLabel("Name des Labels").fill("com.docker.compose.project");
      await sheet.getByLabel("Swap (MiB)").fill("-5");
      await sheet.getByLabel("Größe von /tmp (MiB)").fill("9000");
      await sheet.getByRole("button", { name: "Übernehmen" }).click();
      await expect(sheet.getByLabel("Swap (MiB)")).toBeFocused();
    },
  },
  {
    name: "server-restart",
    path: STARTUP,
    ready: async (page: Page) => {
      const sheet = await openSheet(page);
      await sheet.getByLabel("Swap (MiB)").fill("2048");
      await sheet.getByRole("button", { name: "Label hinzufügen" }).click();
      await sheet.getByLabel("Name des Labels").fill(LONG_LABEL);
      await sheet.getByLabel("Wert", { exact: true }).fill(LONG_VALUE);
      await sheet.getByRole("button", { name: "Übernehmen" }).click();
      await expect(page.locator("[data-badge=restart-required]").first()).toBeVisible();
    },
  },
  {
    name: "node-defaults",
    path: NODE,
    ready: async (page: Page) => {
      const console = page.locator("[data-node-containers=console]");
      await console.getByLabel("Konsolenzeilen pro Sekunde").fill("4000");
      await console.getByRole("button", { name: "Konsolenlimits speichern" }).click();
      await expect(console.getByRole("alert")).toBeVisible();
    },
  },
  {
    name: "node-mtu",
    path: NODE,
    ready: async (page: Page) => {
      const section = page.locator("[data-node-containers=network]");
      await section.getByLabel("MTU des Servernetzwerks").fill("1400");
      await section.getByRole("button", { name: "MTU speichern" }).click();
      const waiting = section.locator("[data-mtu-state=waiting]");
      await expect(waiting).toContainText("Wartet, bis das Netzwerk neu angelegt wird");
      await waiting.getByText("So gilt der Wert früher").click();
      await expect(waiting.getByText(/^Damit der neue Wert früher gilt/)).toBeVisible();
    },
  },
  {
    name: "node-locked",
    path: LOCKED_NODE,
    ready: async (page: Page) => {
      const locked = page.locator("[data-node-containers] [data-locked-field]");
      await expect(locked).toHaveCount(5);
      await expect(locked.first()).toContainText("Durch die Konfiguration des Knotens gesperrt");
    },
  },
  {
    name: "create-limits",
    path: CREATE,
    ready: async (page: Page) => {
      await page.getByLabel("Knoten", { exact: true }).selectOption({ index: 1 });
      await page.locator("details[data-optional] > summary").click();
      await expect(page.getByText(/folgt seinem Knoten, derzeit 512/)).toBeVisible();
    },
  },
] as const;

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    test(`no horizontal scroll: ${state.name}`, async ({ page }) => {
      await page.goto(state.path);
      await state.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator("[role=dialog] form, [data-container-limits], [data-node-containers]")
        .evaluateAll((boxes) =>
          boxes.filter((box) => box.scrollWidth > box.clientWidth + 1).map((box) => box.className),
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
