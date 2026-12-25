// TASK-0455 (SPEC-0015 D36, D37): Nachtwache and "Seit Ihrem letzten Besuch".
// The incident callout with the silent node's terrain and the open outage
// line, the calm note of a node silent for under two minutes, the recovery
// line that survives a reload, and the since-last-visit line under the title
// of the landing page (admin dashboard, subuser server list) in its
// first-visit, quiet, many-events and error variants. Axe in both colour
// schemes at 1440, 390 and 320 px, keyboard, reduced motion.
// Set TASK0455_SHOTS to a folder to also keep the screenshots of each state.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const SHOTS = process.env.TASK0455_SHOTS;

async function shot(page: Page, name: string): Promise<void> {
  if (SHOTS === undefined || SHOTS === "") return;
  await page.screenshot({ path: `${SHOTS}/${name}.png` });
}

function line(page: Page) {
  return page.locator("[data-since-last-visit]");
}

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "incident with terrain and outage line",
    open: async (page) => {
      await page.goto("/admin?mock=node-outage");
      const callout = page.locator("[data-incident=node]");
      await expect(callout).toContainText("Node node-1 has not responded for 14 minutes");
      await expect(callout.locator("[data-outage-line=open]")).toBeAttached();
    },
  },
  {
    name: "calm note, offline since before the panel started",
    open: async (page) => {
      await page.goto("/admin?mock=node-calm");
      await expect(page.locator("[data-incident=calm]")).toContainText(
        "Node node-1 is not reporting right now",
      );
    },
  },
  {
    name: "recovery line from the stored window",
    open: async (page) => {
      await page.goto("/admin?mock=node-recovered");
      await expect(page.locator("[data-incident=recovered]")).toContainText(
        "node-1 is reachable again (14 min outage)",
      );
    },
  },
  {
    name: "since last visit",
    open: async (page) => {
      await page.goto("/admin?mock=visit");
      await expect(line(page)).toContainText("1 crash (Lobby)");
    },
  },
  {
    name: "since last visit, nothing new",
    open: async (page) => {
      await page.goto("/admin?mock=visit-quiet");
      await expect(line(page)).toContainText("Nothing notable has happened since");
    },
  },
  {
    name: "since last visit, many events",
    open: async (page) => {
      await page.goto("/admin?mock=visit-busy");
      await expect(line(page).getByRole("link", { name: /^and \d+ more$/ })).toBeVisible();
    },
  },
  {
    name: "since last visit, subuser server list",
    open: async (page) => {
      await page.goto("/servers?mock=visit-subuser");
      await expect(line(page)).toContainText("Lobby was restarted 2 times");
    },
  },
  {
    name: "since last visit, summary fails",
    open: async (page) => {
      await page.goto("/admin?mock=visit-error");
      await expect(line(page)).toContainText(
        "What happened since your last visit could not be loaded.",
      );
    },
  },
];

for (const width of [1440, 390, 320] as const) {
  test.describe(`at ${width} px`, () => {
    test.use({ viewport: { width, height: width === 1440 ? 900 : 844 } });
    for (const colorScheme of ["light", "dark"] as const) {
      for (const [index, state] of states.entries()) {
        // Task: TASK-0455 AC-01
        // Task: TASK-0455 AC-02
        // Task: TASK-0455 AC-03
        test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
          await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
          await state.open(page);
          await expectNoAxeViolations(page);
          await expectNoHorizontalScroll(page);
          await shot(page, `${index}-${state.name.replace(/[ ,]+/g, "-")}-${colorScheme}-${width}`);
        });
      }
    }
  });
}

// Task: TASK-0455 AC-01
test("the recovery line survives a reload until it is dismissed by keyboard", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto("/admin?mock=node-recovered");
  const recovered = page.locator("[data-incident=recovered]");
  await expect(recovered).toHaveAttribute("role", "status");
  await expect(recovered.locator("[data-outage-line=closed]")).toBeAttached();
  // A reload without the scenario parameter keeps the mock panel's state.
  await page.goto("/admin");
  await expect(recovered).toContainText("node-1 is reachable again (14 min outage)");
  await recovered.getByRole("button", { name: "Dismiss" }).focus();
  await page.keyboard.press("Enter");
  await expect(recovered).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { level: 1, name: "Network overview" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Resource usage" })).toBeVisible();
  await expect(recovered).toHaveCount(0);
});

