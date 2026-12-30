// TASK-0708: the production bundle shows every setting of a server and of a node
// that the panel accepts, and the sign-in providers it knows. It runs the real
// build against fixed answers, so nothing of the mock panel can switch a field
// on. A node before NodeLink v1.13 is the state of every installation until its
// node is updated.
import { expect, type Page, test } from "@playwright/test";
import {
  makeAccount,
  makeAdminServer,
  makeEggRecord,
  makePaperDefinition,
  makeResourceNode,
  makeResourceServer,
  makeSession,
} from "../src/mocks/fixtures";

const SERVER = makeResourceServer({ runtime_state: "offline" });
const EGG = makeEggRecord({
  definition: {
    ...makePaperDefinition(),
    startup_mode: "shell",
    startup: [{ label: "Default", argv: ["java -jar {{var.SERVER_JARFILE}}"] }],
  },
});
const NODE = makeResourceNode({
  settings: {
    disk_overallocation_percent: 0,
    memory_overallocation_percent: 0,
    reserved_shared_cores: 1,
    memory_reserve_mib: 1024,
  },
  last_seen_at: "2026-12-28T08:00:00Z",
  host_network_allowed: true,
  data_mount_targets_allowed: true,
  custom_networks: [
    { name: "lan", driver: "ipvlan", subnet: "10.0.0.0/24", gateway: null, ip_range: null },
  ],
});
/** The same node with a daemon before v1.13: it reports none of the three. */
const OLD_NODE = {
  ...NODE,
  host_network_allowed: null,
  data_mount_targets_allowed: null,
  custom_networks: null,
};

async function answerWith(page: Page, node: typeof NODE | typeof OLD_NODE) {
  const list = (data: unknown[]) => ({ data, next_cursor: null });
  const answers: [string, unknown][] = [
    ["**/api/client/auth/session", makeSession()],
    ["**/api/client/account", makeAccount()],
    ["**/api/client/account/admin-grants", { root: true, grants: [], auth_version: 1 }],
    ["**/api/application/nodes?*", list([node])],
    [`**/api/application/nodes/${node.id}`, node],
    ["**/api/application/eggs?*", list([EGG])],
    [`**/api/application/eggs/${EGG.id}`, EGG],
    [`**/api/client/servers/${SERVER.id}`, SERVER],
    [
      `**/api/application/servers/${SERVER.id}`,
      makeAdminServer({ server: { ...SERVER, egg_id: EGG.id } }),
    ],
  ];
  await page.route("**/api/**", (route) =>
    route.fulfill({ status: 404, json: { code: "not_found" } }),
  );
  for (const [path, json] of answers) await page.route(path, (route) => route.fulfill({ json }));
}

// Task: TASK-0708 AC-01
test("the create form shows every setting the panel accepts", async ({ page }) => {
  await answerWith(page, NODE);
  await page.goto("/admin/servers/new");
  await page.getByLabel("Node", { exact: true }).selectOption(NODE.id);
  await page.getByLabel("Egg", { exact: true }).selectOption(EGG.id);
  const more = page.locator("details[data-more-settings]");
  await more.locator("summary").click();
  await expect(more.getByLabel("Restart after a crash")).toBeVisible();
  await expect(more.getByLabel("Seconds between two crashes")).toBeEditable();
  await expect(more.getByRole("radio", { name: /^Host/ })).toBeVisible();
  await expect(more.getByRole("radio", { name: /^Custom/ })).toBeVisible();
  await expect(more.getByLabel("A command for this server only")).toBeVisible();
  await expect(more.getByRole("combobox", { name: "Time zone" })).toBeVisible();
  await expect(more.getByLabel("Start again after the node restarts")).toBeEnabled();
  await expect(more.locator("[data-node-gap]")).toHaveCount(0);
});

// Task: TASK-0708 AC-01
test("the startup tab shows the own command, the networks and the runtime settings", async ({
  page,
}) => {
  await answerWith(page, NODE);
  await page.goto(`/admin/servers/${SERVER.id}?tab=startup`);
  await expect(page.getByLabel("A command for this server only")).toBeVisible();
  await expect(page.getByLabel("Skip install scripts on this server")).toBeVisible();
  await expect(page.getByRole("radio", { name: /^Host/ })).toBeVisible();
  await expect(page.getByRole("radio", { name: /^Custom/ })).toBeVisible();
  const runtime = page.locator("[data-runtime-settings]");
  await expect(runtime.getByLabel("Seconds between two crashes")).toBeEditable();
  await expect(runtime.locator("[data-node-gap]")).toHaveCount(0);
});

// Task: TASK-0708 AC-01, AC-04
test("the node settings show the server defaults and the backup downloads", async ({ page }) => {
  await answerWith(page, NODE);
  await page.goto(`/admin/nodes/${NODE.id}?tab=settings`);
  const defaults = page.locator("[data-node-server-defaults]");
  await expect(defaults.getByLabel("Seconds between two crashes")).toBeEditable();
  const downloads = page.locator("[data-node-backup-downloads]");
  await expect(downloads.getByLabel("Space for prepared archives (GiB)")).toBeEditable();
  await expect(downloads.getByLabel("Prepare the archive and its SHA-256")).toBeEnabled();
});

// Task: TASK-0708 AC-02
test("a node with an older daemon shows the same fields and says what helps", async ({ page }) => {
  await answerWith(page, OLD_NODE);
  await page.goto(`/admin/nodes/${NODE.id}?tab=settings`);
  const defaults = page.locator("[data-node-server-defaults]");
  await expect(defaults.getByLabel("Seconds between two crashes")).not.toBeEditable();
  await expect(defaults.getByLabel("Seconds between two crashes")).toHaveAccessibleDescription(
    /too old for this setting\. Update the node to use it\./,
  );
  await expect(page.locator("[data-node-backup-downloads] [data-node-gap]")).toHaveCount(2);

  await page.goto(`/admin/servers/${SERVER.id}?tab=startup`);
  const runtime = page.locator("[data-runtime-settings]");
  await expect(runtime.locator("[data-node-gap]").first()).toContainText("Update the node");
  await expect(runtime.getByLabel("Restart after a crash")).toBeEnabled();
});

// Task: TASK-0708 AC-03
test("Facebook, X and Bitbucket can be added", async ({ page }) => {
  await answerWith(page, NODE);
  await page.goto("/admin/identity-providers/new");
  const kind = page.getByLabel("Kind");
  for (const value of ["facebook", "x", "bitbucket"]) {
    await expect(kind.locator(`option[value=${value}]`)).toBeAttached();
  }
});
