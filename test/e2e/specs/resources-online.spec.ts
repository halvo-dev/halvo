// SPEC-0004 AC-43 (TASK-0036, online suite, `task e2e:eggs`): the default
// Paper and Velocity eggs (TASK-0033, internal/panel/eggs/defaults/, D25:
// embedded files that admins import) against the real internet. Velocity is
// created with BACKEND_ADDRESS = Paper's bridge_address (D12: over the Halvo
// bridge alias, no host port); both reach `running`; Paper's effective
// command line uses the planner's heap (Server.heap_mib). SPEC-0002 AC-41
// stays covered by eggs-online.spec.ts, which runs before this spec.
//

import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  confirmPreview,
  createServer,
  importPreview,
  power,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import {
  heapFlags,
  ONLINE_MEMORY_OVERALLOCATION,
  patchNodeSettings,
  waitForServer,
} from "../harness/resources.ts";
import { REPO_ROOT } from "../harness/run-state.ts";
import { routes, consoleReady } from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const DEFAULT_EGGS_DIR = join(REPO_ROOT, "internal", "panel", "eggs", "defaults");
const PAPER_LIMITS = { memory_mib: 2048, cpu_percent: 200, disk_mib: 3072 };
const VELOCITY_LIMITS = { memory_mib: 1024, cpu_percent: 100, disk_mib: 1024 };
const INSTALL_TIMEOUT = 20 * 60_000;
const START_TIMEOUT = 10 * 60_000;

/** The default egg file whose name matches, e.g. /paper/i; exactly one must match. */
function defaultEgg(name: RegExp): string {
  const files = readdirSync(DEFAULT_EGGS_DIR).filter((f) => f.endsWith(".json") && name.test(f));
  if (files.length !== 1) {
    throw new Error(
      `expected one default egg matching ${name} in ${DEFAULT_EGGS_DIR}, found ${files.length}`,
    );
  }
  return join(DEFAULT_EGGS_DIR, files[0] as string);
}

// AC: SPEC-0004 AC-43
test("AC-43: default Paper and Velocity eggs; Velocity reaches Paper through its bridge address", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(2 * (INSTALL_TIMEOUT + START_TIMEOUT) + 10 * 60_000);
  const admin = await openSession("resources-online", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  const nodeId = state.nodeId ?? "";

  const importDefault = async (name: RegExp) => {
    const file = defaultEgg(name);
    const preview = await importPreview(page, { file });
    expect(preview.format, `${file} is native`).toBe("halvo.egg/v1");
    expect(preview.error_count, `${file} imports without errors`).toBe(0);
    const egg = await confirmPreview(page);
    expect(JSON.parse(readFileSync(file, "utf8")).runtime).toBe("jvm");
    return egg.id;
  };

  const paperEgg = await importDefault(/paper/i);
  const velocityEgg = await importDefault(/velocity/i);

  expect(
    (
      await patchNodeSettings(page, state.panelURL, nodeId, {
        memory_overallocation_percent: ONLINE_MEMORY_OVERALLOCATION,
      })
    ).status,
    "node memory overallocation",
  ).toBe(200);
  const paper = await createServer(admin, state.panelURL, {
    name: "e2e-res-paper",
    node_id: nodeId,
    egg_id: paperEgg,
    limits: PAPER_LIMITS,
    variables: [{ env_name: "MINECRAFT_EULA", value: "true" }],
  });
  expect((await waitForInstallDone(page, paper.id, INSTALL_TIMEOUT)).install.state).toBe(
    "succeeded",
  );
  expect((await power(page, state.panelURL, paper.id, "start")).status).toBe(202);
  await waitForRuntime(page, paper.id, "running", START_TIMEOUT);
  const paperView = await waitForServer(
    page,
    paper.id,
    "effective startup and bridge address",
    (s) => (s.effective_startup?.argv.length ?? 0) > 0 && typeof s.bridge_address === "string",
    60_000,
  );
  const heap = paperView.heap_mib ?? 0;
  expect(heap, "Paper's planner heap").toBeGreaterThan(0);
  for (const flag of heapFlags(heap)) {
    expect(paperView.effective_startup?.argv).toContain(flag);
  }
  const bridge = paperView.bridge_address as string;

  const velocity = await createServer(admin, state.panelURL, {
    name: "e2e-res-velocity",
    node_id: nodeId,
    egg_id: velocityEgg,
    limits: VELOCITY_LIMITS,
    variables: [{ env_name: "BACKEND_ADDRESS", value: bridge }],
  });
  expect((await waitForInstallDone(page, velocity.id, INSTALL_TIMEOUT)).install.state).toBe(
    "succeeded",
  );
  expect((await power(page, state.panelURL, velocity.id, "start")).status).toBe(202);
  await waitForRuntime(page, velocity.id, "running", START_TIMEOUT);
  await page.goto(routes.server(velocity.id));
  await consoleReady(page);
  await expectNoAxeViolations(page, "Velocity server page (running)");
  // Paper keeps running behind the proxy.
  await waitForRuntime(page, paper.id, "running", 30_000);

  for (const id of [velocity.id, paper.id]) {
    expect((await power(page, state.panelURL, id, "stop")).status).toBe(202);
    await waitForRuntime(page, id, "offline", 3 * 60_000);
  }
});