// Task: TASK-0455 AC-02b
test("a silence without the panel's window alarms only after two minutes of watching", async ({
  page,
}) => {
  await page.clock.install();
  await page.goto("/admin?mock=node-calm");
  await expect(page.locator("[data-incident=calm]")).toBeVisible();
  await expect(page.locator("[data-incident=node]")).toHaveCount(0);
  await page.clock.fastForward(60_000);
  await expect(page.locator("[data-incident=calm]")).toBeVisible();
  await page.clock.fastForward(65_000);
  await expect(page.locator("[data-incident=node]")).toContainText("Node node-1 has not responded");
  await expect(page.locator("[data-incident=recovered]")).toHaveCount(0);
});

// Task: TASK-0455 AC-02
test("coming back to the landing page in the same session marks the visit again", async ({
  page,
}) => {
  let marks = 0;
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      request.url().endsWith("/api/client/account/dashboard-seen")
    ) {
      marks += 1;
    }
  });
  await page.goto("/admin?mock=visit");
  await expect(line(page)).toContainText("1 crash (Lobby)");
  await expect.poll(() => marks).toBe(1);
  const nav = page.locator("nav[data-shell=sidebar]");
  await nav.getByRole("link", { name: "Servers", exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Servers" })).toBeVisible();
  expect(marks).toBe(1);
  await nav.getByRole("link", { name: "Dashboard", exact: true }).click();
  await expect(line(page)).toContainText("1 crash (Lobby)");
  await expect.poll(() => marks).toBe(2);
});

// Task: TASK-0455 AC-03
test("the terrain draws itself once, and not at all under reduced motion", async ({ page }) => {
  await page.goto("/admin?mock=node-outage");
  const ghost = page.locator("[data-incident=node] [data-ring=ghost]").first();
  await expect(ghost).toBeAttached();
  const full = await ghost.evaluate((element) => getComputedStyle(element).transitionDuration);
  expect(Number.parseFloat(full)).toBeGreaterThan(0.1);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.reload();
  const reduced = await page
    .locator("[data-incident=node] [data-ring=ghost]")
    .first()
    .evaluate((element) => getComputedStyle(element).transitionDuration);
  expect(Number.parseFloat(reduced)).toBeLessThan(0.01);
  // The minutes are not a live region.
  await expect(page.locator("[data-incident=node]")).not.toHaveAttribute("aria-live", /.+/);
  await expect(
    page.locator("[data-incident=node] [aria-live], [data-incident=node][role]"),
  ).toHaveCount(0);
});

// Task: TASK-0455 AC-02
test("the landing page marks the visit once and its items are reachable by keyboard", async ({
  page,
}) => {
  let marks = 0;
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      request.url().endsWith("/api/client/account/dashboard-seen")
    ) {
      marks += 1;
    }
  });
  await page.goto("/admin?mock=visit");
  const crash = line(page).getByRole("link", { name: "1 crash (Lobby)" });
  await expect(crash).toBeVisible();
  // Keyboard: the first link of the line is reached and opens the filtered audit log.
  await crash.focus();
  await expect(crash).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(line(page).getByRole("link", { name: "1 new subuser (Creative)" })).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/admin\/activity\?.*event=server%3Acrashed/);
  expect(marks).toBe(1);
  // An admin opening the server list is not on their landing page: no second mark.
  await page.goto("/servers");
  await expect(page.getByText("All game servers you have access to.")).toBeVisible();
  expect(marks).toBe(1);
});

test.describe("in German", () => {
  test.use({ locale: "de-DE" });

  // Task: TASK-0455 AC-03
  test("the line and the calm note speak formal German", async ({ page }) => {
    await page.goto("/servers?mock=visit-subuser");
    await expect(line(page)).toContainText("Lobby wurde 2× neu gestartet");
    await expect(line(page)).toContainText(/^Seit /);
    await shot(page, "visit-subuser-de");
    await page.goto("/admin?mock=node-calm");
    await expect(page.locator("[data-incident=calm]")).toContainText(
      "Das Panel wartet auf seine nächste Meldung",
    );
  });
});
