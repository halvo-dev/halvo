// SPEC-0001 end to end: real panel, real daemon, Docker and PostgreSQL, no
// mocks (TASK-0011 criteria 4–6). The tests run in order in one worker and
// share the node and servers the first test creates.
//
// SPEC-0002 AC-42 (TASK-0020): the flow imports the Halvo-native test-server
// egg (test/eggs/halvo-test-server.egg.json) before it creates the server,
// and the daemon runs as root (harness/daemon.ts). The node it enrolls is
// stored in the run state; the egg suites reuse it.

import type { Locator, Page } from "@playwright/test";
import { daemonProblems, enrollDaemon, startDaemon } from "../harness/daemon.ts";
import { confirmPreview, eggFixture, importPreview } from "../harness/eggs.ts";
import {
  expect,
  expectNoAxeViolations,
  login,
  registerBodySecrets,
  type Session,
  test,
} from "../harness/fixtures.ts";
import { expectBanner, listenOnConsole, serverAllocations } from "../harness/network.ts";
import { secretValue, updateState } from "../harness/run-state.ts";
import {
  consoleInput,
  consoleOutput,
  enrollmentCommand,
  loginForm,
  logOut,
  nodeConnected,
  nodeForm,
  notFound,
  power,
  routes,
  serverForm,
  serverState,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NODE_NAME = "e2e-node";
const SERVER_A = "e2e-server-a";
const SERVER_B = "e2e-server-b";
const LIMITS = { memory_mib: 512, cpu_percent: 100, disk_mib: 1024 };

/** Shared between the serial tests below (serial mode skips the rest after a failure). */
const shared: { nodeId?: string; serverA?: string; eggId?: string } = {};
const NATIVE_EGG_NAME = "Halvo test server";

/** Prove that a control is in the Tab order without focusing it by script. */
async function tabTo(page: Page, target: Locator): Promise<void> {
  await expect(target).toBeVisible();
  for (let tabs = 0; tabs < 100; tabs += 1) {
    if (await target.evaluate((element) => element === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  await expect(target, "control must be reachable with Tab").toBeFocused();
}

async function keyboardFill(page: Page, target: Locator, value: string): Promise<void> {
  await tabTo(page, target);
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(value);
}

async function keyboardChoose(page: Page, select: Locator, label: RegExp): Promise<void> {
  const options = select.locator("option:enabled");
  const labels = await options.allTextContents();
  const index = labels.findIndex((text) => label.test(text));
  expect(index, "matching enabled option").toBeGreaterThanOrEqual(0);
  const value = await options.nth(index).getAttribute("value");
  if (value === null) throw new Error("matching option has no value");
  await tabTo(page, select);
  // Native select type-ahead works across the test hosts; Chromium on
  // macOS does not change the selection for synthesized arrow keys.
  await page.keyboard.type(labels[index]?.trim() ?? "");
  await page.keyboard.press("Tab");
  await expect(select).toHaveValue(value);
}

function fromFlow(key: keyof typeof shared): string {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: the AC-48 flow did not get that far`);
  }
  return value;
}

/**
 * Turns the command the UI shows into argv for the built daemon, with the
 * harness flags appended. No shell is involved; anything that is not a plain
 * `halvod enroll --panel <URL> --token <token>` is rejected.
 */
function enrollArgv(command: string, panelURL: string, stateDir: string): string[] {
  const words = command.trim().split(/\s+/);
  const [binary, subcommand, ...flags] = words;
  if (binary === undefined || !/(^|\/)halvod$/.test(binary) || subcommand !== "enroll") {
    throw new Error("the enrollment command does not start with `halvod enroll`");
  }
  const values = new Map<string, string>();
  for (let i = 0; i < flags.length; i += 2) {
    const flag = flags[i];
    const value = flags[i + 1];
    if (
      flag === undefined ||
      value === undefined ||
      !/^--(panel|token)$/.test(flag) ||
      values.has(flag)
    ) {
      throw new Error("the enrollment command has unexpected arguments");
    }
    if (!/^[A-Za-z0-9_:/.-]+$/.test(value)) {
      throw new Error(`the enrollment command has an unexpected ${flag} value`);
    }
    values.set(flag, value);
  }
  if (values.get("--panel") !== panelURL || !values.has("--token")) {
    throw new Error("the enrollment command does not name this panel and a token");
  }
  return [
    "enroll",
    "--panel",
    panelURL,
    "--token",
    values.get("--token") as string,
    "--state-dir",
    stateDir,
    "--dev",
  ];
}

async function waitForServerReady(session: Session, serverId: string): Promise<void> {
  // "failed" is final: stop there and name the problem type instead of
  // polling out the timeout.
  let last = "";
  await expect
    .poll(
      async () => {
        const res = await session.page.request.get(`/api/client/servers/${serverId}`);
        if (!res.ok()) {
          last = `http ${res.status()}`;
          return last;
        }
        const body = (await res.json()) as {
          provisioning: string;
          provisioning_error_type: string | null;
        };
        last =
          body.provisioning === "failed"
            ? `failed (${body.provisioning_error_type ?? "no error type"})`
            : body.provisioning;
        return body.provisioning;
      },
      { message: `server ${serverId} provisioning`, timeout: 120_000 },
    )
    .toMatch(/^(ready|failed)$/);
  expect(
    last,
    `server ${serverId} provisioning; daemon log:\n${last === "ready" ? "" : daemonProblems(serverId)}`,
  ).toBe("ready");
}

/**
 * The server page shows "running"; when it does not, the failure names what
 * the API and the daemon saw, so a UI that missed the state and a start that
 * never became ready are told apart.
 */
async function expectRunningShown(session: Session, serverId: string): Promise<void> {
  try {
    await expect(serverState(session.page, "running")).toBeVisible({ timeout: 30_000 });
  } catch (err) {
    const res = await session.page.request.get(`/api/client/servers/${serverId}`);
    let api = `http ${res.status()}`;
    if (res.ok()) {
      const b = (await res.json()) as Record<string, unknown>;
      api = JSON.stringify({
        provisioning: b.provisioning,
        install_state: b.install_state,
        runtime_state: b.runtime_state,
        last_command: b.last_command,
      });
    }
    throw new Error(
      `${err instanceof Error ? err.message : String(err)}\nAPI: ${api}\ndaemon log:\n${daemonProblems(serverId)}`,
    );
  }
}

// AC: SPEC-0001 AC-48
// AC: SPEC-0001 AC-47
// AC: SPEC-0002 AC-42
// AC: SPEC-0003 AC-10a
test("AC-48: log in, enroll a node, create, start, use and stop a server, log out", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const admin = await openSession("admin", { access: "privileged" });
  const { page } = admin;

  await test.step("log in", async () => {
    await page.goto(routes.login);
    await expectNoAxeViolations(page, "login");
    const form = loginForm(page);
    await keyboardFill(page, form.identifier, state.admin.username);
    await page.keyboard.press("Tab");
    await expect(form.password).toBeFocused();
    await admin.untraced(async () => {
      await page.keyboard.type(secretValue("admin-password"));
      await page.keyboard.press("Enter");
      await page.waitForURL((url) => url.pathname !== routes.login);
    });
    await admin.captureSessionCookie();
  });

  let command = "";
  await test.step("create a node", async () => {
    await page.goto(routes.nodes);
    await expectNoAxeViolations(page, "nodes");
    const form = nodeForm(page);
    if (await form.open.isVisible()) {
      await tabTo(page, form.open);
      await page.keyboard.press("Enter");
    }
    await keyboardFill(page, form.name, NODE_NAME);
    await keyboardFill(page, form.publicURL, state.daemonURL);
    const created = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" && new URL(r.url()).pathname === "/api/application/nodes",
    );
    await tabTo(page, form.submit);
    await page.keyboard.press("Enter");
    const response = await created;
    expect(response.status(), "node create status").toBe(201);
    const body = (await response.json()) as { node: { id: string } };
    registerBodySecrets(body);
    shared.nodeId = body.node.id;
    updateState((s) => {
      s.nodeId = body.node.id;
    });

    await expect(enrollmentCommand(page)).toBeVisible();
    command = (await enrollmentCommand(page).textContent()) ?? "";
    await admin.screenshot("enrollment-masked");
    await expectNoAxeViolations(page, "nodes with the enrollment command");
  });

  await test.step("run the shown enrollment command and start the daemon as root", async () => {
    await enrollDaemon(state, enrollArgv(command, state.panelURL, state.daemonDirs.state));
    const daemon = startDaemon(state);
    const pid = daemon.child.pid;
    if (pid === undefined) {
      throw new Error("halvod run did not start");
    }
    updateState((s) => {
      s.daemonPid = pid;
    });
    await expect(nodeConnected(page), "node page shows connected").toBeVisible({ timeout: 90_000 });
  });

  await test.step("AC-42: import the native test-server egg", async () => {
    const preview = await importPreview(page, { file: eggFixture("halvo-test-server.egg.json") });
    expect(preview.format).toBe("halvo.egg/v1");
    expect(preview.error_count, "native egg imports without errors").toBe(0);
    const egg = await confirmPreview(page);
    expect(egg.definition.name).toBe(NATIVE_EGG_NAME);
    shared.eggId = egg.id;
  });

  await test.step("create a server from the native test-server egg", async () => {
    await page.goto(routes.newServer);
    await expectNoAxeViolations(page, "create server");
    const form = serverForm(page);
    await keyboardFill(page, form.name, SERVER_A);
    await keyboardChoose(page, form.node, new RegExp(NODE_NAME));
    await expect(page.getByLabel("Host port", { exact: true })).toHaveValue("auto");
    await expectNoAxeViolations(page, "create server with host allocation");
    await keyboardChoose(page, form.egg, new RegExp(`^${NATIVE_EGG_NAME}`, "i"));
    for (const [field, value] of [
      [form.memory, LIMITS.memory_mib],
      [form.cpu, LIMITS.cpu_percent],
      [form.disk, LIMITS.disk_mib],
    ] as const) {
      if ((await field.inputValue()) === "") await keyboardFill(page, field, String(value));
    }
    const created = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" && new URL(r.url()).pathname === "/api/application/servers",
    );
    await tabTo(page, form.submit);
    await page.keyboard.press("Enter");
    const response = await created;
    expect(response.status(), "server create status").toBe(201);
    // D30: the SPA sends egg: egg_id with the imported egg.
    expect(response.request().postDataJSON()).toMatchObject({
      egg: "egg_id",
      egg_id: shared.eggId,
      allocations: { auto: { count: 1 } },
    });
    shared.serverA = ((await response.json()) as { id: string }).id;
  });

  const serverA = fromFlow("serverA");
  await test.step("start the server and see it ready in the console", async () => {
    // Provisioning first: a failed one names its cause from the daemon log
    // instead of leaving the start button disabled until the UI timeout.
    await waitForServerReady(admin, serverA);
    await page.goto(routes.server(serverA));
    await expect(power(page).start).toBeEnabled({ timeout: 120_000 });
    await expectNoAxeViolations(page, "server (offline)");
    await tabTo(page, power(page).start);
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, "Halvo test server ready")).toBeVisible({ timeout: 60_000 });
    await expectRunningShown(admin, serverA);
    await expectNoAxeViolations(page, "server console (running)");
  });

  await test.step("send hello and see the echo", async () => {
    // SPEC-0001 AC-47: focus in the console output. Since TASK-0433 AC-05 the
    // output region itself is the tab stop, not xterm's helper textarea (TASK-0480).
    await tabTo(page, page.getByRole("region", { name: "Console output" }));
    const input = consoleInput(page);
    await tabTo(page, input);
    await page.keyboard.type("hello");
    await page.keyboard.press("Enter");
    await expect(consoleOutput(page, "echo: hello")).toBeVisible({ timeout: 30_000 });
    await expect(input).toBeFocused();
  });

  // TASK-0211 AC-01/AC-03 (audit J-04): the untouched create form must
  // result in a reachable host port, not merely a running container.
  await test.step("the first server answers on its automatically assigned game port", async () => {
    const allocations = await serverAllocations(page, state.panelURL, serverA);
    expect(allocations).toHaveLength(1);
    const primary = allocations[0];
    if (primary === undefined) throw new Error("first server has no host allocation");
    expect(primary.primary).toBe(true);
    expect(primary.port).toBe(25565);
    await listenOnConsole(admin, serverA, 25565);
    await expectBanner(
      state,
      primary.ip === "0.0.0.0" ? "127.0.0.1" : primary.ip,
      primary.port,
      25565,
    );
  });

  await test.step("stop the server", async () => {
    await tabTo(page, power(page).stop);
    await page.keyboard.press("Enter");
    await expect(serverState(page, "offline")).toBeVisible({ timeout: 90_000 });
  });

  await test.step("server list", async () => {
    await page.goto(routes.servers);
    await expect(page.getByText(SERVER_A).first()).toBeVisible();
    await expectNoAxeViolations(page, "server list");
    const server = page.getByRole("link", { name: SERVER_A, exact: true }).first();
    await tabTo(page, server);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/servers/${serverA}$`));
  });

  await test.step("log out; /servers then redirects to /login", async () => {
    await logOut(page);
    await expect(page).toHaveURL(/\/login(\?|$)/);
    await page.goto(routes.servers);
    await expect(page).toHaveURL(/\/login(\?|$)/);
  });
});

