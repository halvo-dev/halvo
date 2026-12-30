// TASK-0597: the lifecycle settings of a server in the mock build. AC-01: a
// command of its own only for an egg in shell mode, with the substituted
// preview. AC-02: every setting validates and shows the node's default, and
// the network mode lists only what the node allows. Keyboard, reflow at 320
// CSS px in German, axe in both colour schemes, screenshots.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll, waitForAnimations } from "./axe";

const MOCK = "mock=servers&mock-lifecycle=on";
// Offline, so that its egg and its network mode can change. The admin link
// opens the admin sections of the server page.
const SERVER = "/admin/servers/srv_01jd0000000000000000000002?tab=startup";
const STARTUP = `${SERVER}&${MOCK}`;
const NODE = `/admin/nodes/node_01jd0000000000000000000001`;
const CREATE = `/admin/servers/new?${MOCK}`;
const SHOTS = process.env.HALVO_SHOTS_DIR;

/** The egg select of the startup tab and of the create form. */
const eggSelect = (page: Page) => page.getByLabel("Egg", { exact: true });

async function chooseShellEgg(page: Page) {
  await expect(eggSelect(page).locator("option", { hasText: "Paper (shell)" })).toBeAttached();
  await eggSelect(page).selectOption({ label: "Paper (shell)" });
}

async function openCreate(page: Page) {
  await page.goto(CREATE);
  const node = page.getByLabel(/^(Node|Knoten)$/);
  await expect(node.locator("option").nth(1)).toBeAttached();
  await node.selectOption({ index: 1 });
}

const more = (page: Page) => page.locator("details[data-more-settings]");

test.describe("keyboard and flows", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  // Task: TASK-0597 AC-01
  test("free text only for an egg in shell mode, with the preview", async ({ page }) => {
    await page.goto(STARTUP);
    await expect(page.getByLabel("Startup command", { exact: true })).toBeVisible();
    await expect(page.locator("[data-own-command]")).toHaveCount(0);

    await chooseShellEgg(page);
    await expect(page.locator("[data-egg-change]")).toContainText("stay as they are");
    const own = page.getByLabel("A command for this server only");
    await own.focus();
    await page.keyboard.press("Space");
    const line = page.getByLabel("Command line");
    await line.fill("java -jar {{var.SERVER_JARFILE}} --rcon {{var.RCON_PASSWORD}} <b>x</b>");
    const preview = page.locator("[data-command-preview]");
    await expect(preview).toContainText("java -jar ");
    await expect(preview).not.toContainText("{{var.");
    await expect(preview).toContainText("<b>x</b>");
    await expect(preview.locator("b")).toHaveCount(0);

    await line.fill("java -jar {{var.NO_SUCH_THING}}");
    await page.getByRole("button", { name: "Save startup settings" }).click();
    await expect(line).toBeFocused();
    await expect(line).toHaveAttribute("aria-invalid", "true");
    await expect(page.getByText("The egg has no variable “NO_SUCH_THING”.")).toBeVisible();
  });

  // Task: TASK-0597 AC-02
  test("the runtime settings show the node's values and go back in one click", async ({ page }) => {
    await page.goto(STARTUP);
    const form = page.locator("[data-runtime-settings]");
    await expect(form.getByLabel("Restart after a crash")).toHaveValue("node");
    const lock = form.getByLabel("Seconds between two crashes");
    await lock.fill("3601");
    await page.keyboard.press("Enter");
    await expect(lock).toBeFocused();
    await expect(form.getByText(/^Enter a whole number from 0 to 3,600/)).toBeVisible();
    await lock.fill("120");
    await form.getByRole("button", { name: "Save runtime settings" }).click();
    await expect(form.getByRole("status")).toContainText("saved");

    await page.goto(SERVER);
    await expect(lock).toHaveValue("120");
    await form.getByRole("button", { name: "Use the node's crash settings" }).click();
    await expect(lock).toHaveValue("");
    await form.getByRole("button", { name: "Save runtime settings" }).click();
    await expect(form.getByRole("status")).toContainText("saved");
    await expect(form.getByLabel("OOM killer")).toBeDisabled();
  });

  // Task: TASK-0597 AC-02
  test("a server moves to the host network and its node is marked", async ({ page }) => {
    await page.goto(STARTUP);
    const mode = page.getByRole("group", { name: "Network mode" });
    await expect(mode.locator("[data-refused-modes]")).toContainText("Macvlan");
    await mode.getByRole("radio", { name: /^Host/ }).focus();
    await page.keyboard.press("Space");
    await page.getByRole("button", { name: "Save startup settings" }).click();
    await expect(page.getByText(/^Startup saved/)).toBeVisible();

    await page.goto(NODE);
    await expect(page.locator("[data-badge=reduced-isolation]")).toBeVisible();
    const region = page.getByRole("region", { name: "Separation of the servers" });
    await expect(region).toContainText("proxy-net");
    await expect(region).toContainText("reach every other container in it");
  });

  // Task: TASK-0597 AC-02
  test("the defaults of a node save and reach its servers and new ones", async ({ page }) => {
    await page.goto(`${NODE}?tab=settings&${MOCK}`);
    const form = page.locator("[data-node-server-defaults]");
    const lock = form.getByLabel("Seconds between two crashes");
    await lock.fill("4000");
    await page.keyboard.press("Enter");
    await expect(lock).toBeFocused();
    await lock.fill("240");
    await form.getByRole("radio", { name: /^Custom/ }).check();
    await form.getByLabel("Network", { exact: true }).selectOption("lan-ipvlan");
    await form.getByRole("button", { name: "Save server defaults" }).click();
    await expect(form.getByText("The settings were saved.")).toBeVisible();

    await page.goto(SERVER);
    await expect(page.locator("[data-runtime-settings]").getByText(/240/).first()).toBeVisible();
  });

  // Task: TASK-0597 AC-01, AC-02
  test("the create form keeps the settings closed and opens them on an error", async ({ page }) => {
    await openCreate(page);
    await expect(more(page)).not.toHaveAttribute("open", "");
    await more(page).locator("summary").focus();
    await page.keyboard.press("Enter");
    const lock = more(page).getByLabel("Seconds between two crashes");
    await lock.fill("9999");
    await expect(more(page).getByText("A command for this server only")).toHaveCount(0);
    await chooseShellEgg(page);
    await expect(more(page).getByText("A command for this server only")).toBeVisible();
    await more(page).locator("summary").click();
    await expect(lock).toBeHidden();
    await page.getByRole("textbox", { name: "Name", exact: true }).fill("Lobby");
    await page.getByRole("button", { name: "Create server" }).click();
    await expect(lock).toBeVisible();
    await expect(lock).toHaveAttribute("aria-invalid", "true");
  });

  // Task: TASK-0597 AC-02
  test("a node whose operator allows neither offers no host and no custom network", async ({
    page,
  }) => {
    await page.goto(CREATE);
    const node = page.getByLabel("Node", { exact: true });
    await expect(node.locator("option").nth(2)).toBeAttached();
    await node.selectOption({ index: 2 });
    await more(page).locator("summary").click();
    const mode = more(page).getByRole("group", { name: "Network mode" });
    await expect(mode.locator("[data-refused-modes]")).toContainText("--allow-host-network");
    await expect(mode.locator("[data-refused-modes]")).toContainText("--custom-network");
    await expect(mode.getByRole("radio", { name: /^(Host|Custom)/ })).toHaveCount(0);
  });
});

