// TASK-0309 (density rule 10, docs/design/density-and-layout.md): the long
// alerts of the features are compact Callouts. Each one is a short banner at
// the reference viewport, its help sits behind a closed native disclosure
// that opens with the keyboard, it passes axe in light and dark with the
// disclosure open, and it reflows at 320 px. Only alerts that follow a user
// action or a lost connection are live regions.
import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { allowNodeAddress, pressButton } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SURVIVAL = "/servers/srv_01jd0000000000000000000002";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";

interface CalloutCase {
  name: string;
  open: (page: Page) => Promise<void>;
  selector: string;
  /** The summary text of the disclosure; absent when the callout has none. */
  summary?: string;
  /** Text that only the opened disclosure shows. */
  hidden?: string | RegExp;
  /** Facts of the same incident that stand elsewhere on the page, exactly once. */
  beside?: { selector: string; text: RegExp };
  live: boolean;
}

const cases: CalloutCase[] = [
  {
    name: "node reachability failure",
    open: async (page) => {
      await allowNodeAddress(page, "https://node-1.example.com:8443");
      await page.goto(`${NODE}?mock=parity`);
      await page.locator("[data-node-details] summary").click();
      await page.locator("[data-node-reachability-check]").click();
    },
    selector: "[data-node-reachability=unreachable] [data-slot=callout]",
    summary: "How to fix this",
    hidden: "The node or halvod is not running.",
    live: true,
  },
  {
    name: "deploy rejections",
    open: async (page) => {
      await page.goto("/admin/servers/new?mock=parity");
      await page.getByLabel("Name", { exact: true }).fill("Deployed");
      await page.getByRole("radio", { name: "Automatically on a node with matching tags" }).check();
      await page.getByLabel("Node tags (separated by commas)").fill("gpu");
      await pressButton(page, "Create server");
    },
    selector: "[data-deploy-rejections]",
    live: true,
  },
  {
    name: "egg re-import",
    open: (page) => page.goto("/admin/eggs/egg_01jd0000000000000000000002?mock=parity").then(),
    selector: "[data-egg-reimport]",
    summary: "Why",
    hidden: /could not edit ini, xml and toml config files yet/,
    live: false,
  },
  {
    name: "setup certificate warning",
    open: (page) => page.goto("/setup?mock=setup").then(),
    selector: "[data-warning=self-signed]",
    summary: "Why",
    hidden: /someone may be in between/,
    live: false,
  },
  {
    name: "Compose self-update notice",
    open: (page) => page.goto("/admin/updates?mock=updates-blocked").then(),
    selector: "[data-notice=self-update-disabled_compose]",
    summary: "Show the command",
    hidden: "docker compose pull && docker compose up -d",
    live: false,
  },
  {
    name: "detached console",
    open: (page) => page.goto(`${LOBBY}?mock=parity`).then(),
    selector: "[data-console-detached]",
    summary: "Details",
    hidden: /could not reattach/,
    live: true,
  },
  {
    name: "mail delivery failure",
    open: (page) => page.goto("/admin/settings/mail?mock=updates-blocked").then(),
    selector: "[data-mail-status=failing]",
    summary: "Details",
    hidden: "Last failure",
    live: false,
  },
  {
    name: "node maintenance",
    open: (page) => page.goto(`${LOBBY}?mock=node-maintenance`).then(),
    selector: "[data-banner=node-maintenance]",
    summary: "What is paused",
    hidden: /create, restore, download or delete backups/,
    live: false,
  },
  {
    name: "crash loop",
    open: (page) => page.goto(`${LOBBY}?mock=parity`).then(),
    selector: "[data-crash-loop]",
    summary: "Details",
    hidden: /crashed again shortly after the last crash/,
    beside: { selector: "[data-exit-history]", text: /out of memory .*Exit code 137/ },
    live: false,
  },
  {
    name: "outdated node",
    open: (page) => page.goto(`${SURVIVAL}?mock=parity`).then(),
    selector: "[data-node-outdated]",
    summary: "Details",
    hidden: /runs an older Halvo version/,
    live: false,
  },
  {
    name: "no setup mail",
    open: (page) => page.goto("/admin/users?mock=updates").then(),
    selector: "[role=note]",
    summary: "What you can do",
    hidden: /set a password for them/,
    live: false,
  },
  {
    name: "rolled-back update run",
    open: (page) =>
      page.goto("/admin/updates/runs/upd_01jd0000000000000000000002?mock=updates").then(),
    selector: "[data-outcome=rolled_back]",
    summary: "Details",
    hidden: /Failed step/,
    live: false,
  },
  {
    name: "node remote settings",
    open: (page) => page.goto(`${NODE}?tab=settings&mock=parity`).then(),
    selector: "[data-remote-settings-disabled]",
    summary: "Details",
    hidden: /Security settings are still applied/,
    live: false,
  },
];

/** Opens the case and checks the callout: compact, the right live role. */
async function openCallout(page: Page, c: CalloutCase) {
  await page.setViewportSize({ width: 1280, height: 800 });
  await c.open(page);
  const callout = page.locator(c.selector).first();
  await expect(callout).toBeVisible();
  await expect(callout).toHaveAttribute("data-slot", "callout");
  if (c.live) await expect(callout).toHaveAttribute("role", "alert");
  else await expect(callout).not.toHaveAttribute("role", "alert");
  if (c.beside !== undefined) {
    const facts = page.locator(c.beside.selector);
    await expect(facts).toHaveCount(1);
    await expect(facts).toContainText(c.beside.text);
    await expect(callout).not.toContainText(c.beside.text);
  }
  // A short banner at the reference viewport (before: up to 322 px).
  expect((await callout.boundingBox())?.height ?? 0).toBeLessThan(200);
  return callout;
}

/** Opens the help disclosure with the keyboard; returns false without one. */
async function openDisclosure(page: Page, c: CalloutCase, callout: Locator) {
  if (c.summary === undefined || c.hidden === undefined) return false;
  const hidden = callout.getByText(c.hidden).first();
  await expect(hidden).toBeHidden();
  const summary = callout.locator("summary", { hasText: c.summary });
  await summary.focus();
  await page.keyboard.press("Enter");
  await expect(hidden).toBeVisible();
  return true;
}

// TASK-0333: three full axe scans in one test outgrew the 60 s budget on a
// loaded CI runner (up to 56 s per case). The light flow and the
// dark scan are separate tests now: each keeps at most two scans.
for (const c of cases) {
  // Task: TASK-0309 AC-01
  // Task: TASK-0309 AC-04
  test(`${c.name}: compact callout with a keyboard disclosure`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "light" });
    const callout = await openCallout(page, c);
    if (c.summary !== undefined && c.hidden !== undefined) {
      // Closed first, then open.
      await expectNoAxeViolations(page);
      await openDisclosure(page, c, callout);
    }
    await expectNoAxeViolations(page);
    await page.setViewportSize({ width: 320, height: 720 });
    await expectNoHorizontalScroll(page);
  });

  // Task: TASK-0309 AC-04
  test(`${c.name}: passes axe in dark with the disclosure open`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "dark" });
    const callout = await openCallout(page, c);
    await openDisclosure(page, c, callout);
    await expectNoAxeViolations(page);
  });
}