// AC: SPEC-0001 AC-49
// AC: SPEC-0002 AC-42
test("AC-49: a normal user gets 404 for the admin's server in the UI and the API", async ({
  run: state,
  openSession,
}) => {
  const serverA = fromFlow("serverA");
  const user = await openSession("user", { access: "nonPrivileged" });
  const { page } = user;
  await login(user, state.user, "user-password");

  await test.step("UI: the admin's server is not found and not listed", async () => {
    await page.goto(routes.server(serverA));
    await expect(notFound(page)).toBeVisible();
    await expectNoAxeViolations(page, "server not found");
    const listed = page.waitForResponse((r) => new URL(r.url()).pathname === "/api/client/servers");
    await page.goto(routes.servers);
    await listed;
    await expect(page.getByText(SERVER_A)).toHaveCount(0);
  });

  await test.step("API: every server operation answers 404 like a non-existent ID", async () => {
    const missing = `srv_${"0".repeat(26)}`;
    const headers = { Origin: state.panelURL };
    for (const id of [serverA, missing]) {
      const calls = [
        page.request.get(`/api/client/servers/${id}`),
        page.request.post(`/api/client/servers/${id}/power`, {
          headers,
          data: { action: "start" },
        }),
        page.request.post(`/api/client/servers/${id}/power`, { headers, data: { action: "stop" } }),
        page.request.post(`/api/client/servers/${id}/console-token`, { headers }),
      ];
      for (const res of await Promise.all(calls)) {
        expect(res.status(), `${res.url()} as the normal user`).toBe(404);
        expect(((await res.json()) as { code?: string }).code).toBe("not_found");
      }
    }
    const list = (await (await page.request.get("/api/client/servers")).json()) as {
      data: Array<{ id: string }>;
    };
    expect(list.data.map((s) => s.id)).not.toContain(serverA);
  });
});