const LONG_LINE =
  "if [ -f server.properties ]; then echo Konfiguration-gefunden; fi; java -Xmx{{server.memory_mib}}M -jar {{var.SERVER_JARFILE}} --rcon {{var.RCON_PASSWORD}} --welt weltkarte-rechenzentrum-frankfurt-nord-sicherungskopie-2026";

const STATES: { name: string; path: string; ready: (page: Page) => Promise<void> }[] = [
  {
    name: "startup-shell",
    path: STARTUP,
    ready: async (page) => {
      await chooseShellEgg(page);
      await page.getByLabel("Ein Befehl nur für diesen Server").check();
      await page.getByLabel("Befehlszeile").fill(LONG_LINE);
      await expect(page.locator("[data-command-preview]")).toContainText("java -Xmx");
      await page.locator("[data-own-command]").scrollIntoViewIfNeeded();
    },
  },
  {
    name: "startup-network-custom",
    path: STARTUP,
    ready: async (page) => {
      const mode = page.getByRole("group", { name: "Netzwerkmodus" });
      await mode.getByRole("radio", { name: /^Eigenes Netzwerk/ }).check();
      await mode.scrollIntoViewIfNeeded();
    },
  },
  {
    name: "runtime-errors",
    path: STARTUP,
    ready: async (page) => {
      const form = page.locator("[data-runtime-settings]");
      await form.getByLabel("Sekunden zwischen zwei Abstürzen").fill("9999");
      await form.getByRole("button", { name: "Laufzeiteinstellungen speichern" }).click();
      await expect(form.getByLabel("Sekunden zwischen zwei Abstürzen")).toBeFocused();
    },
  },
  {
    name: "create-more",
    path: CREATE,
    ready: async (page) => {
      await openCreate(page);
      await chooseShellEgg(page);
      await more(page).locator("summary").click();
      await more(page).getByLabel("Ein Befehl nur für diesen Server").check();
      await more(page).scrollIntoViewIfNeeded();
    },
  },
  {
    name: "node-defaults",
    path: `${NODE}?tab=settings&${MOCK}`,
    ready: async (page) => {
      const form = page.locator("[data-node-server-defaults]");
      await form.getByRole("radio", { name: /^Eigenes Netzwerk/ }).check();
      await form.scrollIntoViewIfNeeded();
    },
  },
  {
    name: "node-overview",
    path: STARTUP,
    ready: async (page) => {
      await page.getByRole("radio", { name: /^Host/ }).check();
      await page.getByRole("button", { name: "Starteinstellungen speichern" }).click();
      await expect(page.getByText(/^Start gespeichert/)).toBeVisible();
      await page.goto(NODE);
      await expect(page.locator("[data-badge=reduced-isolation]")).toBeVisible();
      await page.locator("[data-reduced-isolation]").scrollIntoViewIfNeeded();
    },
  },
];

test.describe("reflow at 320 CSS px in German", () => {
  test.use({ viewport: { width: 320, height: 640 }, locale: "de-DE" });
  for (const state of STATES) {
    // Task: TASK-0597 AC-02
    test(`no horizontal scroll: ${state.name}`, async ({ page }) => {
      await page.goto(state.path);
      await state.ready(page);
      await waitForAnimations(page);
      await expectNoHorizontalScroll(page);
      const cut = await page
        .locator("form, fieldset, details[data-more-settings]")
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
        // Task: TASK-0597 AC-02
        test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
          await page.emulateMedia({ colorScheme });
          await page.goto(state.path);
          await state.ready(page);
          await waitForAnimations(page);
          if (SHOTS !== undefined) {
            await page.screenshot({ path: `${SHOTS}/${state.name}-${width}-${colorScheme}.png` });
          }
          await expectNoAxeViolations(page);
        });
      }
    }
  });
}
