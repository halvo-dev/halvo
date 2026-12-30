// TASK-0704, TASK-0609: another name and another address for a node that is in use.
//
// What only the real stack shows: the panel's own check of an address against
// the certificate of a real daemon and of a stranger; that a console and an
// upload of an owner go on at the old address; and what the owner's page does
// with a token for an address that its policy does not name yet. The dialog
// itself (keyboard, every warning, 320 px) is node-identity.mock.spec.ts.

import type { Page } from "@playwright/test";
import { sudoPassword } from "../harness/auth.ts";
import { expect, expectNoAxeViolations, type Session, test } from "../harness/fixtures.ts";
import { ok } from "../harness/network.ts";
import { readState, secretValue } from "../harness/run-state.ts";
import { consoleInput, consoleReady, fileBrowser, routes } from "../harness/ui.ts";
import { node, nodePath, restartDaemon } from "../tools/parity-v1/admin-node.ts";
import { type AddressTools, addressTools } from "../tools/parity-v1/node-address.ts";
import {
  adminSession,
  cleanUp,
  nonce,
  onNodeDisk,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

// The certificate of the run is self-signed; a user would accept it once.
test.use({ launchOptions: { args: ["--ignore-certificate-errors"] } });

const MIB = 1024 * 1024;
const servers: string[] = [];
let before: Schemas["Node"] | undefined;
let other: Schemas["Node"] | undefined;
let id = "";
let tools: AddressTools | undefined;
/** Two addresses of the one node. */
let oldAddress = "";
let newAddress = "";

const setting = (page: Page) => page.locator("[data-node-identity]");
const dialog = (page: Page) => page.locator("[data-node-identity-dialog]");
const field = (page: Page, name: "Name" | "Address") =>
  dialog(page).getByLabel(name, { exact: true });
const press = (page: Page, name: string) =>
  dialog(page).getByRole("button", { name, exact: true }).click();

/** Name and address over the API, as a root admin in sudo mode. */
async function identify(admin: Session, change: Schemas["NodeIdentityUpdate"]): Promise<void> {
  await sudoPassword(admin, "admin-password");
  await ok(admin.page, url(), "PATCH", `${nodePath()}/identity`, 200, change);
}

/** The dialog that asks for the password once, before the check of an address. */
async function confirmSudo(admin: Session): Promise<void> {
  const password = admin.page.locator("input[type=password]");
  await expect(password).toBeFocused();
  await admin.untraced(async () => {
    await password.fill(secretValue("admin-password"));
    await password.press("Enter");
  });
  await expect(password).toBeHidden();
}

async function openDialog(page: Page): Promise<void> {
  await page.goto(`/admin/nodes/${readState().nodeId}?tab=settings`);
  await setting(page).getByRole("button").click();
  await expect(field(page, "Address")).toBeVisible();
}

test.beforeAll(async ({ openSession }) => {
  test.setTimeout(4 * 60_000);
  const admin = await adminSession(openSession, "node-address-setup");
  before = await node(admin);
  tools = await addressTools();
  await restartDaemon(admin, { tls: tools.tls });
  const port = Number(new URL(before.public_url).port);
  oldAddress = `https://127.0.0.1:${port}`;
  newAddress = await tools.relay(port);
  other = (
    await ok<Schemas["NodeCreated"]>(admin.page, url(), "POST", "/api/application/nodes", 201, {
      name: `parity-other-${nonce()}`,
      public_url: "https://other.example.com:8443",
    })
  ).node;
  await identify(admin, { public_url: oldAddress });
  id = await readyServer(admin, "parity-node-address");
  servers.push(id);
});

test.afterAll(async ({ openSession }) => {
  test.setTimeout(4 * 60_000);
  const admin = await adminSession(openSession, "node-address-clean");
  if (before !== undefined) {
    await restartDaemon(admin);
    await identify(admin, { name: before.name, public_url: before.public_url });
  }
  await cleanUp(admin, { servers });
  if (other !== undefined) {
    await sudoPassword(admin, "admin-password");
    await ok(admin.page, url(), "DELETE", `/api/application/nodes/${other.id}`, 204);
  }
});

test("a taken name, an address in use and a stranger are not saved", async ({ openSession }) => {
  const admin = await adminSession(openSession, "node-address-refused");
  const { page } = admin;
  if (other === undefined) throw new Error("the second node was not created");
  await openDialog(page);

  await test.step("the name and the address of another node are refused at their fields", async () => {
    await field(page, "Name").fill(other?.name ?? "");
    await press(page, "Save");
    await expect(field(page, "Name")).toHaveAccessibleDescription(
      "A node with this name already exists.",
    );
    await field(page, "Name").fill(before?.name ?? "");
    await field(page, "Address").fill(other?.public_url ?? "");
    await press(page, "Check and save");
    await confirmSudo(admin);
    await expect(dialog(page).locator("[data-address-verdict]")).toBeFocused();
    await press(page, "Save anyway");
    await expect(field(page, "Address")).toHaveAccessibleDescription(
      /Another node already has this address\.$/,
    );
  });

  await test.step("the panel says that somebody else answers at an address", async () => {
    const address = (await tools?.stranger()) ?? "";
    await field(page, "Address").fill(address);
    await press(page, "Check and save");
    const warning = dialog(page).locator('[data-address-verdict="other_certificate"]');
    await expect(warning).toBeFocused();
    await expect(warning).toContainText(new URL(address).host);
    await expectNoAxeViolations(page, "the warning about another certificate");
    await admin.screenshot("stranger");
    await press(page, "Cancel");
  });

  await expect(dialog(page)).toBeHidden();
  expect(await node(admin)).toMatchObject({ name: before?.name, public_url: oldAddress });
});

test("a new name is there without a reload", async ({ openSession }) => {
  const admin = await adminSession(openSession, "node-address-name");
  const { page } = admin;
  const name = `parity-renamed-${nonce()}`;
  await openDialog(page);
  await field(page, "Name").fill(name);
  await press(page, "Save");
  await expect(dialog(page)).toBeHidden();
  await expect(setting(page)).toContainText(name);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(name);
  expect(await node(admin)).toMatchObject({ name, public_url: oldAddress });
});

test("consoles and uploads go on at the old address; open pages ask for a reload", async ({
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(openSession, "node-address-move");
  const owner = await ownerSession(openSession, "node-address-owner");
  await identify(admin, { public_url: oldAddress });
  await startServer(owner, id);

  const consolePage = owner.page;
  const sockets: string[] = [];
  consolePage.on("websocket", (ws) => sockets.push(new URL(ws.url()).host));
  await consolePage.goto(routes.server(id));
  await consoleReady(consolePage);

  const filesPage = await owner.context.newPage();
  await filesPage.goto(routes.files(id));
  await expect(fileBrowser(filesPage).uploadInput).toBeAttached();
  const cdp = await owner.context.newCDPSession(filesPage);
  await cdp.send("Network.emulateNetworkConditions", {
    offline: false,
    latency: 0,
    downloadThroughput: -1,
    uploadThroughput: 2 * MIB,
  });
  let uploaded: { status: number; host: string } | undefined;
  filesPage.on("response", (r) => {
    if (r.request().method() === "PUT")
      uploaded = { status: r.status(), host: new URL(r.url()).host };
  });
  const sending = filesPage.waitForRequest((r) => r.method() === "PUT");
  await fileBrowser(filesPage).uploadInput.setInputFiles({
    name: "world.zip",
    mimeType: "application/zip",
    buffer: Buffer.alloc(32 * MIB, 7),
  });
  await sending;

  await test.step("the node answers at the new address: saved without a question", async () => {
    const { page } = admin;
    await openDialog(page);
    await field(page, "Address").fill(newAddress);
    await press(page, "Check and save");
    await expect(
      dialog(page).getByRole("heading", { name: "The address was changed" }),
    ).toBeFocused();
    await expect(dialog(page)).toContainText("The certificate is self-signed");
    await admin.screenshot("moved");
    await expectNoAxeViolations(page, "the changed address");
    expect(uploaded, "the upload still runs").toBeUndefined();
  });

  await test.step("the upload and the console of the owner go on", async () => {
    await expect
      .poll(() => uploaded, { message: "the upload ends", timeout: 90_000 })
      .toEqual({ status: 201, host: new URL(oldAddress).host });
    expect(await onNodeDisk(id, "world.zip")).toBe(true);
    await consoleInput(consolePage).fill("still here");
    await consoleInput(consolePage).press("Enter");
    await expect(consolePage.getByRole("region", { name: "Console output" })).toContainText(
      "echo: still here",
    );
    expect(sockets, "one connection, never interrupted").toEqual([new URL(oldAddress).host]);
  });

  await test.step("the next thing the owner does in the files asks for a reload", async () => {
    await owner.screenshot("console-after-move");
    const hint = filesPage.locator("[data-node-moved-hint]");
    // The page has the new address with its next token, at most a minute later.
    await expect(async () => {
      await fileBrowser(filesPage).refresh.click();
      await expect(hint).toBeVisible({ timeout: 2_000 });
    }).toPass({ timeout: 90_000 });
    await expect(filesPage.locator("[data-node-trust-hint]")).toHaveCount(0);
    await expectNoAxeViolations(filesPage, "the files of a node that has moved");
  });

  await test.step("after a reload the owner is at the new address", async () => {
    const listed = filesPage.waitForResponse((r) => r.url().startsWith(`${newAddress}/`));
    await filesPage
      .locator("[data-node-moved-hint]")
      .getByRole("button", { name: "Reload the page" })
      .click();
    expect((await listed).ok()).toBe(true);
    await expect(fileBrowser(filesPage).row("world.zip")).toBeVisible();
    await consolePage.reload();
    await consoleReady(consolePage);
    await consoleInput(consolePage).fill("at the new address");
    await consoleInput(consolePage).press("Enter");
    await expect(consolePage.getByRole("region", { name: "Console output" })).toContainText(
      "echo: at the new address",
    );
    expect(sockets.at(-1)).toBe(new URL(newAddress).host);
  });
});
