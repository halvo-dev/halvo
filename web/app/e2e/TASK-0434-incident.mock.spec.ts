// TASK-0434 (design critique 2026-12-05, P1-4): one answer when a node does
// not respond. The incident callout on the server page (an owner without node
// access, and an admin) and on /admin, its recovery line, the dashboard order,
// the faster error state, axe in both colour schemes at 1440 and 390 px.
// Set TASK0434_SHOTS to a folder to also keep the screenshots of each state.
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const SHOTS = process.env.TASK0434_SHOTS;

async function shot(page: Page, name: string): Promise<void> {
  if (SHOTS === undefined || SHOTS === "") return;
  await page.screenshot({ path: `${SHOTS}/${name}.png` });
}

function incident(page: Page) {
  return page.locator("[data-incident=node], [data-incident=several]");
}

const states: { name: string; open: (page: Page) => Promise<void> }[] = [
  {
    name: "server page, owner without node access",
    open: async (page) => {
      // TASK-0455 review B1: an owner cannot read the node's stored window,
      // so the page confirms the silence by two minutes of its own watch.
      await page.clock.install();
      await page.goto(`${SERVER}?mock=owner-offline`);
      await expect(page.locator("[data-incident=calm]")).toBeVisible();
      await page.clock.fastForward(125_000);
      await expect(incident(page)).toContainText("Please let the operator of this panel know.");
    },
  },
  {
    name: "server page, admin",
    open: async (page) => {
      await page.goto(`${SERVER}?mock=node-outage`);
      await expect(incident(page)).toContainText("Node node-1 has not responded for 14 minutes");
    },
  },
  {
    name: "dashboard, one node",
    open: async (page) => {
      await page.goto("/admin?mock=node-outage");
      await expect(incident(page).getByRole("list", { name: "Affected servers" })).toBeVisible();
    },
  },
  {
    name: "dashboard, two nodes",
    open: async (page) => {
      await page.goto("/admin?mock=node-outage-several");
      await expect(incident(page)).toContainText("2 nodes are not responding");
    },
  },
];

for (const width of [1440, 390] as const) {
  test.describe(`at ${width} px`, () => {
    test.use({ viewport: { width, height: width === 390 ? 844 : 900 } });
    for (const colorScheme of ["light", "dark"] as const) {
      for (const [index, state] of states.entries()) {
        // Task: TASK-0434 AC-01
        test(`axe: ${state.name} (${colorScheme})`, async ({ page }) => {
          await page.emulateMedia({ colorScheme });
          await state.open(page);
          await expectNoAxeViolations(page);
          await expectNoHorizontalScroll(page);
          await shot(page, `${index}-${state.name.replace(/[ ,]+/g, "-")}-${colorScheme}-${width}`);
        });
      }
    }
  });
}

test.describe("server page at 1280×800", () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  // Task: TASK-0434 AC-01
  test("the callout sits above the tabs and keeps the console on the first screen", async ({
    page,
  }) => {
    await page.goto(`${SERVER}?mock=node-outage`);
    const callout = incident(page);
    await expect(callout).toBeVisible();
    const tabs = page.getByRole("navigation", { name: "Server sections" });
    const calloutBox = await callout.boundingBox();
    const tabsBox = await tabs.boundingBox();
    expect((calloutBox?.y ?? 0) + (calloutBox?.height ?? 0)).toBeLessThanOrEqual(tabsBox?.y ?? 0);
    // The steps wait behind a closed disclosure; "Open node" leads to the node.
    await expect(callout.locator("details")).not.toHaveAttribute("open", "");
    await expect(callout.getByRole("link", { name: "Open node node-1" })).toHaveAttribute(
      "href",
      "/admin/nodes/node_01jd0000000000000000000001",
    );
    // The console's command row (its "Send" button) is on the first screen.
    const input = page.getByRole("button", { name: "Send" });
    await expect(input).toBeVisible();
    const inputBox = await input.boundingBox();
    expect((inputBox?.y ?? 0) + (inputBox?.height ?? 0)).toBeLessThanOrEqual(800);
    await shot(page, "server-1280x800");
  });
});

