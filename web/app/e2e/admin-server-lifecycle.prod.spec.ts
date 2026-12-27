// TASK-0597: the production bundle offers no setting the panel refuses today
// (features/admin-servers/lifecycle-support.ts). It runs the real build, so it
// proves the switch itself and not the mock's setting. TASK-0535 turns the
// switch on and changes these expectations with it.
import { expect, test } from "@playwright/test";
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
  host_network_allowed: true,
  custom_networks: [
    { name: "lan", driver: "ipvlan", subnet: "10.0.0.0/24", gateway: null, ip_range: null },
  ],
});

test.beforeEach(async ({ page }) => {
  const list = (data: unknown[]) => ({ data, next_cursor: null });
  const answers: [string, unknown][] = [
    ["**/api/client/auth/session", makeSession()],
    ["**/api/client/account", makeAccount()],
    ["**/api/client/account/admin-grants", { root: true, grants: [], auth_version: 1 }],
    ["**/api/application/nodes?*", list([NODE])],
    [`**/api/application/nodes/${NODE.id}`, NODE],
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
});

// Task: TASK-0597 AC-01, AC-02
test("the create form offers only what the panel accepts", async ({ page }) => {
  await page.goto("/admin/servers/new");
  await page.getByLabel("Node", { exact: true }).selectOption(NODE.id);
  const more = page.locator("details[data-more-settings]");
  await more.locator("summary").click();
  await expect(more.getByLabel("Description")).toBeVisible();
  await expect(more.getByLabel("Start the server when it is ready")).toBeVisible();
  await expect(
    more.locator("[data-crash-fields], [data-network-mode], [data-own-command]"),
  ).toHaveCount(0);
  await expect(more.getByLabel("Time zone")).toHaveCount(0);
  await expect(more.getByLabel("Start again after the node restarts")).toHaveCount(0);
});

// Task: TASK-0597 AC-01, AC-02
test("the startup tab offers no own command, host or custom network", async ({ page }) => {
  await page.goto(`/admin/servers/${SERVER.id}?tab=startup`);
  await expect(page.getByLabel("Egg", { exact: true })).toBeVisible();
  await expect(page.getByRole("radio", { name: /^Bridge/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Save crash policy" })).toBeVisible();
  await expect(page.getByRole("radio", { name: /^(Host|Custom)/ })).toHaveCount(0);
  await expect(page.locator("[data-own-command], [data-runtime-settings]")).toHaveCount(0);
  await expect(page.getByLabel("Skip install scripts on this server")).toHaveCount(0);
});

// Task: TASK-0597 AC-02
test("the node settings have no server defaults", async ({ page }) => {
  await page.goto(`/admin/nodes/${NODE.id}?tab=settings`);
  await expect(page.getByRole("region", { name: "Container defaults" })).toBeVisible();
  await expect(page.locator("[data-node-server-defaults]")).toHaveCount(0);
});
