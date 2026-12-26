// SPEC-0002 deterministic egg flow (TASK-0020 criteria 1, 4 and 5): real
// panel, root daemon, Docker and PostgreSQL, local test images only, no
// internet, no mocks. Runs after the M1 flow, on the node it enrolled.
//
// AC-40: import the native test-server egg and a PTDL_v2 egg whose install
// script runs in halvo/test-installer → preview → confirm → create a server
// with variable values → install, tail visible to the admin → start → ready
// line → `cat server.properties` shows the patched port → stop. Failure
// path: an install script exiting 3 → install_failed with exit code and
// tail → edit the egg → reinstall → succeeded.
// AC-43: two hidden values per run (one of them a single byte) and an
// egg-import URL with a token are registered as secrets; the daemon's
// redaction is checked in the tail here, every artifact by artifacts.spec.ts.
// AC-39 (E part): axe-core on every SPEC-0002 page the flow visits (D44).

import { randomBytes, randomInt } from "node:crypto";
import {
  adminServer,
  confirmPreview,
  createServer,
  eggFixture,
  importPreview,
  power,
  readEggFixture,
  redactedLine,
  waitForAdminServer,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import { daemonProblems } from "../harness/daemon.ts";
import { readState, registerAnchoredSecret, registerSecret } from "../harness/run-state.ts";
import {
  adminServerPage,
  choose,
  consoleInput,
  consoleOutput,
  eggEditor,
  fillIfEmpty,
  nodeUsernsRemap,
  openNodeDetails,
  power as powerButtons,
  routes,
  serverForm,
  serverState,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const LIMITS = { memory_mib: 512, cpu_percent: 100, disk_mib: 512 };
const PTDL_EGG = "Halvo E2E test egg";
const FAILING_EGG = "Halvo E2E failing test egg";
const SERVER = "e2e-egg-server";
const FAILING_SERVER = "e2e-egg-server-failing";
/** Not the egg's default 25565, so the patched value proves the template. */
const CONTAINER_PORT = 25600;
const GREETING = "Halvo e2e egg server";

// Installs of local images are fast; these bound a hung step, they are not waits.
const INSTALL_TIMEOUT = 5 * 60_000;
const START_TIMEOUT = 2 * 60_000;

const HIDDEN_LONG = "HALVO_E2E_HIDDEN_LONG";
const HIDDEN_ONE = "HALVO_E2E_HIDDEN_ONE";
/** One-byte hidden values come from characters the fixtures never contain (test/eggs/README.md). */
const ONE_BYTE_CHOICES = ["~", "`"];

const shared: { eggId?: string; failingEggId?: string; serverId?: string } = {};

function fromFlow(key: keyof typeof shared): string {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: an earlier step of the egg flow failed`);
  }
  return value;
}

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) {
    throw new Error("no node in the run state: the M1 flow did not enroll one");
  }
  return id;
}

// AC: SPEC-0002 AC-39
// AC: SPEC-0002 AC-40
test("AC-40: import eggs, create a server, install, patch config, start and stop", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(20 * 60_000);
  const hiddenLong = randomBytes(18).toString("base64url");
  const hiddenOne = ONE_BYTE_CHOICES[randomInt(ONE_BYTE_CHOICES.length)] as string;
  registerSecret("hidden-variable", hiddenLong);
  registerAnchoredSecret("hidden-variable-one-byte", hiddenOne, HIDDEN_ONE);

  const admin = await openSession("eggs-admin", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");

  await test.step("AC-39: egg list and node page", async () => {
    await page.goto(routes.eggs);
    await expect(page.getByText("Halvo test server").first(), "M1 flow's native egg").toBeVisible();
    await expectNoAxeViolations(page, "egg list");
    await page.goto(routes.node(nodeId()));
    await openNodeDetails(page);
    await expect(nodeUsernsRemap(page), "node page shows userns_remap (D29)").toBeVisible();
    await expectNoAxeViolations(page, "node page");
  });

  await test.step("import the native test-server egg again: same definition, a new egg", async () => {
    // halvo.egg/v1 has no source UUID, so a second import is a new egg (D6).
    const preview = await importPreview(page, { file: eggFixture("halvo-test-server.egg.json") });
    expect(preview.format).toBe("halvo.egg/v1");
    expect(preview.error_count).toBe(0);
    await expect(page.getByText("halvo/test-server:m1").first()).toBeVisible();
    await expect(page.getByText("/halvo-test-server").first()).toBeVisible();
    await confirmPreview(page);
  });

  await test.step("import the PTDL_v2 egg: the preview shows images, argv, script, variables", async () => {
    const preview = await importPreview(page, { file: eggFixture("test-ptdl-v2.json") });
    expect(preview.format).toBe("PTDL_v2");
    expect(preview.error_count, "PTDL_v2 test egg imports without errors").toBe(0);
    const def = preview.definition;
    expect(def?.images.map((i) => i.ref)).toEqual(["halvo/test-server:m1"]);
    expect(def?.startup[0]?.argv).toEqual(["/halvo-test-server"]);
    expect(def?.install?.image).toBe("halvo/test-installer:m2");
    expect(def?.variables.map((v) => [v.env_name, v.user_access])).toEqual([
      ["HALVO_TEST_GREETING", "write"],
      [HIDDEN_LONG, "hidden"],
      [HIDDEN_ONE, "hidden"],
    ]);
    // T-L04: everything that will run is visible before saving.
    for (const text of [
      "halvo/test-server:m1",
      "/halvo-test-server",
      "halvo/test-installer:m2",
      'echo "halvo e2e install done"',
      "HALVO_TEST_GREETING",
      HIDDEN_LONG,
      HIDDEN_ONE,
      "server.properties",
    ]) {
      await expect(
        page.getByText(text, { exact: false }).first(),
        `preview shows ${text}`,
      ).toBeVisible();
    }
    await expectNoAxeViolations(page, "import preview");
    const egg = await confirmPreview(page);
    expect(egg.definition.name).toBe(PTDL_EGG);
    shared.eggId = egg.id;
  });

  await test.step("AC-43: a URL import with a token is refused for a loopback target", async () => {
    // D27: https only, public addresses only; the token must not reach any log.
    const token = randomBytes(24).toString("base64url");
    registerSecret("url-import-token", token);
    const res = await page.request.post("/api/application/egg-imports", {
      headers: { Origin: state.panelURL },
      data: {
        source_kind: "url",
        content: null,
        url: `https://127.0.0.1:9/eggs/test-ptdl-v2.json?token=${token}`,
      },
    });
    expect(res.status()).toBe(502);
    expect(((await res.json()) as { code?: string }).code).toBe("egg_fetch_failed");
  });

  const eggId = fromFlow("eggId");
  await test.step("create a server with variable values through the UI", async () => {
    await page.goto(routes.newServer);
    const form = serverForm(page);
    await form.name.fill(SERVER);
    await choose(form.node, /e2e-node/);
    await choose(form.egg, new RegExp(`^${PTDL_EGG}$`, "i"));
    await fillIfEmpty(form.memory, String(LIMITS.memory_mib));
    await fillIfEmpty(form.cpu, String(LIMITS.cpu_percent));
    await form.disk.fill(String(LIMITS.disk_mib));
    await form.containerPort.fill(String(CONTAINER_PORT));
    await form.variable("Greeting").fill(GREETING);
    await expectNoAxeViolations(page, "server creation (egg)");
    // Hidden values are typed outside the trace (fill parameters are recorded).
    await admin.untraced(async () => {
      await form.variable("Hidden long value").fill(hiddenLong);
      await form.variable("Hidden one-byte value").fill(hiddenOne);
    });
    const created = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" && new URL(r.url()).pathname === "/api/application/servers",
    );
    await form.submit.click();
    const response = await created;
    expect(response.status(), "server create status").toBe(201);
    expect(response.request().postDataJSON()).toMatchObject({
      egg: "egg_id",
      egg_id: eggId,
      container_port: CONTAINER_PORT,
    });
    const body = (await response.json()) as { id: string; install_state?: string };
    expect(["pending", "running"]).toContain(body.install_state);
    shared.serverId = body.id;
  });

  const serverId = fromFlow("serverId");
  await test.step("the install succeeds and the admin sees the redacted tail", async () => {
    const done = await waitForInstallDone(page, serverId, INSTALL_TIMEOUT);
    expect(done.server.provisioning, "provisioning").toBe("ready");
    expect(done.install.state, `install (${done.install.error_type ?? "no error"})`).toBe(
      "succeeded",
    );
    expect(done.install.exit_code).toBe(0);
    const tail = done.install.log_tail;
    expect(tail.join("\n")).toContain("halvo e2e install done");
    // D41: both hidden values are redacted in the tail, the one-byte value too.
    expect(redactedLine(tail, "long"), "long value redacted").toBe(true);
    expect(redactedLine(tail, "one"), "one-byte value redacted").toBe(true);
    expect(tail.join("\n")).not.toContain(hiddenLong);
    // The admin view still holds the values (only AdminServer may, D41).
    expect(done.variables.find((v) => v.env_name === HIDDEN_LONG)?.value).toBe(hiddenLong);

    await page.goto(routes.adminServer(serverId));
    const ui = adminServerPage(page);
    await expect(ui.installState("succeeded")).toBeVisible();
    await expect(ui.logLine("halvo e2e install done")).toBeVisible();
    await expectNoAxeViolations(page, "admin server (install succeeded)");
  });

  await test.step("the client view carries no variable value (AC-21)", async () => {
    const res = await page.request.get(`/api/client/servers/${serverId}`);
    const text = await res.text();
    expect(text).not.toContain(hiddenLong);
    expect(text).not.toContain(GREETING);
    expect((JSON.parse(text) as { install_state?: string }).install_state).toBe("succeeded");
  });

  await test.step("start: the ready line carries the variable value", async () => {
    await page.goto(routes.server(serverId));
    await expect(powerButtons(page).start).toBeEnabled({ timeout: 60_000 });
    await powerButtons(page).start.click();
    await expect(consoleOutput(page, `${GREETING} ready`)).toBeVisible({ timeout: START_TIMEOUT });
    await expect(serverState(page, "running")).toBeVisible({ timeout: 30_000 });
  });

  await test.step("cat server.properties shows the patched port; the installed file is readable", async () => {
    const input = consoleInput(page);
    await input.focus();
    await page.keyboard.type("cat server.properties");
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, `server-port=${CONTAINER_PORT}`)).toBeVisible({
      timeout: 30_000,
    });
    // Written by the installer as root, handed over by the fixup (D12).
    await input.focus();
    await page.keyboard.type("cat halvo-e2e-install.txt");
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, "installed by the e2e installer")).toBeVisible({
      timeout: 30_000,
    });
  });

  await test.step("stop", async () => {
    await powerButtons(page).stop.click();
    await expect(serverState(page, "offline")).toBeVisible({ timeout: 90_000 });
    await waitForRuntime(page, serverId, "offline", 30_000);
  });
});

