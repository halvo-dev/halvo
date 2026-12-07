// SPEC-0003 end to end (TASK-0026): real panel, root daemon, Docker and
// PostgreSQL, no mocks. Runs after the deterministic egg flow, on the node
// the M1 flow enrolled, with the native test-server egg it imported.
//
// AC-45: SFTP with the connection details and the host key fingerprint the
//   UI shows (tools/sftpclient pins it), cross-visibility between SFTP and
//   the File API, wrong password and wrong account rejected.
// AC-44: the file manager flow in the browser (folder, upload, edit, a
//   conflict caused by an SFTP change, rename, mode, download with equal
//   bytes, compress, extract, delete) and the negative cases. Deliberate
//   gap (coordinator decision): "a write token without files.read_content
//   cannot compress" is not run here, because no M3 grant yields such a
//   token (root admin and owner hold every server.* permission). TASK-0023
//   AC-23 and TASK-0024's matrix test cover it; it moves here once subuser
//   or role grants exist.
// AC-42 / AC-43 (E parts): the editor renders under the real panel CSP
//   without a violation; axe on every visited M3 page.
// AC-46: S-03 revocation of a running SFTP session, console and download by
//   a password change, each within 5 s; the old files token is
//   session_revoked; SFTP works with the new password only.
// AC-47 is checked by artifacts.spec.ts over everything this spec leaves.

import { createHash, randomBytes } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { apiJSON, createServer, power, waitForRuntime } from "../harness/eggs.ts";
import {
  baseURLFor,
  downloadForm,
  type FileOperation,
  filesToken,
  fsFetch,
  getSftpDetails,
  listEntries,
  problem,
  q,
  readContent,
  requestFilesToken,
  type SftpDetails,
  sftpTarget,
  waitForOperation,
} from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, type Session, test } from "../harness/fixtures.ts";
import { LOGS_DIR, readState, registerSecret, secretValue } from "../harness/run-state.ts";
import {
  holdSession,
  parseDigest,
  parseEntries,
  type SftpTarget,
  sftp,
  sftpOK,
} from "../harness/sftp.ts";
import {
  archiveFormat,
  conflictDialog,
  dialogConfirm,
  fileActions,
  fileBrowser,
  fileEditor,
  passwordForm,
  routes,
  rowAction,
  sftpLabels,
  sftpPanel,
  submitDialog,
  sudoDialog,
} from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
// SPEC-0004 admits memory against the node's RAM for every server, started
// or not; the test server needs little, so the run fits an 8 GiB node.
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
const SERVER_A = "e2e-files-a";
const SERVER_B = "e2e-files-b";
const SERVER_U = "e2e-files-user";
/** AC-46: large enough that the download is still running when the password changes. */
const LARGE_FILE_BYTES = 256 * 1024 * 1024;
/** AC-46: every session ends within this time after the password change. */
const REVOCATION_BOUND_MS = 5_000;

/** AC-46: how the held download ended, and when (Date.now()). */
interface DownloadEnd {
  at: number;
  bytes: number;
  failed: boolean;
}

const shared: {
  serverA?: string;
  serverB?: string;
  serverU?: string;
  sftpA?: SftpTarget;
} = {};

function fromFlow<K extends keyof typeof shared>(key: K): NonNullable<(typeof shared)[K]> {
  const value = shared[key];
  if (value === undefined) {
    throw new Error(`${key} is missing: an earlier step of the M3 flow failed`);
  }
  return value as NonNullable<(typeof shared)[K]>;
}

function nodeId(): string {
  const id = readState().nodeId;
  if (id === undefined) {
    throw new Error("no node in the run state: the M1 flow did not enroll one");
  }
  return id;
}

const sha256 = (b: Buffer) => createHash("sha256").update(b).digest("hex");

