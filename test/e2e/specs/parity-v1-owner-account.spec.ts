// TASK-0609: what an account sets for itself, on the real panel.
//
// What only the real stack shows: names, preferences, the console font and
// the pictures are stored by the panel, load in another browser under the
// panel's own Content-Security-Policy, and are seen by exactly the people
// who may see them. Password, factors, sessions and keys are auth-*.spec.ts.

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { crc32, deflateSync } from "node:zlib";
import type { Locator } from "@playwright/test";
import { sudoPassword } from "../harness/auth.ts";
import { expect, expectNoAxeViolations, type Session, test } from "../harness/fixtures.ts";
import { ok } from "../harness/network.ts";
import { REPO_ROOT } from "../harness/run-state.ts";
import { consoleReady, routes } from "../harness/ui.ts";
import {
  adminSession,
  answer,
  cleanUp,
  inviteSubuser,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  subuserSession,
  url,
  watchCsp,
} from "../tools/parity-v1/stack.ts";

const ACCOUNT = "/api/client/account";
const UPLOADS = "app.avatars.upload";
const servers: string[] = [];

/** A PNG of one colour. */
function png(width: number, height: number, rgb: readonly [number, number, number]): Buffer {
  const chunk = (type: string, data: Buffer) => {
    const body = Buffer.concat([Buffer.from(type, "latin1"), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc32(body), body.length + 4);
    return out;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header.set([8, 2, 0, 0, 0], 8); // 8 bits, RGB
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(width * 3, Buffer.from(rgb))]);
  return Buffer.concat([
    Buffer.from("89504e470d0a1a0a", "hex"),
    chunk("IHDR", header),
    chunk("IDAT", deflateSync(Buffer.concat(Array.from({ length: height }, () => row)))),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}

async function putRaw(session: Session, path: string, body: Buffer) {
  return await session.page.request.put(path, {
    headers: { Origin: url(), "Content-Type": "application/octet-stream" },
    data: body,
  });
}

const account = (session: Session) =>
  ok<Schemas["Account"]>(session.page, url(), "GET", ACCOUNT, 200);
const update = (session: Session, change: Schemas["AccountUpdate"]) =>
  ok<Schemas["Account"]>(session.page, url(), "PATCH", ACCOUNT, 200, change);

/** The picture was loaded and decoded, not only requested. */
const expectPainted = (img: Locator, width: number) =>
  expect
    .poll(() => img.first().evaluate((el) => (el as HTMLImageElement).naturalWidth))
    .toBe(width);

test.afterAll(async ({ openSession }) => {
  await cleanUp(await adminSession(openSession, "owner-account-clean"), {
    servers,
  });
});

test("names and preferences hold in another browser", async ({ openSession }) => {
  const owner = await ownerSession(openSession, "owner-account-first");
  const before = await account(owner);
  try {
    await update(owner, {
      first_name: "Žofie",
      last_name: "van der Meer-Østergård",
      preferences: {
        navigation: "top",
        servers_per_page: 7,
        dashboard_layout: "grid",
      },
    });
    // A field that is left out stays as it is.
    await update(owner, { preferences: { console_font_size: 18 } });

    const second = await ownerSession(openSession, "owner-account-second");
    expect(await account(second)).toMatchObject({
      first_name: "Žofie",
      last_name: "van der Meer-Østergård",
      preferences: {
        navigation: "top",
        servers_per_page: 7,
        dashboard_layout: "grid",
        console_font_size: 18,
      },
    });
    await second.page.goto(routes.account);
    await expect(second.page.locator("[data-navigation]")).toHaveAttribute(
      "data-navigation",
      "top",
    );
    const profile = second.page.getByRole("region", {
      name: "Profile",
      exact: true,
    });
    await expect(profile.getByLabel("First name")).toHaveValue("Žofie");
    await expect(profile.getByLabel("Last name")).toHaveValue("van der Meer-Østergård");
    await expectNoAxeViolations(second.page, "the account page with names");

    // U+202E would turn the text around it for every reader.
    expect(await answer(owner, "PATCH", ACCOUNT, { first_name: "a\u202eb" })).toMatchObject({
      status: 422,
      code: "validation_failed",
    });
  } finally {
    await update(owner, {
      first_name: before.first_name ?? "",
      last_name: before.last_name ?? "",
      preferences: {
        navigation: before.preferences.navigation,
        servers_per_page: before.preferences.servers_per_page ?? 25,
        dashboard_layout: before.preferences.dashboard_layout ?? "table",
        console_font_size: before.preferences.console_font_size,
      },
    });
  }
});

test("the own console font loads in another browser under the panel's policy", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-account-font-admin");
  const owner = await ownerSession(openSession, "owner-account-font");
  const id = await readyServer(admin, "parity-account-font");
  servers.push(id);
  await startServer(owner, id);
  const font = readFileSync(join(REPO_ROOT, "web/app/src/assets/fonts/overpass-mono-latin.woff2"));
  const path = `${ACCOUNT}/console-font`;
  try {
    expect((await putRaw(owner, path, Buffer.from("no font at all"))).status()).toBe(422);
    expect((await putRaw(owner, path, font)).status()).toBe(204);
    await update(owner, { preferences: { use_custom_console_font: true } });

    const second = await ownerSession(openSession, "owner-account-font-second");
    const violations = await watchCsp(second);
    const foreign: string[] = [];
    second.page.on("request", (request) => {
      const target = new URL(request.url());
      if (target.protocol === "http:" || target.protocol === "https:") {
        if (request.resourceType() === "font" && target.origin !== new URL(url()).origin) {
          foreign.push(target.origin);
        }
      }
    });
    await second.page.goto(routes.server(id));
    await consoleReady(second.page);
    await expect(second.page.locator("[data-console-font].halvo-terminal")).toHaveAttribute(
      "data-console-font",
      "own",
    );
    await expect(second.page.locator(".halvo-terminal .xterm-rows")).toHaveCSS(
      "font-family",
      /^"Halvo Own Console Font/,
    );
    expect(foreign).toEqual([]);
    expect(await violations()).toEqual([]);

    // The font belongs to the account: nobody else is served it.
    expect((await admin.page.request.get(path)).status()).toBe(404);
  } finally {
    await ok(owner.page, url(), "DELETE", path, 204);
  }
  expect((await account(owner)).preferences.use_custom_console_font ?? false).toBe(false);
});

test("a picture is shown to the people of a shared server once its owner signed in", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-account-picture-admin");
  const owner = await ownerSession(openSession, "owner-account-picture-owner");
  const subuser = await subuserSession(openSession, "owner-account-picture-subuser");
  const id = await readyServer(admin, "parity-account-picture");
  servers.push(id);
  await sudoPassword(admin, "admin-password");
  const allow = (value: boolean | null) =>
    ok(admin.page, url(), "PATCH", "/api/application/settings", 200, {
      values: { [UPLOADS]: value },
    });
  const picture = png(96, 64, [200, 60, 20]);

  expect((await putRaw(subuser, `${ACCOUNT}/avatar`, picture)).status(), "off by default").toBe(
    403,
  );
  await allow(true);
  try {
    expect((await putRaw(subuser, `${ACCOUNT}/avatar`, Buffer.from("<svg/>"))).status()).toBe(422);
    const uploaded = await putRaw(subuser, `${ACCOUNT}/avatar`, picture);
    expect(uploaded.status()).toBe(200);
    const { avatar_url: address } = (await uploaded.json()) as Schemas["AccountAvatar"];
    if (address === null) throw new Error("the uploaded picture has no address");
    const seenByOwner = async () => (await owner.page.request.get(address)).status();
    expect(await seenByOwner(), "a stranger's picture").toBe(404);

    const membership = await inviteSubuser(owner, id, ["server.files.read"]);
    const listed = async () =>
      (
        await ok<{ data: Schemas["Subuser"][] }>(
          owner.page,
          url(),
          "GET",
          `/api/client/servers/${id}/subusers`,
          200,
        )
      ).data.find((s) => s.id === membership.id)?.avatar_url ?? null;
    // Before a sign-in the list must not tell that the address has an account.
    expect(await listed(), "invited, not signed in since").toBeNull();
    expect(await seenByOwner()).toBe(404);

    const again = await subuserSession(openSession, "owner-account-picture-again");
    expect(await listed(), "after the sign-in").toBe(address);
    await owner.page.goto(`/servers/${id}/subusers`);
    await expectPainted(owner.page.locator(`[data-subuser="${membership.id}"] img`), 96);
    await again.page.goto(routes.account);
    await expectPainted(again.page.locator("[data-account-block] [data-slot=avatar] img"), 96);
    expect(await owner.cspViolations()).toEqual([]);

    await ok(
      owner.page,
      url(),
      "DELETE",
      `/api/client/servers/${id}/subusers/${membership.id}`,
      204,
    );
    expect(await seenByOwner(), "no shared server any more").toBe(404);
  } finally {
    await ok(subuser.page, url(), "DELETE", `${ACCOUNT}/avatar`, 204);
    await allow(null);
  }
});