// AC: SPEC-0002 AC-40
test("AC-40: a failing install, edit the egg, reinstall", async ({ run: state, openSession }) => {
  test.setTimeout(20 * 60_000);
  const admin = await openSession("eggs-admin-failure", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");

  await test.step("import the failing variant by paste", async () => {
    const preview = await importPreview(page, {
      paste: readEggFixture("test-ptdl-v2-failing.json"),
    });
    expect(preview.error_count).toBe(0);
    const egg = await confirmPreview(page);
    expect(egg.definition.name).toBe(FAILING_EGG);
    shared.failingEggId = egg.id;
  });

  const eggId = fromFlow("failingEggId");
  const { id: serverId } = await createServer(admin, state.panelURL, {
    name: FAILING_SERVER,
    node_id: nodeId(),
    egg_id: eggId,
    limits: LIMITS,
    variables: [{ env_name: "HALVO_TEST_GREETING", value: GREETING }],
  });

  await test.step("exit 3 → install_failed with exit code and tail", async () => {
    const done = await waitForInstallDone(page, serverId, INSTALL_TIMEOUT);
    expect(done.server.provisioning).toBe("ready");
    expect(done.install.state).toBe("failed");
    expect(done.install.error_type ?? "").toMatch(/install_failed$/);
    expect(done.install.exit_code).toBe(3);
    expect(done.install.log_tail.join("\n")).toContain("halvo e2e install failing on purpose");

    await page.goto(routes.adminServer(serverId));
    const ui = adminServerPage(page);
    await expect(ui.installState("failed")).toBeVisible();
    await expect(ui.exitCode(3)).toBeVisible();
    await expect(ui.logLine("halvo e2e install failing on purpose")).toBeVisible();
    await expectNoAxeViolations(page, "admin server (install failed)");
  });

  await test.step("start after a failed install → server_not_ready", async () => {
    expect(await power(page, state.panelURL, serverId, "start")).toEqual({
      status: 409,
      code: "server_not_ready",
    });
  });

  await test.step("edit the egg: the script now succeeds", async () => {
    // TASK-0313: the install script is on the editor's "Install" tab.
    await page.goto(routes.egg(eggId, "install"));
    const editor = eggEditor(page);
    const script = editor.installScript;
    await expect(script).toBeVisible();
    const current = await script.inputValue();
    expect(current).toContain("exit 3");
    await script.fill(current.replace("exit 3", 'echo "halvo e2e install fixed"\nexit 0'));
    await expectNoAxeViolations(page, "egg editor");
    const saved = page.waitForResponse(
      (r) =>
        r.request().method() === "PUT" &&
        new URL(r.url()).pathname === `/api/application/eggs/${eggId}`,
    );
    await editor.save.click();
    expect((await saved).status(), "egg update").toBe(200);
  });

  await test.step("reinstall → succeeded", async () => {
    const failedAttempt = (await adminServer(page, serverId)).install.attempt_command_id;
    expect(failedAttempt, "the failed attempt").not.toBeNull();
    await page.goto(routes.adminServer(serverId));
    const ui = adminServerPage(page);
    // TASK-0435 merged the user and admin server pages: the settings tab uses
    // the owner's reinstall (/api/client) when the viewer may reinstall as the
    // owner and the admin reinstall (/api/application) otherwise. The e2e
    // admin owns this server, so the client path is the expected one.
    const queued = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" &&
        new URL(r.url()).pathname === `/api/client/servers/${serverId}/reinstall`,
    );
    await ui.reinstall.click();
    // The SPA always asks for confirmation (features/eggs/admin-server-page.tsx).
    await ui.confirmReinstall.click();
    const response = await queued;
    expect(response.status(), "reinstall queued").toBe(202);
    const { command_id: attempt } = (await response.json()) as { command_id: string };
    expect(attempt).not.toBe(failedAttempt);
    // D43: only the result of the new attempt counts.
    const done = await waitForAdminServer(
      page,
      serverId,
      "reinstall finished",
      (s) =>
        s.install.attempt_command_id === attempt &&
        ["succeeded", "failed"].includes(s.install.state),
      INSTALL_TIMEOUT,
    );
    expect(
      done.install.state,
      `reinstall (${done.install.error_type ?? "no error"}); daemon log:\n${
        done.install.state === "succeeded" ? "" : daemonProblems(serverId, attempt)
      }`,
    ).toBe("succeeded");
    expect(done.install.log_tail.join("\n")).toContain("halvo e2e install fixed");
    await page.reload();
    await expect(ui.installState("succeeded")).toBeVisible();
  });

  await test.step("the reinstalled server starts and stops", async () => {
    expect((await power(page, state.panelURL, serverId, "start")).status).toBe(202);
    await waitForRuntime(page, serverId, "running", START_TIMEOUT);
    expect((await power(page, state.panelURL, serverId, "stop")).status).toBe(202);
    await waitForRuntime(page, serverId, "offline", 90_000);
  });
});