// AC: SPEC-0001 AC-49
// AC: SPEC-0002 AC-42
test("AC-49: a console token of server A does not open the console of server B", async ({
  run: state,
  openSession,
}) => {
  const serverA = fromFlow("serverA");
  const nodeId = fromFlow("nodeId");
  const eggId = fromFlow("eggId");
  const admin = await openSession("admin-console", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");

  const created = await page.request.post("/api/application/servers", {
    headers: { Origin: state.panelURL },
    data: { name: SERVER_B, node_id: nodeId, egg: "egg_id", egg_id: eggId, limits: LIMITS },
  });
  expect(created.status(), "server B create status").toBe(201);
  const serverB = ((await created.json()) as { id: string }).id;
  await waitForServerReady(admin, serverA);
  await waitForServerReady(admin, serverB);
  await page.goto(routes.servers);

  // Runs in the browser, so the socket carries the panel's Origin like the SPA.
  // The tokens never leave the page; the fixture captures them for redaction.
  const result = await page.evaluate(
    async ({ a, b }) => {
      type Outcome = { types: string[]; errorCode: string | null; closeCode: number };
      const issue = async (id: string) => {
        const res = await fetch(`/api/client/servers/${id}/console-token`, { method: "POST" });
        if (!res.ok) {
          throw new Error(`console-token for ${id}: HTTP ${res.status}`);
        }
        return (await res.json()) as { token: string; socket_url: string };
      };
      const open = (url: string, token: string) =>
        new Promise<Outcome>((resolve) => {
          const outcome: Outcome = { types: [], errorCode: null, closeCode: -1 };
          const ws = new WebSocket(url);
          // Guard against a hang; a correct daemon answers well before.
          const guard = setTimeout(() => ws.close(), 15_000);
          ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
          ws.onmessage = (event) => {
            const msg = JSON.parse(String(event.data)) as { type: string; code?: string };
            outcome.types.push(msg.type);
            if (msg.type === "error") {
              outcome.errorCode = msg.code ?? null;
            }
            if (msg.type === "status") {
              ws.close(1000);
            }
          };
          ws.onclose = (event) => {
            clearTimeout(guard);
            outcome.closeCode = event.code;
            resolve(outcome);
          };
        });
      const tokenA = await issue(a);
      const own = await open(tokenA.socket_url, tokenA.token);
      const pathA = `/api/servers/${a}/console`;
      if (!tokenA.socket_url.includes(pathA)) {
        throw new Error("socket_url does not end in the console path of server A");
      }
      const cross = await open(
        tokenA.socket_url.replace(pathA, `/api/servers/${b}/console`),
        tokenA.token,
      );
      return { own, cross };
    },
    { a: serverA, b: serverB },
  );

  // Positive control: the token works for its own server.
  expect(result.own.types).toContain("auth_ok");
  // S-02 / T-D01: the same token on server B is rejected before any data.
  expect(result.cross.types).not.toContain("auth_ok");
  expect(result.cross.types).not.toContain("status");
  expect(result.cross.types).not.toContain("output");
  expect(result.cross.errorCode).toBe("token_invalid");
  expect(result.cross.closeCode).toBe(4401);
});
