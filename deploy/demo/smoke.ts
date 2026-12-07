// TASK-0208 AC-01..AC-03: opt-in, real Paper smoke on a fresh disposable demo.
// No traces, screenshots, passwords or cookies are persisted.
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import { eggImport, loginForm, power, routes, serverForm } from "../../test/e2e/harness/ui.ts";
import { StopWaiting, waitFor } from "../../test/e2e/harness/wait.ts";
import { command, halvo, PANEL, PROJECT, REPO, RUN } from "./demo.ts";
import { minecraftStatus } from "./minecraft.ts";

const { chromium, expect } = createRequire(join(REPO, "test/e2e/package.json"))(
  "@playwright/test",
) as typeof import("../../test/e2e/node_modules/@playwright/test/index.js");
const state = JSON.parse(readFileSync(join(RUN, "state.json"), "utf8")) as { nodeId: string };
const idFile = join(RUN, "smoke-server.json");
let stage = "initialization";
async function verify() {
  const saved = JSON.parse(readFileSync(idFile, "utf8")) as { id: string; marker: string };
  assert.match(saved.id, /^srv_[a-z0-9]+$/);
  const nodes = await command("docker", [
    "ps",
    "-q",
    "--filter",
    `label=halvo.demo=${PROJECT}`,
    "--filter",
    "label=com.docker.compose.service=node",
  ]);
  await command("docker", [
    "exec",
    nodes,
    "sh",
    "-c",
    'test -d "$1"',
    "sh",
    `/srv/halvo-demo/servers/${saved.id}`,
  ]);
  const pg = await command("docker", [
    "ps",
    "-q",
    "--filter",
    `label=halvo.demo=${PROJECT}`,
    "--filter",
    "label=com.docker.compose.service=postgres",
  ]);
  const row = await command("docker", [
    "exec",
    pg,
    "psql",
    "-U",
    "halvo",
    "-At",
    "-c",
    `SELECT id FROM servers.servers WHERE id = '${saved.id}'`,
  ]);
  assert.equal(row, saved.id);
  await halvo(["server", "power", "--node", state.nodeId, "--action", "start", saved.id]);
  await waitFor("the retained Paper world over TCP", () => minecraftStatus(28565), {
    timeoutMs: 10 * 60_000,
    intervalMs: 1000,
  });
  const retained = await command("docker", [
    "exec",
    nodes,
    "cat",
    `/srv/halvo-demo/servers/${saved.id}/data/.halvo-demo-smoke`,
  ]);
  assert.equal(retained, saved.marker);
  console.log(
    `Persistence verified: ${saved.id} remains in PostgreSQL; its exact data marker survived and Paper answers over TCP.`,
  );
}
async function create() {
  if (process.env.HALVO_DEMO_SMOKE !== "1")
    throw new Error(
      "set HALVO_DEMO_SMOKE=1 only on a fresh disposable demo; this accepts the Minecraft EULA",
    );
  const codeOutput = await command(process.execPath, [
    "deploy/demo/demo.ts",
    "code",
    "--regenerate",
  ]);
  const code = /Setup code: ([A-Z2-7-]+)/.exec(codeOutput)?.[1];
  assert.ok(code, "setup code returned");
  // Trust is scoped to this disposable browser, never the Mac's keychain.
  const browser = await chromium.launch();
  const context = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: PANEL });
  const page = await context.newPage();
  const api = context.request;
  const headers = { Origin: PANEL };
  async function write(
    method: "post" | "put" | "patch",
    path: string,
    data: unknown,
    status = 200,
  ) {
    const res = await api[method](path, { data, headers });
    assert.equal(res.status(), status, `${stage}: ${path}`);
    return res;
  }
  try {
    stage = "normal setup-code flow";
    await write("post", "/api/setup/session", { code }, 201);
    await write("put", "/api/setup/steps/language", { action: "complete", language: "en" });
    await write("put", "/api/setup/steps/instance", { action: "complete", name: "Halvo demo" });
    const password = randomBytes(32).toString("base64url");
    await write("put", "/api/setup/steps/admin", {
      action: "complete",
      username: "demo-smoke",
      email: "demo-smoke@example.test",
      password,
    });
    for (const step of ["mail", "recovery", "master_key", "backup_target", "node", "eggs"]) {
      await write("put", `/api/setup/steps/${step}`, { action: "skip" });
    }
    await write("post", "/api/setup/complete", {}, 204);
    stage = "sign-in";
    await page.goto(routes.login);
    const login = loginForm(page);
    await login.identifier.fill("demo-smoke");
    await login.password.fill(password);
    await login.submit.click();
    await page.waitForURL((url) => url.pathname !== routes.login);
    stage = "shipped Paper egg import in UI";
    await page.goto(routes.eggImport);
    const imp = eggImport(page);
    await imp.chooseFile(join(REPO, "internal/panel/eggs/defaults/paper.json"));
    await expect(imp.preview).toBeVisible();
    await imp.confirm.click();
    await page.waitForURL(/\/admin\/eggs\/egg_/);
    stage = "loopback game allocation";
    await write(
      "post",
      `/api/application/nodes/${state.nodeId}/allocations`,
      { ip: "0.0.0.0", ports: ["28565"], alias: "Mac loopback demo" },
      201,
    );
    const list = await api.get(`/api/application/nodes/${state.nodeId}/allocations`);
    const allocations = (await list.json()) as { data: Array<{ id: string; port: number }> };
    const allocation = allocations.data.find((a) => a.port === 28565);
    assert.ok(allocation);
    stage = "Paper creation in UI";
    await page.goto(routes.newServer);
    const form = serverForm(page);
    await form.name.fill("Demo Paper smoke");
    await form.node.selectOption({ label: "Demo node" });
    await form.egg.selectOption({ label: "Paper" });
    await form.memory.fill("2048");
    await form.cpu.fill("200");
    await form.disk.fill("4096");
    await form.containerPort.fill("28565");
    await page.getByLabel("Image", { exact: true }).selectOption({ label: "Java 21" });
    await page.getByLabel("Minecraft version", { exact: true }).fill("1.21.4");
    await page.getByRole("switch", { name: /eula/i }).click();
    const created = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" && new URL(r.url()).pathname === "/api/application/servers",
    );
    await form.submit.click();
    const response = await created;
    assert.equal(response.status(), 201);
    const server = (await response.json()) as { id: string };
    writeFileSync(idFile, JSON.stringify(server), { mode: 0o600 });
    console.log(`Created Paper through UI: ${server.id}; Minecraft 1.21.4, Java 21.`);
    stage = "Paper installation";
    await waitFor(
      "Paper install",
      async () => {
        const res = await api.get(`/api/client/servers/${server.id}`);
        const current = (await res.json()) as { install_state: string };
        if (current.install_state === "failed")
          throw new StopWaiting("Paper installation failed; inspect the demo install log");
        return current.install_state === "succeeded";
      },
      { timeoutMs: 15 * 60_000, intervalMs: 1000 },
    );
    const adminRes = await api.get(`/api/application/servers/${server.id}`);
    const admin = (await adminRes.json()) as { server: { generation: number } };
    await write("patch", `/api/application/servers/${server.id}/allocations`, {
      expected_generation: admin.server.generation,
      add_ids: [allocation.id],
      remove_ids: [],
      primary_id: allocation.id,
    });
    stage = "Paper start in UI";
    await page.goto(routes.server(server.id));
    await expect(power(page).start).toBeEnabled({ timeout: 120_000 });
    await power(page).start.click();
    await waitFor(
      "Paper ready state",
      async () => {
        const res = await api.get(`/api/client/servers/${server.id}`);
        const current = (await res.json()) as { runtime_state: string };
        return current.runtime_state === "running";
      },
      { timeoutMs: 10 * 60_000, intervalMs: 1000 },
    );
    await waitFor("Paper TCP listener from the Mac", () => minecraftStatus(28565), {
      timeoutMs: 10 * 60_000,
      intervalMs: 1000,
    });
    console.log(
      "TCP connected from macOS to 127.0.0.1:28565; received a real Minecraft status reply.",
    );
    const node = await command("docker", [
      "ps",
      "-q",
      "--filter",
      `label=halvo.demo=${PROJECT}`,
      "--filter",
      "label=com.docker.compose.service=node",
    ]);
    const marker = randomBytes(16).toString("hex");
    await command(
      "docker",
      [
        "exec",
        "-i",
        node,
        "sh",
        "-c",
        'cat > "$1"',
        "sh",
        `/srv/halvo-demo/servers/${server.id}/data/.halvo-demo-smoke`,
      ],
      { input: marker },
    );
    writeFileSync(idFile, JSON.stringify({ id: server.id, marker }), { mode: 0o600 });
  } finally {
    await browser.close();
  }
}
try {
  if (process.argv[2] === "verify") await verify();
  else await create();
} catch (err) {
  console.error(
    `Demo smoke failed at: ${stage}. No credentials or browser artifacts were printed.`,
  );
  if (err instanceof assert.AssertionError) {
    console.error(err.message.split("\n")[0]);
    if (typeof err.actual === "number" && typeof err.expected === "number")
      console.error(`HTTP status: ${err.actual}; expected: ${err.expected}`);
  }
  process.exitCode = 1;
}