test("a server's picture is stored once and shown to its owner and subusers only", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-account-icon-admin");
  const owner = await ownerSession(openSession, "owner-account-icon");
  const subuser = await subuserSession(openSession, "owner-account-icon-subuser");
  const id = await readyServer(admin, "parity-account-icon");
  servers.push(id);
  const path = `/api/client/servers/${id}/icon`;

  await owner.page.goto(routes.serverSettings(id));
  const section = owner.page.locator("#server-picture");
  await section.locator('input[type="file"]').setInputFiles({
    name: "server.png",
    mimeType: "image/png",
    // Larger than the panel keeps: it is scaled to fit 512 × 512.
    buffer: png(1024, 512, [30, 120, 90]),
  });
  await expect(section.locator("[data-picture=own] img")).toBeVisible();

  const second = await ownerSession(openSession, "owner-account-icon-second");
  const violations = await watchCsp(second);
  await second.page.goto(routes.server(id));
  await expectPainted(second.page.locator('img[data-slot="server-thumb"]'), 512);
  expect(await violations()).toEqual([]);

  const statusFor = async (session: Session) => (await session.page.request.get(path)).status();
  expect(await statusFor(subuser), "a stranger").toBe(404);
  await inviteSubuser(owner, id, ["server.files.read"]);
  expect(await statusFor(subuser), "a subuser").toBe(200);

  await ok(owner.page, url(), "DELETE", path, 204);
  expect(await statusFor(owner), "removed").toBe(404);
});