// Task: TASK-0434 AC-02
test("the callout turns into one recovery line when the node answers again", async ({ page }) => {
  // The node answers on the third read; the page rereads every 10 s.
  test.setTimeout(60_000);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto(`${SERVER}?mock=node-recovers`);
  await expect(incident(page)).toBeVisible();
  const line = page.locator("[data-incident=recovered]");
  await expect(line).toHaveText(/node-1 is reachable again \(\d+ min outage\)/, {
    timeout: 30_000,
  });
  await expect(line).toHaveAttribute("role", "status");
  await expect(incident(page)).toHaveCount(0);
  // Reduced motion: no fade (the app's global rule leaves at most 0.01 ms).
  const duration = await line.evaluate((element) => getComputedStyle(element).transitionDuration);
  expect(Number.parseFloat(duration)).toBeLessThan(0.01);
  await expectNoAxeViolations(page);
  await shot(page, "server-recovered");
  const dismiss = line.getByRole("button", { name: "Dismiss" });
  await dismiss.focus();
  await page.keyboard.press("Enter");
  await expect(line).toHaveCount(0);
});

test.describe("dashboard", () => {
  // Task: TASK-0434 AC-03
  // Task: TASK-0434 AC-04
  for (const width of [1440, 390] as const) {
    test(`incident before the second-factor nudge; usage, servers, activity, health, users (${width} px)`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
      await page.goto("/admin?mock=node-outage");
      await expect(incident(page)).toBeVisible();
      await expect(page.locator("[data-activity-event]").first()).toBeVisible();
      const order = [
        incident(page),
        page.locator("[data-hint=admins-without-mfa]"),
        page.getByRole("region", { name: "Resource usage" }),
        page.getByRole("region", { name: "Servers", exact: true }),
        page.getByRole("region", { name: "Recent activity" }),
        page.getByRole("region", { name: "Health" }),
        page.getByRole("region", { name: "Users" }),
        page.locator("[data-widget=version]"),
      ];
      const tops: number[] = [];
      for (const locator of order) {
        const box = await locator.boundingBox();
        expect(box).not.toBeNull();
        tops.push(box?.y ?? 0);
      }
      // Alpenglow: stacked on a phone in exactly this order; wide screens put
      // the activity beside the usage and health beside users, so those pairs
      // share a row there.
      const [callout, nudge, usage, servers, activity, health, users, version] = tops;
      const flows =
        width === 390
          ? [tops]
          : [
              [callout, nudge, usage, servers, health, version],
              [nudge, activity, servers, users, version],
            ];
      for (const list of flows) {
        for (let index = 1; index < list.length; index += 1) {
          expect(list[index] ?? 0).toBeGreaterThan(list[index - 1] ?? 0);
        }
      }
      // The version and help links are the page's last line.
      await expect(page.locator("footer [data-widget=version]")).toBeVisible();
      await shot(page, `dashboard-order-${width}`);
    });
  }
});

// Task: TASK-0434 AC-05
// The error deadline: the list's retries (500 ms, 1 s) end in its error.
test("a failing list shows its error within 3.5 s", async ({ page }) => {
  await page.goto("/servers?mock=error");
  // From the list's first request (its skeleton), so the app's cold start
  // does not count against the retry budget.
  await expect(page.locator("main [aria-busy=true]").first()).toBeVisible();
  const started = Date.now();
  await expect(page.locator("[data-load-error]")).toBeVisible({ timeout: 3_500 });
  expect(Date.now() - started).toBeLessThanOrEqual(3_500);
});

// Task: TASK-0432 AC-01
// The server list says it retries after its first failed request, before
// the error shows (RetryingNote, as QueryFrame).
test("the server list says it retries before the error shows", async ({ page }) => {
  await page.goto("/servers?mock=error");
  const retrying = page.locator("[data-load-retrying]");
  await expect(retrying).toBeVisible();
  await expect(retrying).toHaveAttribute("role", "status");
  await expect(page.locator("[data-load-error]")).toBeVisible({ timeout: 3_500 });
  await expect(retrying).toHaveCount(0);
});

test.describe("German at 390 px", () => {
  test.use({ viewport: { width: 390, height: 844 }, locale: "de-DE" });

  // Task: TASK-0434 AC-01
  test("the owner's callout in Sie and the admin's with Knoten öffnen", async ({ page }) => {
    // TASK-0455 review B1: the owner's page confirms the silence itself.
    await page.clock.install();
    await page.goto(`${SERVER}?mock=owner-offline`);
    await expect(page.locator("[data-incident=calm]")).toBeVisible();
    await page.clock.fastForward(125_000);
    await expect(incident(page)).toContainText(
      "Bitte informieren Sie den Betreiber dieses Panels.",
    );
    await expectNoHorizontalScroll(page);
    await page.goto("/admin?mock=node-outage");
    await expect(incident(page)).toContainText("Knoten node-1 antwortet seit 14 Minuten nicht");
    await expect(incident(page).getByRole("link", { name: "Knoten öffnen: node-1" })).toBeVisible();
    await expectNoHorizontalScroll(page);
    await shot(page, "dashboard-de-390");
  });
});