async function waitForReady(session: Session, id: string): Promise<void> {
  await expect
    .poll(
      async () =>
        (await apiJSON<{ provisioning: string }>(session.page, `/api/client/servers/${id}`))
          .provisioning,
      { message: `server ${id} provisioning`, timeout: 180_000, intervals: [500, 1000, 2000] },
    )
    .toBe("ready");
}

/** A fresh local file in the test's output directory (never a secret). */
function localFile(name: string, content: Buffer | string): string {
  const path = test.info().outputPath(name);
  writeFileSync(path, content);
  return path;
}

test("M3 setup: two admin servers and one server of the normal user", async ({
  run: state,
  openSession,
}) => {
  const user = await openSession("m3-user-setup", { access: "nonPrivileged" });
  await login(user, state.user, "user-password");
  const me = await apiJSON<{ user: { id: string } }>(user.page, "/api/client/auth/session");

  const admin = await openSession("m3-admin-setup", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const eggs = await apiJSON<{ data: Array<{ id: string; name: string }> }>(
    admin.page,
    "/api/application/eggs?limit=100",
  );
  const egg = eggs.data.find((e) => e.name === NATIVE_EGG_NAME);
  if (egg === undefined) {
    throw new Error(`the native egg "${NATIVE_EGG_NAME}" is missing: the M1 flow imports it`);
  }
  const create = (name: string, owner?: string) =>
    createServer(admin, state.panelURL, {
      name,
      node_id: nodeId(),
      egg_id: egg.id,
      limits: LIMITS,
      ...(owner === undefined ? {} : { owner_id: owner }),
    });
  shared.serverA = (await create(SERVER_A)).id;
  shared.serverB = (await create(SERVER_B)).id;
  shared.serverU = (await create(SERVER_U, me.user.id)).id;
  for (const id of [shared.serverA, shared.serverB, shared.serverU]) {
    await waitForReady(admin, id);
  }
});

// AC: SPEC-0003 AC-45
test("AC-45: SFTP with the fingerprint from the UI, cross-visibility, wrong password", async ({
  run: state,
  openSession,
}) => {
  const serverA = fromFlow("serverA");
  const admin = await openSession("m3-sftp", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");

  let target: SftpTarget | undefined;
  await test.step("AC-43 (E): the SFTP panel shows the connection details", async () => {
    await page.goto(routes.serverSettings(serverA));
    const panel = sftpPanel(page);
    await expect(panel.region).toBeVisible();
    await expectNoAxeViolations(page, "SFTP panel");
    const shown = {
      host: await panel.detail(sftpLabels.host),
      port: Number(await panel.detail(sftpLabels.port)),
      username: await panel.detail(sftpLabels.username),
      fingerprint: await panel.detail(sftpLabels.fingerprint),
    };
    // The UI shows what the panel answers, and that names this daemon.
    const api = await getSftpDetails(page, serverA);
    expect(api.status).toBe(200);
    expect(sftpTarget(api.details as SftpDetails)).toEqual(shown);
    expect(shown.username).toBe(`${state.admin.username}.${serverA}`);
    expect(`${shown.host}:${shown.port}`).toBe(state.sftpListen);
    target = shown;
    shared.sftpA = shown;
  });
  const sftpA = target as SftpTarget;

  const content = Buffer.from(`uploaded over SFTP ${randomBytes(8).toString("hex")}\n`);
  await test.step("upload over SFTP and see it through the File API", async () => {
    const put = parseDigest(
      await sftpOK(sftpA, "admin-password", "put", [
        "sftp-hello.txt",
        localFile("sftp-hello.txt", content),
      ]),
    );
    expect(put.bytes).toBe(content.length);
    const listed = parseEntries(await sftpOK(sftpA, "admin-password", "ls", ["."]));
    expect(listed).toContainEqual(
      expect.objectContaining({ type: "file", name: "sftp-hello.txt", size: content.length }),
    );
    const read = await filesToken(page, state.panelURL, serverA, "read");
    const web = await listEntries(read, ".");
    expect(web.entries.map((e) => e.name)).toContain("sftp-hello.txt");
    expect((await readContent(read, "sftp-hello.txt")).equals(content)).toBe(true);
  });

  await test.step("write through the File API and read it over SFTP", async () => {
    const write = await filesToken(page, state.panelURL, serverA, "write");
    const body = Buffer.from(`written by the File API ${randomBytes(8).toString("hex")}\n`);
    const res = await fsFetch(write, `/content?path=${q("web-hello.txt")}&mode=create`, {
      method: "PUT",
      body,
      headers: { "Content-Type": "application/octet-stream" },
    });
    expect(res.status, "create web-hello.txt").toBe(201);
    const got = parseDigest(
      await sftpOK(sftpA, "admin-password", "get", [
        "web-hello.txt",
        test.info().outputPath("web-hello.txt"),
      ]),
    );
    expect(got).toEqual({ sha256: sha256(body), bytes: body.length });
  });

  await test.step("a wrong password, another account and another host key are refused", async () => {
    registerSecret("sftp-wrong-password", randomBytes(24).toString("base64url"));
    expect((await sftp(sftpA, "sftp-wrong-password", "ls", ["."])).outcome).toBe("auth_failed");
    // The normal user cannot see server A: the same generic failure (T-B06).
    const asUser = { ...sftpA, username: `${state.user.username}.${serverA}` };
    expect((await sftp(asUser, "user-password", "ls", ["."])).outcome).toBe("auth_failed");
    // The pin is what protects the password: another key is never sent one.
    const otherKey = { ...sftpA, fingerprint: `SHA256:${"A".repeat(43)}` };
    expect((await sftp(otherKey, "admin-password", "ls", ["."])).outcome).toBe("host_key_mismatch");
  });
});

// AC: SPEC-0003 AC-42
// AC: SPEC-0003 AC-43
// AC: SPEC-0003 AC-44
test("AC-44, AC-42 (E), AC-43 (E): the file manager flow with an editor conflict", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const serverA = fromFlow("serverA");
  const sftpA = fromFlow("sftpA");
  const admin = await openSession("m3-files", { access: "privileged" });
  const { page } = admin;
  await login(admin, state.admin, "admin-password");
  const browser = fileBrowser(page);
  // Reads and listings take a files.read token, operations a files.write
  // token (exactly one scope per endpoint, S-02). Read tokens live 60 s (D49),
  // so every check gets a fresh one.
  const write = await filesToken(page, state.panelURL, serverA, "write");
  const read = () => filesToken(page, state.panelURL, serverA, "read");
  const original = Buffer.from(`max-players=20\nmotd=Halvo ${randomBytes(4).toString("hex")}\n`);
  const sftpVersion = "motd=changed over SFTP";
  const myVersion = `motd=edited in the browser ${randomBytes(4).toString("hex")}`;

  await test.step("files page and a new folder", async () => {
    await page.goto(routes.files(serverA));
    await expect(browser.table).toBeVisible();
    await expectNoAxeViolations(page, "files page");
    await browser.create("folder");
    await submitDialog(page, "e2e-dir", dialogConfirm.create);
    await expect(browser.row("e2e-dir")).toBeVisible();
  });

  await test.step("upload a file into the folder", async () => {
    await page.goto(routes.files(serverA, "e2e-dir"));
    // The folder was just created: the empty state, not a table (§ 7.10).
    await expect(browser.empty).toBeVisible();
    await expect(browser.table).toHaveCount(0);
    const uploaded = page.waitForResponse(
      (r) => r.request().method() === "PUT" && new URL(r.url()).pathname.endsWith("/fs/content"),
    );
    await browser.uploadInput.setInputFiles({
      name: "server.properties",
      mimeType: "text/plain",
      buffer: original,
    });
    expect((await uploaded).status(), "upload status").toBe(201);
    await expect(browser.row("server.properties")).toBeVisible();
    expect((await readContent(await read(), "e2e-dir/server.properties")).equals(original)).toBe(true);
  });

  await test.step("AC-42 (E): open the editor under the panel CSP", async () => {
    await rowAction(page, "server.properties", fileActions.edit);
    await expect(page).toHaveURL(/\/files\/edit\?/);
    const editor = fileEditor(page, "server.properties");
    await expect(editor.content).toBeVisible();
    await expect(editor.content).toContainText("max-players=20");
    // Styled (style-mod's adopted stylesheet applied in the shadow root, D39).
    await expect(editor.root).toHaveCSS("display", "flex");
    expect(await admin.cspViolations(), "CSP violations with the editor open").toEqual([]);
    await expectNoAxeViolations(page, "editor");
  });

  await test.step("edit, change the file over SFTP, save: conflict, overwrite", async () => {
    const editor = fileEditor(page, "server.properties");
    await editor.content.click();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.type(myVersion);
    // Another client changes the file while the editor holds its version.
    await sftpOK(sftpA, "admin-password", "put", [
      "e2e-dir/server.properties",
      localFile("sftp-version.txt", sftpVersion),
    ]);
    const conflict = page.waitForResponse(
      (r) => r.request().method() === "PUT" && new URL(r.url()).pathname.endsWith("/fs/content"),
    );
    await editor.save.click();
    const first = await conflict;
    expect(first.status(), "save with a stale If-Match").toBe(412);
    expect(first.request().headers()["if-match"], "the editor sent If-Match").toBeTruthy();
    // D35: nothing was written; the SFTP version is still there.
    expect((await readContent(await read(), "e2e-dir/server.properties")).toString()).toBe(
      sftpVersion,
    );

    const dialog = conflictDialog(page);
    await expect(dialog.reload).toBeVisible();
    await expect(dialog.overwrite).toBeVisible();
    await expect(dialog.downloadMine).toBeVisible();
    await expectNoAxeViolations(page, "editor conflict dialog");
    const overwritten = page.waitForResponse(
      (r) => r.request().method() === "PUT" && new URL(r.url()).pathname.endsWith("/fs/content"),
    );
    await dialog.overwrite.click();
    expect((await overwritten).status(), "overwrite status").toBe(200);
    expect((await readContent(await read(), "e2e-dir/server.properties")).toString()).toBe(
      myVersion,
    );
    expect(await admin.cspViolations(), "CSP violations after saving").toEqual([]);
  });

  await test.step("rename and change the mode", async () => {
    await page.goto(routes.files(serverA, "e2e-dir"));
    await rowAction(page, "server.properties", fileActions.rename);
    await submitDialog(page, "renamed.properties", dialogConfirm.rename);
    await expect(browser.row("renamed.properties")).toBeVisible();
    await rowAction(page, "renamed.properties", fileActions.mode);
    await submitDialog(page, "640", dialogConfirm.mode);
    await expect(browser.row("renamed.properties")).toContainText("0640");
    const listed = await listEntries(await read(), "e2e-dir");
    expect(listed.entries).toEqual([
      expect.objectContaining({ name: "renamed.properties", type: "file", mode: "0640" }),
    ]);
  });

  await test.step("download through the form: equal bytes", async () => {
    const download = page.waitForEvent("download");
    // TASK-0133 (SPEC-0003 D61): the form POST opens a download session; its
    // 303 sets __Secure-halvo_dl, the session's only credential, which the
    // HAR records (Set-Cookie, then Cookie). Registered before the HAR is
    // written, so it is redacted there and scanned for everywhere.
    const opened = page.waitForResponse(
      (r) =>
        r.request().method() === "POST" &&
        new URL(r.url()).pathname.endsWith("/fs/download-sessions"),
    );
    await rowAction(page, "renamed.properties", fileActions.download);
    const setCookies = (await (await opened).headersArray())
      .filter((h) => h.name.toLowerCase() === "set-cookie")
      .map((h) => h.value);
    const session = setCookies
      .map((c) => /^__Secure-halvo_dl=([^;]+)/.exec(c)?.[1])
      .find((v) => v !== undefined);
    expect(session, "the download session sets __Secure-halvo_dl").toBeDefined();
    registerSecret("download-session-cookie", session as string);
    const file = await (await download).path();
    expect(readFileSync(file).toString()).toBe(myVersion);
  });

  const operation = (pathSuffix: string) =>
    page.waitForResponse(
      (r) => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith(pathSuffix),
    );
  const finished = async (answer: Promise<import("@playwright/test").Response>) => {
    const res = await answer;
    expect(res.status(), `${new URL(res.url()).pathname} status`).toBe(202);
    return waitForOperation(write, ((await res.json()) as FileOperation).id);
  };

  await test.step("compress the folder and extract the archive", async () => {
    await page.goto(routes.files(serverA));
    const compress = operation("/fs/archives");
    await rowAction(page, "e2e-dir", fileActions.compress);
    // The dialog takes the name without extension and adds the format's.
    await archiveFormat(page).selectOption("zip");
    await submitDialog(page, "e2e-dir", dialogConfirm.compress);
    expect((await finished(compress)).state, "compress").toBe("succeeded");
    await browser.refresh.click();
    await expect(browser.row("e2e-dir.zip")).toBeVisible();

    const extract = operation("/fs/extractions");
    await rowAction(page, "e2e-dir.zip", fileActions.extract);
    await submitDialog(page, "e2e-extracted", dialogConfirm.extract);
    expect((await finished(extract)).state, "extract").toBe("succeeded");
    // The archive's top-level member is the input's base name (§ archive package).
    expect(
      (await readContent(await read(), "e2e-extracted/e2e-dir/renamed.properties")).toString(),
    ).toBe(myVersion);
  });

  await test.step("delete what the flow created", async () => {
    await page.goto(routes.files(serverA));
    for (const name of ["e2e-extracted", "e2e-dir.zip", "e2e-dir"]) {
      await rowAction(page, name, fileActions.delete);
      await submitDialog(page, null, dialogConfirm.delete);
      await expect(browser.row(name)).toHaveCount(0);
    }
    const names = (await listEntries(await read(), ".")).entries.map((e) => e.name);
    expect(names).not.toEqual(expect.arrayContaining(["e2e-dir"]));
    expect(names).not.toContain("e2e-dir.zip");
    expect(names).not.toContain("e2e-extracted");
    expect(await admin.cspViolations(), "CSP violations in the file manager").toEqual([]);
  });
});

// AC: SPEC-0003 AC-44
test("AC-44: negative cases of the files token and the File API", async ({
  run: state,
  openSession,
}) => {
  const serverA = fromFlow("serverA");
  const serverB = fromFlow("serverB");

  await test.step("a normal user gets 404 for the admin's files token and SFTP details", async () => {
    const user = await openSession("m3-user-negative", { access: "nonPrivileged" });
    await login(user, state.user, "user-password");
    for (const access of ["read", "write"] as const) {
      const r = await requestFilesToken(user.page, state.panelURL, serverA, access);
      expect(r, `files token (${access}) as the normal user`).toEqual({
        status: 404,
        code: "not_found",
      });
    }
    const details = await getSftpDetails(user.page, serverA);
    expect(details).toEqual({ status: 404, code: "not_found" });
  });

  const admin = await openSession("m3-admin-negative", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const read = await filesToken(admin.page, state.panelURL, serverA, "read");
  const write = await filesToken(admin.page, state.panelURL, serverA, "write");
  const toB = baseURLFor(read.base_url, serverA, serverB);

  await test.step("server A's token cannot list server B", async () => {
    // Positive control first: the token works on its own server.
    expect((await fsFetch(read, `/entries?path=${q(".")}`)).status).toBe(200);
    expect(await problem(await fsFetch(read, `/entries?path=${q(".")}`, { baseURL: toB }))).toEqual(
      {
        status: 401,
        code: "token_invalid",
      },
    );
    expect(
      await problem(await fsFetch(write, `/entries?path=${q(".")}`, { baseURL: toB })),
    ).toEqual({
      status: 401,
      code: "token_invalid",
    });
  });

  await test.step("a read token cannot write", async () => {
    const put = await fsFetch(read, `/content?path=${q("read-token-write.txt")}&mode=create`, {
      method: "PUT",
      body: "must not be written",
      headers: { "Content-Type": "application/octet-stream" },
    });
    // Wrong scope: rejected by the verifier, before any file access (S-02).
    expect(await problem(put)).toEqual({ status: 401, code: "token_invalid" });
    const mkdir = await fsFetch(read, "/directories", {
      method: "POST",
      body: JSON.stringify({ path: "read-token-dir" }),
      headers: { "Content-Type": "application/json" },
    });
    expect(await problem(mkdir)).toEqual({ status: 401, code: "token_invalid" });
    const names = (await listEntries(read, ".")).entries.map((e) => e.name);
    expect(names).not.toContain("read-token-write.txt");
    expect(names).not.toContain("read-token-dir");
  });

  await test.step("a download form with a foreign-server token: 401, no file access", async () => {
    // An existing file of server B and a name that exists nowhere: both answer
    // 401 before any lookup, so the answer reveals nothing about B's files.
    const writeB = await filesToken(admin.page, state.panelURL, serverB, "write");
    const created = await fsFetch(writeB, `/content?path=${q("b-secret.txt")}&mode=create`, {
      method: "PUT",
      body: "server B only",
      headers: { "Content-Type": "application/octet-stream" },
    });
    expect(created.status).toBe(201);
    const probe = `e2e-probe-${randomBytes(8).toString("hex")}.txt`;
    for (const path of ["b-secret.txt", probe]) {
      const res = await downloadForm(read, path, { baseURL: toB });
      expect(await problem(res), `download ${path} of B with A's token`).toEqual({
        status: 401,
        code: "token_invalid",
      });
    }
    // The daemon log never mentions the probe: no file of B was looked up for it.
    const log = readFileSync(join(LOGS_DIR, "halvod-run.log"), "utf8");
    expect(log.includes(probe), "the probe path in the daemon log").toBe(false);
  });
});

// AC: SPEC-0003 AC-46
test("AC-46: a password change ends SFTP, console and download within 5 s", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const serverU = fromFlow("serverU");
  const user = await openSession("m3-revocation", { access: "nonPrivileged" });
  const { page } = user;
  await login(user, state.user, "user-password");
  // A second session of the same user: the password change ends it too (§ 6.1).
  const other = await openSession("m3-revocation-other", { access: "nonPrivileged" });
  await login(other, state.user, "user-password");

  const details = await getSftpDetails(page, serverU);
  expect(details.status).toBe(200);
  const target = sftpTarget(details.details as SftpDetails);
  expect(target.username).toBe(`${state.user.username}.${serverU}`);

  await test.step("a large file and a running server", async () => {
    const fill = parseDigest(
      await sftpOK(target, "user-password", "fill", ["large.bin", String(LARGE_FILE_BYTES)]),
    );
    expect(fill.bytes).toBe(LARGE_FILE_BYTES);
    expect((await power(page, state.panelURL, serverU, "start")).status).toBe(202);
    await waitForRuntime(page, serverU, "running", 120_000);
  });

  // 1. An SFTP session.
  const held = holdSession(target, "user-password");
  await held.ready;

  // 2. A console, in its own page of the same browser session.
  const consolePage = await user.context.newPage();
  await consolePage.goto(routes.servers);
  await consolePage.evaluate(async (id) => {
    type Closed = { code: number; errorCode: string | null; at: number };
    const res = await fetch(`/api/client/servers/${id}/console-token`, { method: "POST" });
    if (!res.ok) {
      throw new Error(`console-token: HTTP ${res.status}`);
    }
    const { token, socket_url: url } = (await res.json()) as { token: string; socket_url: string };
    const ws = new WebSocket(url);
    let errorCode: string | null = null;
    let authed: () => void = () => undefined;
    const ready = new Promise<void>((resolve) => {
      authed = resolve;
    });
    const closed = new Promise<Closed>((resolve) => {
      // A guard against a hang; a correct daemon closes within 1 s of the revocation.
      const guard = setTimeout(() => ws.close(), 120_000);
      ws.onclose = (e) => {
        clearTimeout(guard);
        resolve({ code: e.code, errorCode, at: Date.now() });
      };
    });
    ws.onopen = () => ws.send(JSON.stringify({ type: "auth", token }));
    ws.onmessage = (e) => {
      const msg = JSON.parse(String(e.data)) as { type: string; code?: string };
      if (msg.type === "auth_ok") {
        authed();
      } else if (msg.type === "error") {
        errorCode = msg.code ?? null;
      }
    };
    (window as unknown as { __halvoConsoleClosed: Promise<Closed> }).__halvoConsoleClosed = closed;
    await Promise.race([
      ready,
      closed.then(() => {
        throw new Error("the console closed before auth_ok");
      }),
    ]);
  }, serverU);

  // 3. A large download, held open by not reading its body.
  const oldToken = await filesToken(page, state.panelURL, serverU, "read");
  const download = await downloadForm(oldToken, "large.bin");
  expect(download.status, "large download status").toBe(200);
  expect(Number(download.headers.get("content-length"))).toBe(LARGE_FILE_BYTES);
  const reader = (download.body as ReadableStream<Uint8Array>).getReader();
  const first = (await reader.read()).value?.length ?? 0;
  expect(first).toBeGreaterThan(0);
  // The client sees the daemon's reset only once it reads what the buffers
  // hold, so the body is drained in the background as soon as the revocation
  // reaches the node, not after the next steps (an axe scan took longer than
  // the bound in CI, TASK-0310). The daemon ends SFTP and downloads in the
  // same registry scan, so the SFTP close starts the drain; the bound is the
  // fallback if it never comes. A drain started before the revocation
  // arrived could read the whole body at local speed, which is no evidence.
  let downloadEnded: Promise<DownloadEnd> | undefined;
  const drainDownload = async (): Promise<DownloadEnd> => {
    let bytes = first;
    try {
      for (;;) {
        const chunk = await reader.read();
        if (chunk.done) {
          return { at: Date.now(), bytes, failed: false };
        }
        bytes += chunk.value.length;
      }
    } catch {
      return { at: Date.now(), bytes, failed: true };
    }
  };

  let changedAt = 0;
  const timings: { sftp?: number; console?: number; download?: number } = {};
  await test.step("AC-43 (E): change the password on the account page", async () => {
    await page.goto(routes.account);
    const form = passwordForm(page);
    await expect(form.submit).toBeVisible();
    await expectNoAxeViolations(page, "account page");
    registerSecret("user-password-new", `${randomBytes(32).toString("base64url")}`);
    await user.untraced(async () => {
      await form.current.fill(secretValue("user-password"));
      await form.next.fill(secretValue("user-password-new"));
      if ((await form.confirm.count()) > 0) {
        await form.confirm.fill(secretValue("user-password-new"));
      }
      const isChange = (r: { request(): { method(): string }; url(): string }) =>
        r.request().method() === "POST" &&
        new URL(r.url()).pathname === "/api/client/account/password";
      // SPEC-0009 D9 (TASK-0088): the change needs sudo. The first attempt
      // is refused with sudo_required, the sudo dialog asks for the
      // password, and the SPA retries the change once.
      const refused = page.waitForResponse(isChange);
      await form.submit.click();
      const first = await refused;
      expect(first.status(), "password change without sudo").toBe(403);
      expect(((await first.json()) as { code?: string }).code).toBe("sudo_required");
      const sudo = sudoDialog(page);
      await expect(sudo.dialog).toBeVisible();
      await sudo.password.fill(secretValue("user-password"));
      const changed = page.waitForResponse(isChange);
      await sudo.confirm.click();
      expect((await changed).status(), "password change status").toBe(204);
      changedAt = Date.now();
      downloadEnded = Promise.race([
        held.closed.catch(() => undefined),
        new Promise<void>((resolve) => setTimeout(resolve, REVOCATION_BOUND_MS)),
      ]).then(drainDownload);
      await expect(sudo.dialog).toBeHidden();
    });
    await user.captureSessionCookie();
    await expect(form.done).toBeVisible();
    await expectNoAxeViolations(page, "account page after the change");
  });

  await test.step("the SFTP session ends within 5 s", async () => {
    const closedAt = await Promise.race([
      held.closed,
      new Promise<number>((_, reject) =>
        setTimeout(() => reject(new Error("the SFTP session was not closed within 30 s")), 30_000),
      ),
    ]);
    timings.sftp = closedAt - changedAt;
    expect(timings.sftp, "SFTP close after the password change (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
  });

  await test.step("the console ends with session_revoked within 5 s", async () => {
    const closed = await consolePage.evaluate(
      () =>
        (
          window as unknown as {
            __halvoConsoleClosed: Promise<{ code: number; errorCode: string | null; at: number }>;
          }
        ).__halvoConsoleClosed,
    );
    expect(closed.errorCode).toBe("session_revoked");
    expect(closed.code).toBe(4401);
    timings.console = closed.at - changedAt;
    expect(timings.console, "console close after the password change (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
  });

  await test.step("the download is cut off within 5 s", async () => {
    if (downloadEnded === undefined) {
      throw new Error("the password change step did not start the download drain");
    }
    const end = await Promise.race([
      downloadEnded,
      new Promise<never>((_, reject) =>
        setTimeout(() => reject(new Error("the download did not end within 30 s")), 30_000),
      ),
    ]);
    expect(end.bytes, "bytes received before the reset").toBeLessThan(LARGE_FILE_BYTES);
    expect(end.failed, "the download ended with an error, not a complete body").toBe(true);
    timings.download = end.at - changedAt;
    expect(timings.download, "download reset after the change (ms)").toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
  });

  // Task: TASK-0310 AC-02 (the three times, recorded with the run)
  test.info().annotations.push({
    type: "ac46-revocation-ms",
    description: `sftp=${timings.sftp} console=${timings.console} download=${timings.download}`,
  });
  console.log(
    `AC-46 revocation (ms after the change): sftp=${timings.sftp} console=${timings.console} download=${timings.download}`,
  );

  await test.step("the old files token is session_revoked", async () => {
    expect(await problem(await fsFetch(oldToken, `/entries?path=${q(".")}`))).toEqual({
      status: 401,
      code: "session_revoked",
    });
  });

  await test.step("the other session ended; SFTP works with the new password only", async () => {
    expect((await other.page.request.get("/api/client/auth/session")).status()).toBe(401);
    expect((await sftp(target, "user-password", "ls", ["."])).outcome).toBe("auth_failed");
    const listed = parseEntries(await sftpOK(target, "user-password-new", "ls", ["."]));
    expect(listed.map((e) => e.name)).toContain("large.bin");
    // A new files token from the session the change renewed works.
    const fresh = await filesToken(page, state.panelURL, serverU, "read");
    expect((await fsFetch(fresh, `/entries?path=${q(".")}`)).status).toBe(200);
  });

  await held.stop();
  expect((await power(page, state.panelURL, serverU, "stop")).status).toBe(202);
});
