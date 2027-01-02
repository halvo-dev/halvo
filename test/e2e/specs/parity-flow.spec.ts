// SPEC-0014 AC-11 (TASK-0138): the parity remainder end to end, after M1
// enrolled the first node. The panel's public URL is localhost and the
// first node's data path 127.0.0.1, so a browser download is cross-site
// (D61); the first node's halvod is a halvo_e2e build whose pulls reach only
// the run's test origin (D39, D76); the second node is the TASK-0110
// docker:dind node (harness/node2.ts). The flows:
//
//   1. D15, D36, D45 (T-R02): an egg's file denylist holds for the owner in
//      the File API (read, write, rename, copy, delete, search, the session
//      exchange) and in SFTP (read, write, rename); the root admin's File
//      API token (dlb) reads a denied file, SFTP stays refused for the admin.
//   2. D13, D39, D76 (T-R01, negative case 1): pulls from the test origin by
//      URL and by header name (reduced to its base name); a plain-http
//      redirect (even within the origin, D76), a redirect to a private and
//      to the metadata address, an unlisted origin, a denied directory and
//      a disabled instance setting are refused, and nothing is left behind.
//   3. D1, D38, D63 (D-LIFE-09): the crash loop of the test server: a crash
//      restarts it, a second crash within 60 s locks it, a manual start
//      clears the lock, and with the policy off a crash leaves it offline;
//      server:crashed carries restart_decision.
//   4. D57 (P-UI-02, P-INFRA-01): chart data: node samples of both nodes and
//      the console's `stats` message.
//   5. D34, D61 (T-R03): the browser downloads through a download session
//      across sites (a form POST with Origin null); the test resumes it with
//      Range requests through the same browser context's cookie jar,
//      replaying the token from history is refused, and the
//      session URL without its cookie, with another user's cookie, another
//      session ID or after the file changed answers the same 404.
//   6. D20, D21, D65 (P-SRV-02): the second node enrolls; tags, the AND
//      filter, auto-deploy onto the only node with every tag, the port range
//      choosing the first node, and no_deployable_node with its reasons.
//
// The flows are independent once their servers exist (their IDs persist in
// the run state, so a failing flow skips no other); one worker runs them in
// file order. Nothing sleeps: every wait polls an observable state.

import { randomBytes } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { components } from "../../../web/api-client/src/schema.ts";
import {
  allPages,
  type ServerActivityEvent,
  sendConsoleLines,
  serverActivityPath,
} from "../harness/activity.ts";
import {
  createServer,
  power,
  readEggFixture,
  waitForInstallDone,
  waitForRuntime,
} from "../harness/eggs.ts";
import {
  type FilesToken,
  filesToken,
  fsFetch,
  getSftpDetails,
  problem,
  q,
  readContent,
  sftpTarget,
} from "../harness/files.ts";
import { expect, login, registerBodySecrets, type Session, test } from "../harness/fixtures.ts";
import { call, ok, refused, userId } from "../harness/network.ts";
import {
  enrollArgvNode2,
  enrollNode2,
  node2Alive,
  node2DaemonPid,
  secondNode,
  startNode2Daemon,
} from "../harness/node2.ts";
import {
  ALLOWED,
  type ConsoleMessage,
  consoleUntil,
  cookieAttributes,
  DENIED,
  DENYLIST,
  denylistEgg,
  exchangeDownloadToken,
  firstNodeDaemon,
  METADATA_TARGET,
  PARITY_HALVOD,
  PRIVATE_TARGET,
  PULL_ROUTES,
  type PullOrigin,
  sessionRequest,
  sha256,
  startPullOrigin,
} from "../harness/parity.ts";

import { eggIdByName } from "../harness/resources.ts";
import {
  type RunState,
  readState,
  registerPlanted,
  registerSecret,
  updateState,
} from "../harness/run-state.ts";
import { sftp } from "../harness/sftp.ts";
import { fileActions, routes, rowAction } from "../harness/ui.ts";

type Server = components["schemas"]["Server"];
type NodeStats = components["schemas"]["NodeStats"];
/** The daemon's FileOperation (contracts/openapi/daemon.yaml), the fields the flow reads. */
interface FileOperation {
  id: string;
  kind: string;
  state: string;
  error_type: string | null;
  target?: string | null;
}

const DENYLIST_EGG = "Halvo test server (denylist)";
const NATIVE_EGG = "halvo-test-server.egg.json";
// Small disk limits: the shared halvo-test disk is tight (disk_reserve_exceeded otherwise).
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 256 };
/** Allocations for auto-deploy: the first node on its loopback alias, the second on its bridge address. */
const NODE1_IP = "127.0.0.2";
const DEPLOY_PORTS = { start: 25640, end: 25649 };
/** Only the first node has allocations here (D21 port_range). */
const NODE1_ONLY_PORTS = { start: 25650, end: 25651 };
const TAG_ALL = "e2e-parity";
const TAG_DIND = "e2e-dind";

// ---------------------------------------------------------------- sessions

let openSessionRef:
  | ((name: string, opts: { access: "privileged" | "nonPrivileged" }) => Promise<Session>)
  | undefined;

test.beforeEach(({ openSession }) => {
  openSessionRef = openSession;
});

async function adminSession(state: RunState, name: string): Promise<Session> {
  if (openSessionRef === undefined) throw new Error("no session factory");
  const s = await openSessionRef(`${name}-admin`, { access: "privileged" });
  await login(s, state.admin, "admin-password");
  return s;
}

async function ownerSession(state: RunState, name: string): Promise<Session> {
  if (openSessionRef === undefined) throw new Error("no session factory");
  const s = await openSessionRef(`${name}-owner`, { access: "nonPrivileged" });
  await login(s, state.owner, "owner-password");
  return s;
}

function node1ID(): string {
  const id = readState().nodeId;
  if (id === undefined) throw new Error("M1 did not enroll the first node");
  return id;
}

// ----------------------------------------------------------------- servers

/** The flow's servers, kept in the run state so a restarted worker finds them. */
async function flowServer(
  admin: Session,
  state: RunState,
  key: "denylist" | "crash",
): Promise<string> {
  const known = readState().parityServers?.[key];
  if (known !== undefined) return known;
  const eggId = key === "denylist" ? await denylistEggId(admin, state) : await nativeEggId(admin);
  const created = await createServer(admin, state.panelURL, {
    name: `e2e-parity-${key}`,
    node_id: node1ID(),
    egg_id: eggId,
    owner_id: await userId(admin.page, state.panelURL, state.owner.email),
    limits: LIMITS,
  });
  const installed = await waitForInstallDone(admin.page, created.id, 180_000);
  expect(installed.server.provisioning, `${key} server provisioning`).toBe("ready");
  updateState((s) => {
    s.parityServers = { ...(s.parityServers ?? {}), [key]: created.id };
  });
  return created.id;
}

/** The native test-server egg M1 imported. */
const nativeEggId = (admin: Session) => eggIdByName(admin.page, "Halvo test server");

/** Imports the native egg with the flow's denylist (once) and returns its ID. */
async function denylistEggId(admin: Session, state: RunState): Promise<string> {
  const list = await ok<{ data: Array<{ id: string; name: string }> }>(
    admin.page,
    state.panelURL,
    "GET",
    "/api/application/eggs?limit=100",
    200,
  );
  const existing = list.data.find((e) => e.name === DENYLIST_EGG);
  if (existing !== undefined) return existing.id;
  const preview = await ok<{ id: string; error_count: number }>(
    admin.page,
    state.panelURL,
    "POST",
    "/api/application/egg-imports",
    201,
    {
      source_kind: "content",
      content: denylistEgg(readEggFixture(NATIVE_EGG), DENYLIST_EGG),
      url: null,
    },
  );
  expect(preview.error_count, "the denylist egg imports without errors").toBe(0);
  const r = await call<{ id: string; definition: { file_denylist: string[] } }>(
    admin.page,
    state.panelURL,
    "POST",
    `/api/application/egg-imports/${preview.id}/confirm`,
    { target_egg_id: null, expected_version: null, definition: null },
  );
  expect([200, 201], `confirm the denylist egg (${r.problem.code ?? ""})`).toContain(r.status);
  expect(r.body?.definition.file_denylist, "the stored denylist").toEqual(DENYLIST);
  return r.body?.id as string;
}

// ------------------------------------------------------------- File API

/**
 * A files.read token that is renewed before its 60 s lifetime ends
 * (internal/panel/servers ReadTokenLifetime): read tokens are short-lived,
 * the flows take longer.
 */
function reader(page: Session["page"], panelURL: string, id: string): () => Promise<FilesToken> {
  let current: { token: FilesToken; at: number } | undefined;
  return async () => {
    if (current === undefined || Date.now() - current.at > 30_000) {
      current = { token: await filesToken(page, panelURL, id, "read"), at: Date.now() };
    }
    return current.token;
  };
}

async function writeFile(
  token: FilesToken,
  path: string,
  body: Buffer | string,
): Promise<Response> {
  return fsFetch(token, `/content?path=${q(path)}&mode=create`, {
    method: "PUT",
    body: new Uint8Array(Buffer.from(body)),
    headers: { "Content-Type": "application/octet-stream" },
  });
}

async function mkdir(token: FilesToken, path: string): Promise<void> {
  const res = await fsFetch(token, "/directories", {
    method: "POST",
    body: JSON.stringify({ path }),
    headers: { "Content-Type": "application/json" },
  });
  expect([201, 409], `mkdir ${path}`).toContain(res.status);
}

async function exists(token: FilesToken, dir: string, name: string): Promise<boolean> {
  const res = await fsFetch(token, `/entries?path=${q(dir)}`);
  expect(res.status, `list ${dir}`).toBe(200);
  const body = (await res.json()) as { entries: Array<{ name: string }> };
  return body.entries.some((e) => e.name === name);
}

/** The flow's files: written once with the admin's token (dlb bypasses the denylist, D36). */
async function seedFiles(adminWrite: FilesToken): Promise<void> {
  for (const dir of ["sub", "private"]) await mkdir(adminWrite, dir);
  for (const path of [...DENIED, ...ALLOWED]) {
    const res = await writeFile(adminWrite, path, `content of ${path}\n`);
    expect([201, 409], `seed ${path} with the admin's dlb token`).toContain(res.status);
  }
}

async function pull(
  token: FilesToken,
  body: {
    url: string;
    directory?: string;
    filename?: string | null;
    use_header_name?: boolean;
    foreground?: boolean;
  },
): Promise<{ status: number; op?: FileOperation; code?: string; detail?: string }> {
  const res = await fsFetch(token, "/pulls", {
    method: "POST",
    body: JSON.stringify({
      directory: ".",
      use_header_name: false,
      foreground: true,
      ...body,
    }),
    headers: { "Content-Type": "application/json" },
  });
  if (res.status === 202) return { status: 202, op: (await res.json()) as FileOperation };
  const refusal = (await res.json().catch(() => ({}))) as { code?: string; detail?: string };
  return { status: res.status, code: refusal.code, detail: refusal.detail };
}

// ===================================================================== 1

// AC: SPEC-0014 AC-11
test("D15, D36, D45: the egg denylist holds in the File API and SFTP; dlb only in the File API", async ({
  run: state,
}) => {
  test.setTimeout(10 * 60_000);
  const admin = await adminSession(state, "denylist");
  const owner = await ownerSession(state, "denylist");
  const id = await flowServer(admin, state, "denylist");
  const adminWrite = await filesToken(admin.page, state.panelURL, id, "write");
  await seedFiles(adminWrite);
  const ownerWrite = await filesToken(owner.page, state.panelURL, id, "write");
  const ownerRead = reader(owner.page, state.panelURL, id);
  // listEntries needs files.read (S-02); the admin's token carries dlb.
  const adminReader = reader(admin.page, state.panelURL, id);

  await test.step("the owner reads the allowed files and the negated public.key", async () => {
    for (const path of ALLOWED) {
      expect((await readContent(await ownerRead(), path)).toString()).toBe(`content of ${path}\n`);
    }
  });

  await test.step("every denied path: read, write, the session exchange → 403 file_denied", async () => {
    for (const path of DENIED) {
      expect(
        await problem(await fsFetch(await ownerRead(), `/content?path=${q(path)}`)),
        `read ${path}`,
      ).toEqual({
        status: 403,
        code: "file_denied",
      });
      const put = await fsFetch(ownerWrite, `/content?path=${q(path)}&mode=replace`, {
        method: "PUT",
        body: new Uint8Array(Buffer.from("overwritten\n")),
        headers: { "Content-Type": "application/octet-stream" },
      });
      expect(await problem(put), `write ${path}`).toEqual({ status: 403, code: "file_denied" });
    }
    // A new file under a denied name or directory is refused too.
    for (const path of ["sub/secret.txt", "private/new.txt", "fresh.key"]) {
      expect(await problem(await writeFile(ownerWrite, path, "x")), `create ${path}`).toEqual({
        status: 403,
        code: "file_denied",
      });
    }
    const fresh = await filesToken(owner.page, state.panelURL, id, "read");
    const exchanged = await exchangeDownloadToken(fresh.base_url, fresh.token, "secret.txt");
    expect({ status: exchanged.status, code: exchanged.code }, "session exchange").toEqual({
      status: 403,
      code: "file_denied",
    });
  });

  await test.step("rename onto or from a denied name, copy and delete of a denied file are refused", async () => {
    const moves = await fsFetch(ownerWrite, "/moves", {
      method: "POST",
      body: JSON.stringify({
        items: [
          { from: "notes.txt", to: "renamed.key" },
          { from: "tls.key", to: "tls.txt" },
          { from: "notes.txt", to: "private/notes2.txt" },
        ],
      }),
      headers: { "Content-Type": "application/json" },
    });
    expect(moves.status).toBe(200);
    const results = ((await moves.json()) as { results: Array<{ error: string | null }> }).results;
    expect(results.map((r) => r.error)).toEqual(["file_denied", "file_denied", "file_denied"]);
    expect(await exists(await ownerRead(), ".", "notes.txt"), "the source stays").toBe(true);

    const copy = await fsFetch(ownerWrite, "/copies", {
      method: "POST",
      body: JSON.stringify({ path: "tls.key" }),
      headers: { "Content-Type": "application/json" },
    });
    expect(await problem(copy), "copy a denied file").toEqual({ status: 403, code: "file_denied" });

    const del = await fsFetch(ownerWrite, "/deletions", {
      method: "POST",
      body: JSON.stringify({ paths: ["secret.txt", "private"] }),
      headers: { "Content-Type": "application/json" },
    });
    expect(del.status).toBe(200);
    const deleted = ((await del.json()) as { results: Array<{ error: string | null }> }).results;
    expect(deleted.map((r) => r.error)).toEqual(["file_denied", "file_denied"]);
    expect(await exists(await adminReader(), ".", "secret.txt"), "the denied file stays").toBe(
      true,
    );
  });

  await test.step("D10: copy names an allowed file '<name> copy<.ext>', then '<name> copy 2<.ext>'", async () => {
    const copies: string[] = [];
    for (let i = 0; i < 2; i++) {
      const res = await fsFetch(ownerWrite, "/copies", {
        method: "POST",
        body: JSON.stringify({ path: "sub/visible.txt" }),
        headers: { "Content-Type": "application/json" },
      });
      expect(res.status, "copy an allowed file").toBe(201);
      copies.push(((await res.json()) as { path: string }).path);
    }
    expect(copies).toEqual(["sub/visible copy.txt", "sub/visible copy 2.txt"]);
  });

  await test.step("D11: search finds names, never a denied path", async () => {
    const res = await fsFetch(await ownerRead(), `/search?root=.&query=${q("txt")}`);
    expect(res.status).toBe(200);
    const found = (
      (await res.json()) as { entries: Array<{ path: string }>; truncated: boolean }
    ).entries
      .map((e) => e.path)
      .sort();
    expect(found).toContain("notes.txt");
    expect(found).toContain("sub/visible.txt");
    for (const path of DENIED) expect(found, `${path} is left out`).not.toContain(path);
    const secret = await fsFetch(await ownerRead(), `/search?root=.&query=${q("secret")}`);
    expect(((await secret.json()) as { entries: unknown[] }).entries, "no denied name").toEqual([]);
    expect(
      await problem(await fsFetch(await ownerRead(), `/search?root=private&query=${q("notes")}`)),
      "a denied root",
    ).toEqual({ status: 403, code: "file_denied" });
  });

  await test.step("D36: the root admin's File API token (dlb) reads a denied file", async () => {
    const adminRead = await filesToken(admin.page, state.panelURL, id, "read");
    expect((await readContent(adminRead, "secret.txt")).toString()).toBe("content of secret.txt\n");
  });

  await test.step("SFTP: the owner cannot read, write or rename onto denied paths; allowed files work", async () => {
    const details = await getSftpDetails(owner.page, id);
    expect(details.status).toBe(200);
    const target = sftpTarget(details.details as NonNullable<typeof details.details>);
    const local = mkdtempSync(join(tmpdir(), "halvo-parity-sftp-"));
    try {
      const upload = join(local, "upload.txt");
      writeFileSync(upload, "sftp upload\n");
      expect(
        (await sftp(target, "owner-password", "get", ["/notes.txt", join(local, "n")])).outcome,
      ).toBe("ok");
      for (const path of DENIED) {
        expect(
          (await sftp(target, "owner-password", "get", [`/${path}`, join(local, "d")])).outcome,
          `sftp get ${path}`,
        ).toBe("operation_failed");
      }
      expect(
        (await sftp(target, "owner-password", "put", ["/other.key", upload])).outcome,
        "put a *.key",
      ).toBe("operation_failed");
      expect(
        (await sftp(target, "owner-password", "rename", ["/notes.txt", "/renamed.key"])).outcome,
        "rename onto a denied name",
      ).toBe("operation_failed");
      expect(
        (await sftp(target, "owner-password", "rename", ["/sub/secret.txt", "/sub/plain.txt"]))
          .outcome,
        "rename a denied file",
      ).toBe("operation_failed");
      expect((await sftp(target, "owner-password", "put", ["/sftp.txt", upload])).outcome).toBe(
        "ok",
      );
      // Positive control: an allowed rename works, so the refusals above
      // are the denylist's and not a broken rename.
      expect(
        (await sftp(target, "owner-password", "rename", ["/sftp.txt", "/sftp-renamed.txt"]))
          .outcome,
        "rename between allowed names",
      ).toBe("ok");
    } finally {
      rmSync(local, { recursive: true, force: true });
    }
    expect(await exists(await adminReader(), ".", "sftp-renamed.txt"), "the renamed file").toBe(
      true,
    );
    expect(await exists(await adminReader(), ".", "sftp.txt"), "the old name is gone").toBe(false);
    expect(
      await exists(await adminReader(), ".", "other.key"),
      "no denied file created over SFTP",
    ).toBe(false);
  });

  await test.step("D36: SFTP never bypasses the denylist, not for the root admin", async () => {
    const details = await getSftpDetails(admin.page, id);
    expect(details.status).toBe(200);
    const target = sftpTarget(details.details as NonNullable<typeof details.details>);
    const local = mkdtempSync(join(tmpdir(), "halvo-parity-sftp-"));
    try {
      expect(
        (await sftp(target, "admin-password", "get", ["/secret.txt", join(local, "s")])).outcome,
      ).toBe("operation_failed");
      expect(
        (await sftp(target, "admin-password", "get", ["/notes.txt", join(local, "n")])).outcome,
      ).toBe("ok");
    } finally {
      rmSync(local, { recursive: true, force: true });
    }
  });
});

// ===================================================================== 2

// AC: SPEC-0014 AC-11
test("D13, D39, D76: pulls from the test origin; redirects to private and metadata addresses are refused", async ({
  run: state,
}) => {
  test.setTimeout(10 * 60_000);
  const origin = state.pullOrigin;
  if (origin === undefined) throw new Error("the global setup reserved no pull origin");
  const admin = await adminSession(state, "pull");
  const owner = await ownerSession(state, "pull");
  const id = await flowServer(admin, state, "denylist");
  const port = Number(new URL(origin).port);
  let server: PullOrigin | undefined;
  try {
    await test.step("the first node runs the halvo_e2e halvod with the run's test origin (D39)", async () => {
      expect(await firstNodeDaemon(state)).toEqual({ exe: PARITY_HALVOD, origins: origin });
    });
    server = await startPullOrigin(port);
    const token = await filesToken(owner.page, state.panelURL, id, "write");
    const read = reader(owner.page, state.panelURL, id);
    await mkdir(token, "pulls");

    await test.step("by URL: the last path segment names the file; the bytes are complete", async () => {
      const r = await pull(token, { url: `${origin}${PULL_ROUTES.byURL}`, directory: "pulls" });
      expect(r.status, `${r.code ?? ""} ${r.detail ?? ""}`).toBe(202);
      expect(r.op?.state).toBe("succeeded");
      expect(r.op?.kind).toBe("pull");
      expect(r.op?.target, "the published path, relative to the root").toBe("pulls/url-named.txt");
      expect(sha256(await readContent(await read(), "pulls/url-named.txt"))).toBe(
        sha256(server?.bodies.byURL as Buffer),
      );
    });

    await test.step("by header: Content-Disposition's name is reduced to its base name", async () => {
      const r = await pull(token, {
        url: `${origin}${PULL_ROUTES.byHeader}`,
        directory: "pulls",
        use_header_name: true,
      });
      expect(r.status, `${r.code ?? ""} ${r.detail ?? ""}`).toBe(202);
      expect(r.op?.state).toBe("succeeded");
      expect(sha256(await readContent(await read(), "pulls/header-named.jar"))).toBe(
        sha256(server?.bodies.byHeader as Buffer),
      );
      for (const dir of [".", "pulls"]) {
        expect(await exists(await read(), dir, "escape"), `no escape directory in ${dir}`).toBe(
          false,
        );
      }
    });

    const before = await entriesOf(await read(), "pulls");
    await test.step("negative case 1: redirects to a private and to the metadata address are refused", async () => {
      for (const [route, name, where] of [
        // D76: redirects stay https-only, also within the listed origin.
        [PULL_ROUTES.redirectSame, "via-redirect.txt", "the same origin over http"],
        [PULL_ROUTES.redirectPrivate, "private.txt", PRIVATE_TARGET],
        [PULL_ROUTES.redirectMetadata, "metadata.txt", METADATA_TARGET],
      ] as const) {
        const r = await pull(token, {
          url: `${origin}${route}`,
          directory: "pulls",
          filename: name,
        });
        expect({ status: r.status, code: r.code }, `redirect to ${where}`).toEqual({
          status: 422,
          code: "pull_target_forbidden",
        });
      }
    });

    await test.step("an unlisted origin (the daemon's own port), a non-http scheme and a denied directory are refused", async () => {
      const own = await pull(token, {
        url: `${state.daemonURL}/api/client/health`,
        directory: "pulls",
        filename: "own.txt",
      });
      expect({ status: own.status, code: own.code }, "the daemon's own port").toEqual({
        status: 422,
        code: "pull_target_forbidden",
      });
      const ftp = await pull(token, {
        url: `ftp://127.0.0.1:${port}/x`,
        directory: "pulls",
        filename: "ftp.txt",
      });
      expect({ status: ftp.status, code: ftp.code }, "an ftp URL").toEqual({
        status: 422,
        code: "validation_failed",
      });
      const denied = await pull(token, {
        url: `${origin}${PULL_ROUTES.byURL}`,
        directory: "private",
      });
      expect({ status: denied.status, code: denied.code }, "into a denied directory").toEqual({
        status: 403,
        code: "file_denied",
      });
      const deniedName = await pull(token, {
        url: `${origin}${PULL_ROUTES.byURL}`,
        directory: "pulls",
        filename: "pulled.key",
      });
      expect({ status: deniedName.status, code: deniedName.code }, "a denied file name").toEqual({
        status: 403,
        code: "file_denied",
      });
    });

    await test.step("no refused pull left a file or a temporary file", async () => {
      expect(await entriesOf(await read(), "pulls")).toEqual(before);
      // The owner cannot list the denied directory at all; the admin's
      // token (dlb) shows that nothing landed there.
      expect(
        await exists(
          await filesToken(admin.page, state.panelURL, id, "read"),
          "private",
          "url-named.txt",
        ),
      ).toBe(false);
    });

    await test.step("D67: with files.pull_enabled off every node refuses pulls with pull_disabled", async () => {
      // A new name per attempt: a pull that lands before the setting does
      // must not turn the next attempt into file_exists.
      let attempt = 0;
      try {
        await ok(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
          values: { "files.pull_enabled": false },
        });
        await expect
          .poll(
            async () => {
              const r = await pull(token, {
                url: `${origin}${PULL_ROUTES.byURL}`,
                directory: "pulls",
                filename: `off-${++attempt}.txt`,
              });
              return `${r.status} ${r.code ?? ""}`;
            },
            {
              message: "NodeSettings.pull_disabled reaches the node",
              timeout: 60_000,
              intervals: [1000, 2000],
            },
          )
          .toBe("409 pull_disabled");
      } finally {
        await ok(admin.page, state.panelURL, "PATCH", "/api/application/settings", 200, {
          values: { "files.pull_enabled": null },
        });
      }
      await expect
        .poll(
          async () =>
            (
              await pull(token, {
                url: `${origin}${PULL_ROUTES.byURL}`,
                directory: "pulls",
                filename: `on-again-${++attempt}.txt`,
              })
            ).status,
          { message: "pulls work again", timeout: 60_000, intervals: [1000, 2000] },
        )
        .toBe(202);
    });

    await test.step("D64, S-13: server:file.pull carries host and path, never the query string", async () => {
      const pullEvents = async () =>
        (
          await allPages<ServerActivityEvent>(
            owner.page,
            state.panelURL,
            serverActivityPath(id, "server:file.pull"),
          )
        ).items;
      // Its own directory: the event is told apart from the earlier pulls'
      // (whose events may still be arriving) by `directory`.
      const queryDir = "pulls-query";
      await mkdir(token, queryDir);
      const planted = `pull-${randomBytes(18).toString("base64url")}`;
      registerPlanted("planted-pull-query", planted);
      const r = await pull(token, {
        url: `${origin}${PULL_ROUTES.byURL}?token=${planted}`,
        directory: queryDir,
        filename: "with-query.txt",
      });
      expect(r.status, `${r.code ?? ""} ${r.detail ?? ""}`).toBe(202);
      let events: ServerActivityEvent[] = [];
      await expect
        .poll(
          async () => {
            events = await pullEvents();
            return events.filter((e) => e.properties.directory === queryDir).length;
          },
          { message: "the query pull's server:file.pull", timeout: 120_000, intervals: [2000] },
        )
        .toBe(1);
      const own = events.find((e) => e.properties.directory === queryDir);
      expect(own?.properties, "host and path, never the query").toEqual({
        directory: queryDir,
        host: "127.0.0.1",
        path: PULL_ROUTES.byURL,
      });
      for (const e of events) {
        const text = JSON.stringify(e.properties);
        expect(text, "no query string").not.toContain("?");
        expect(text, "no query value").not.toContain(planted);
        expect(Object.keys(e.properties).sort()).toEqual(["directory", "host", "path"]);
      }
    });
  } finally {
    await server?.close();
  }
});

async function entriesOf(token: FilesToken, dir: string): Promise<string[]> {
  const res = await fsFetch(token, `/entries?path=${q(dir)}`);
  expect(res.status).toBe(200);
  return ((await res.json()) as { entries: Array<{ name: string }> }).entries
    .map((e) => e.name)
    .sort();
}

// ===================================================================== 3

async function crashFacts(page: Session["page"], id: string) {
  const res = await page.request.get(`/api/client/servers/${id}`);
  expect(res.status()).toBe(200);
  const s = (await res.json()) as Server;
  return {
    runtime: s.runtime_state,
    generation: s.generation,
    pending: s.config_pending_restart,
    locked: s.crash_locked,
    decision: s.last_crash?.decision ?? null,
    at: s.last_crash?.at ?? null,
    exit: s.last_crash?.exit_code ?? null,
  };
}

async function waitCrash(
  page: Session["page"],
  id: string,
  what: string,
  done: (f: Awaited<ReturnType<typeof crashFacts>>) => boolean,
): Promise<Awaited<ReturnType<typeof crashFacts>>> {
  let last: Awaited<ReturnType<typeof crashFacts>> | undefined;
  await expect
    .poll(
      async () => {
        last = await crashFacts(page, id);
        return done(last);
      },
      { message: what, timeout: 120_000, intervals: [500, 1000, 2000] },
    )
    .toBe(true);
  return last as Awaited<ReturnType<typeof crashFacts>>;
}

async function setCrashPolicy(admin: Session, state: RunState, id: string, enabled: boolean) {
  const saved = await ok<{ crash_policy?: { enabled: boolean } }>(
    admin.page,
    state.panelURL,
    "PATCH",
    `/api/application/servers/${id}/details`,
    200,
    { crash_policy: { enabled, clean_exit_is_crash: true } },
  );
  expect(saved.crash_policy?.enabled).toBe(enabled);
}

// AC: SPEC-0014 AC-11
test("D1, D38, D63: the crash loop of the test server; a manual start clears the lock", async ({
  run: state,
}) => {
  test.setTimeout(12 * 60_000);
  const admin = await adminSession(state, "crash");
  const owner = await ownerSession(state, "crash");
  const id = await flowServer(admin, state, "crash");
  const url = state.panelURL;

  // The 60 s window counts from the previous crash of any decision
  // (internal/daemon/server/crash.go decideCrash), so the policy-off case
  // comes last; a policy that is off decides before the window.
  let first: string | null = null;
  await test.step("policy on (the default): a crash restarts the server", async () => {
    await setCrashPolicy(admin, state, id, true);
    expect((await power(owner.page, url, id, "start")).status).toBe(202);
    await waitForRuntime(owner.page, id, "running", 120_000);
    const before = (await crashFacts(owner.page, id)).at;
    await sendConsoleLines(owner.page, url, id, ["crash"], "crash");
    const f = await waitCrash(
      owner.page,
      id,
      "restarted and running again",
      (x) => x.at !== before && x.decision === "restarted" && x.runtime === "running",
    );
    expect(f.exit).toBe(3);
    expect(f.locked).toBe(false);
    first = f.at;
  });

  await test.step("a second crash within 60 s locks it offline (crash loop)", async () => {
    await sendConsoleLines(owner.page, url, id, ["crash"], "crash");
    const f = await waitCrash(
      owner.page,
      id,
      "crash_locked",
      (x) => x.at !== first && x.locked === true && x.runtime === "offline",
    );
    expect(f.decision).toBe("crash_locked");
    expect(Date.parse(f.at as string) - Date.parse(first as unknown as string)).toBeLessThan(
      60_000,
    );
  });

  await test.step("a manual start clears crash_locked", async () => {
    expect((await power(owner.page, url, id, "start")).status).toBe(202);
    await waitCrash(
      owner.page,
      id,
      "running and unlocked",
      (x) => x.runtime === "running" && x.locked === false,
    );
  });

  try {
    await test.step("policy off: a crash leaves the server offline (policy_disabled)", async () => {
      // The daemon reads the policy of its current spec when the crash
      // happens (decideCrash); the PATCH bumps the generation, and the crash
      // waits until the node runs on it (config_pending_restart false). The
      // stop and start only make that barrier deterministic.
      expect((await power(owner.page, url, id, "stop")).status).toBe(202);
      await waitForRuntime(owner.page, id, "offline", 120_000);
      await setCrashPolicy(admin, state, id, false);
      const generation = (await crashFacts(owner.page, id)).generation;
      expect((await power(owner.page, url, id, "start")).status).toBe(202);
      await waitCrash(
        owner.page,
        id,
        `running on generation ${generation}`,
        (x) => x.runtime === "running" && x.generation === generation && x.pending === false,
      );
      const before = (await crashFacts(owner.page, id)).at;
      await sendConsoleLines(owner.page, url, id, ["crash"], "crash");
      const f = await waitCrash(
        owner.page,
        id,
        "policy_disabled",
        (x) => x.at !== before && x.decision === "policy_disabled",
      );
      expect(f.exit).toBe(3);
      expect(f.locked).toBe(false);
      await waitForRuntime(owner.page, id, "offline", 60_000);
    });
  } finally {
    await setCrashPolicy(admin, state, id, true);
  }

  await test.step("server:crashed carries restart_decision (D63), no log lines", async () => {
    await expect
      .poll(
        async () => {
          const { items } = await allPages<ServerActivityEvent>(
            owner.page,
            url,
            serverActivityPath(id, "server:crashed"),
          );
          return items.map((e) => String(e.properties.restart_decision)).sort();
        },
        { message: "three server:crashed events", timeout: 120_000, intervals: [2000] },
      )
      .toEqual(["crash_locked", "policy_disabled", "restarted"]);
    const { items } = await allPages<ServerActivityEvent>(
      owner.page,
      url,
      serverActivityPath(id, "server:crashed"),
    );
    for (const e of items) {
      expect(Object.keys(e.properties).sort()).toEqual(
        ["buffered_line_count", "exit_code", "exit_reason", "restart_decision"].sort(),
      );
    }
  });
});

// ===================================================================== 4

// AC: SPEC-0014 AC-11
test("D57: chart data: node samples of both nodes and the console's stats message", async ({
  run: state,
}) => {
  test.setTimeout(6 * 60_000);
  const admin = await adminSession(state, "charts");
  const owner = await ownerSession(state, "charts");
  const id = await flowServer(admin, state, "crash");

  await test.step("the first node's samples of the last hour (NodeResources fields 8, 9)", async () => {
    await expectNodeSamples(admin, state, node1ID());
  });

  await test.step("the console sends stats every 10 s while attached", async () => {
    const facts = await crashFacts(owner.page, id);
    if (facts.runtime !== "running") {
      expect((await power(owner.page, state.panelURL, id, "start")).status).toBe(202);
      await waitForRuntime(owner.page, id, "running", 120_000);
    }
    // Traffic before the samples: `dial` to an unroutable private address
    // sends SYNs (and resolves the gateway first) through the container's
    // netns.
    const dialed = (m: readonly ConsoleMessage[]) =>
      m.findIndex(
        (x) =>
          x.type === "output" &&
          ((x.lines as string[] | undefined) ?? []).some((l) => /^dial (ok|failed)/.test(l)),
      );
    const messages = await consoleUntil(
      owner.page,
      state.panelURL,
      id,
      (m) => {
        const at = dialed(m);
        return at !== -1 && m.slice(at).filter((x) => x.type === "stats").length >= 2;
      },
      { lines: ["dial 10.255.255.1:9"], timeoutMs: 90_000 },
    );
    const stats = messages.filter((m) => m.type === "stats") as Array<Record<string, number>>;
    const after = messages.slice(dialed(messages)).filter((m) => m.type === "stats") as Array<
      Record<string, number>
    >;
    const last = after[after.length - 1] as Record<string, number>;
    for (const key of [
      "cpu_usage_permille",
      "memory_current_bytes",
      "network_rx_bytes",
      "network_tx_bytes",
      "disk_used_bytes",
    ]) {
      expect(typeof last[key], key).toBe("number");
    }
    expect(last.memory_current_bytes).toBeGreaterThan(0);
    expect(last.network_tx_bytes, "the dial's packets left the netns").toBeGreaterThan(0);
    expect(last.network_rx_bytes, "the gateway's answers reached the netns").toBeGreaterThan(0);
    for (let i = 1; i < stats.length; i++) {
      const [prev, cur] = [
        stats[i - 1] as Record<string, number>,
        stats[i] as Record<string, number>,
      ];
      expect(cur.network_rx_bytes, "cumulative rx").toBeGreaterThanOrEqual(prev.network_rx_bytes);
      expect(cur.network_tx_bytes, "cumulative tx").toBeGreaterThanOrEqual(prev.network_tx_bytes);
    }
    // The test server idles below 1 permille of a core per 10 s window
    // (a short flood included), so its CPU is checked as a field here; the
    // nodes' samples carry load (expectNodeSamples).
    expect(Math.min(...stats.map((x) => x.cpu_usage_permille))).toBeGreaterThanOrEqual(0);
    expect(Date.parse(String(last.sampled_at))).toBeGreaterThan(
      Date.parse(String(stats[0]?.sampled_at)),
    );
  });
});

async function expectNodeSamples(admin: Session, state: RunState, nodeId: string): Promise<void> {
  let stats: NodeStats | undefined;
  await expect
    .poll(
      async () => {
        stats = await ok<NodeStats>(
          admin.page,
          state.panelURL,
          "GET",
          `/api/application/nodes/${nodeId}/stats`,
          200,
        );
        return stats.samples.length;
      },
      { message: `samples of ${nodeId}`, timeout: 150_000, intervals: [2000, 5000] },
    )
    .toBeGreaterThanOrEqual(2);
  const samples = (stats as NodeStats).samples;
  const last = samples[samples.length - 1] as NodeStats["samples"][number];
  expect(last.memory_total_bytes).toBeGreaterThan(0);
  expect(last.memory_available_bytes).toBeLessThanOrEqual(last.memory_total_bytes);
  expect(last.data_capacity_bytes).toBeGreaterThan(0);
  expect(last.cpu_usage_permille).toBeGreaterThanOrEqual(0);
  expect(
    Math.max(...samples.map((x) => x.cpu_usage_permille)),
    "NodeResources.cpu_usage_permille carries load in some sample",
  ).toBeGreaterThan(0);
  expect(Date.parse(last.sampled_at)).toBeGreaterThan(
    Date.parse((samples[0] as typeof last).sampled_at),
  );
}

// ===================================================================== 5

// AC: SPEC-0014 AC-11
// AC: SPEC-0006 AC-73
test("D34, D61: a cross-site download session resumes with Range; a history replay is refused", async ({
  run: state,
}) => {
  test.setTimeout(10 * 60_000);
  expect(new URL(state.panelURL).hostname, "the panel's site").toBe("localhost");
  expect(new URL(state.daemonURL).hostname, "the node's site").toBe("127.0.0.1");
  const admin = await adminSession(state, "session");
  const owner = await ownerSession(state, "session");
  const id = await flowServer(admin, state, "denylist");
  const name = "resume.bin";
  const content = randomBytes(256 * 1024);
  const write = await filesToken(owner.page, state.panelURL, id, "write");
  const put = await fsFetch(write, `/content?path=${q(name)}&mode=replace`, {
    method: "PUT",
    body: new Uint8Array(content),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect([200, 201]).toContain(put.status);

  let sessionURL = "";
  let formBody = "";
  let formAction = "";
  await test.step("the file manager downloads through a session: top-level form POST, 303, cookie", async () => {
    const { page } = owner;
    await page.goto(routes.files(id));
    const posted = page.waitForRequest(
      (r) => r.method() === "POST" && new URL(r.url()).pathname.endsWith("/fs/download-sessions"),
    );
    const download = page.waitForEvent("download");
    await rowAction(page, name, fileActions.download);
    const request = await posted;
    formBody = request.postData() ?? "";
    formAction = request.url();
    const token = new URLSearchParams(formBody).get("token") ?? "";
    registerSecret("files-token", token);
    expect([...new URLSearchParams(formBody).keys()].sort(), "the form body").toEqual([
      "path",
      "token",
    ]);
    expect(new URL(formAction).origin, "the form goes to the node").toBe(
      new URL(state.daemonURL).origin,
    );
    expect(formAction, "no token in the URL").not.toContain(token);
    // The panel sends Referrer-Policy same-origin, so the cross-origin form
    // POST carries Origin null; the daemon admits it only on its form routes.
    expect(
      (await request.allHeaders()).origin,
      "top-level form POST under Referrer-Policy same-origin",
    ).toBe("null");
    const file = await (await download).path();
    expect(sha256(readFileSync(file))).toBe(sha256(content));
    const answer = await request.response();
    expect(answer?.status(), "the exchange answers 303").toBe(303);
    sessionURL = new URL(answer?.headers().location ?? "", formAction).toString();
    expect(sessionURL).toMatch(/\/fs\/download-sessions\/dls_[0-9a-z]{26}$/);
    expect(sessionURL, "no token in the session URL").not.toContain(token);
    const cookie = (await owner.context.cookies()).find((c) => c.name === "__Secure-halvo_dl");
    expect(cookie, "the browser keeps the session cookie for the node").toBeDefined();
    registerSecret("download-session-cookie", cookie?.value ?? "");
    expect(cookie).toMatchObject({
      domain: "127.0.0.1",
      secure: true,
      httpOnly: true,
      sameSite: "Lax",
      path: new URL(sessionURL).pathname,
    });
  });

  await test.step("Range resume, HEAD and If-Range in the browser context (its cookie jar)", async () => {
    // owner.context.request shares the browser context's cookies: the
    // host-only __Secure-halvo_dl cookie goes out only because its domain
    // and Path match the session URL (no Cookie header is set here).
    const jar = owner.context.request;
    const head = await jar.fetch(sessionURL, { method: "HEAD" });
    expect(head.status()).toBe(200);
    expect(head.headers()["accept-ranges"]).toBe("bytes");
    expect(Number(head.headers()["content-length"])).toBe(content.length);
    const etag = head.headers().etag ?? "";
    expect(etag).not.toBe("");
    const from = 100_000;
    const part = await jar.get(sessionURL, { headers: { Range: `bytes=${from}-` } });
    expect(part.status()).toBe(206);
    expect(part.headers()["content-range"]).toBe(
      `bytes ${from}-${content.length - 1}/${content.length}`,
    );
    expect(Buffer.from(await part.body()).equals(content.subarray(from)), "the resumed tail").toBe(
      true,
    );
    const same = await jar.get(sessionURL, { headers: { Range: "bytes=0-9", "If-Range": etag } });
    expect(same.status(), "If-Range with the current ETag keeps the range").toBe(206);
    const other = await jar.get(sessionURL, {
      headers: { Range: "bytes=0-9", "If-Range": '"stale"' },
    });
    expect(other.status(), "another If-Range answers the full body").toBe(200);
    expect((await other.body()).length).toBe(content.length);
    const multi = await jar.get(sessionURL, { headers: { Range: "bytes=0-9,20-29" } });
    expect(multi.status(), "several ranges answer the full body").toBe(200);
    // No status check on another session URL here: its 404 cannot tell a
    // cookie left off by Path from a wrong session. The cookie's Path is
    // asserted on the cookie itself (Path = this session's URL, above), and
    // the uniform 404s below cover other sessions with a cookie.
  });

  await test.step("a replay of the form from history is refused: the token was single use", async () => {
    // As the browser would resend it: a top-level form POST with Origin null.
    const res = await fetch(formAction, {
      method: "POST",
      redirect: "manual",
      headers: { "Content-Type": "application/x-www-form-urlencoded", Origin: "null" },
      body: formBody,
    });
    expect(await problem(res)).toEqual({ status: 401, code: "token_invalid" });
  });

  await test.step("every refusal is the same 404 download_session_invalid (no oracle)", async () => {
    const uniform = { status: 404, code: "download_session_invalid" };
    const noCookie = await sessionRequest(sessionURL, undefined, {
      headers: { Range: "bytes=0-9" },
    });
    expect(
      { status: noCookie.status, code: noCookie.code },
      "the URL from history without its cookie",
    ).toEqual(uniform);

    const adminRead = await filesToken(admin.page, state.panelURL, id, "read");
    const theirs = await exchangeDownloadToken(adminRead.base_url, adminRead.token, name);
    expect(theirs.status).toBe(303);
    const foreign = await sessionRequest(sessionURL, theirs.cookie, {
      headers: { Range: "bytes=0-9" },
    });
    expect({ status: foreign.status, code: foreign.code }, "another user's cookie").toEqual(
      uniform,
    );

    const mine = await filesToken(owner.page, state.panelURL, id, "read");
    const fresh = await exchangeDownloadToken(mine.base_url, mine.token, name);
    expect(fresh.status).toBe(303);
    expect(
      cookieAttributes(fresh.setCookie ?? "")
        .get("samesite")
        ?.toLowerCase(),
    ).toBe("lax");
    const otherId = (fresh.url as string).replace(
      /[^/]+$/,
      `dls_${randomBytes(13).toString("hex")}`,
    );
    const wrong = await sessionRequest(otherId, fresh.cookie, { headers: { Range: "bytes=0-9" } });
    expect({ status: wrong.status, code: wrong.code }, "another session ID").toEqual(uniform);
    const good = await sessionRequest(fresh.url as string, fresh.cookie, {
      headers: { Range: "bytes=0-9" },
    });
    expect(good.status, "the fresh session itself works").toBe(206);

    const replaced = await fsFetch(write, `/content?path=${q(name)}&mode=replace`, {
      method: "PUT",
      body: new Uint8Array(randomBytes(1024)),
      headers: { "Content-Type": "application/octet-stream" },
    });
    expect(replaced.status).toBe(200);
    const changed = await sessionRequest(fresh.url as string, fresh.cookie, {
      headers: { Range: "bytes=0-9" },
    });
    expect({ status: changed.status, code: changed.code }, "after the file changed").toEqual(
      uniform,
    );
    const head = await sessionRequest(fresh.url as string, fresh.cookie, { method: "HEAD" });
    expect(head.status, "HEAD after the file changed").toBe(404);
  });
});

// ===================================================================== 6

async function setTags(admin: Session, state: RunState, nodeId: string, tags: string[]) {
  // NodeSettingsUpdate requires the four node settings; the current ones are
  // sent back unchanged with the tags (D20).
  const node = await ok<{ settings: Record<string, number | null> }>(
    admin.page,
    state.panelURL,
    "GET",
    `/api/application/nodes/${nodeId}`,
    200,
  );
  const keep = Object.fromEntries(
    [
      "disk_overallocation_percent",
      "memory_overallocation_percent",
      "reserved_shared_cores",
      "memory_reserve_mib",
    ].map((k) => [k, node.settings[k] ?? null]),
  );
  const saved = await ok<{ tags?: string[] }>(
    admin.page,
    state.panelURL,
    "PATCH",
    `/api/application/nodes/${nodeId}`,
    200,
    { ...keep, tags },
  );
  expect([...(saved.tags ?? [])].sort()).toEqual([...tags].sort());
}

async function nodeIdsWithTags(admin: Session, state: RunState, tags: string[]): Promise<string[]> {
  const list = await ok<{ data: Array<{ id: string }> }>(
    admin.page,
    state.panelURL,
    "GET",
    `/api/application/nodes?tags=${tags.join(",")}&limit=100`,
    200,
  );
  return list.data.map((n) => n.id).sort();
}

// AC: SPEC-0014 AC-11
test("D20, D21, D65: auto-deploy by tags with two nodes", async ({ run: state }) => {
  test.setTimeout(15 * 60_000);
  const n = secondNode(readState());
  const admin = await adminSession(state, "deploy");
  let node2 = readState().secondNode?.nodeId;

  await test.step("the second node enrolls from docker:dind and comes online", async () => {
    if (node2 !== undefined) return;
    const res = await admin.page.request.post("/api/application/nodes", {
      headers: { Origin: state.panelURL },
      data: { name: "e2e-parity-node-2", public_url: n.publicURL },
    });
    const body = (await res.json()) as components["schemas"]["NodeCreated"];
    registerBodySecrets(body);
    expect(res.status(), "create the second node").toBe(201);
    const nodeId = body.node.id;
    await enrollNode2(n, enrollArgvNode2(body.enrollment.command, state.panelURL, n.dirs.state));
    startNode2Daemon(state, n);
    updateState((s) => {
      if (s.secondNode !== undefined) s.secondNode.nodeId = nodeId;
    });
    node2 = nodeId;
    // `docker exec` starts halvod a moment later: wait for its process
    // before a missing one counts as an exit (node2Alive).
    await expect
      .poll(() => node2DaemonPid(n), { message: "halvod runs in the second node", timeout: 30_000 })
      .not.toBeUndefined();
    await expect
      .poll(
        async () => {
          await node2Alive(n);
          const r = await call<{ status: string }>(
            admin.page,
            state.panelURL,
            "GET",
            `/api/application/nodes/${nodeId}`,
          );
          return r.body?.status;
        },
        { message: "the second node online", timeout: 180_000, intervals: [1000, 2000] },
      )
      .toBe("online");
  });
  const node1 = node1ID();
  const second = node2 as string;

  await test.step("allocations on both nodes", async () => {
    for (const [node, ip, ports] of [
      [
        node1,
        NODE1_IP,
        [
          `${DEPLOY_PORTS.start}-${DEPLOY_PORTS.end}`,
          `${NODE1_ONLY_PORTS.start}-${NODE1_ONLY_PORTS.end}`,
        ],
      ],
      [second, n.net.address, [`${DEPLOY_PORTS.start}-${DEPLOY_PORTS.end}`]],
    ] as const) {
      const r = await call(
        admin.page,
        state.panelURL,
        "POST",
        `/api/application/nodes/${node}/allocations`,
        {
          ip,
          ports,
          alias: null,
        },
      );
      expect([201, 409], `allocations on ${node} (${r.problem.code ?? ""})`).toContain(r.status);
    }
  });

  await test.step("D20: tags and the AND filter", async () => {
    await setTags(admin, state, node1, [TAG_ALL]);
    await setTags(admin, state, second, [TAG_ALL, TAG_DIND]);
    expect(await nodeIdsWithTags(admin, state, [TAG_ALL])).toEqual([node1, second].sort());
    expect(await nodeIdsWithTags(admin, state, [TAG_ALL, TAG_DIND])).toEqual([second]);
    expect(
      await refused(admin.page, state.panelURL, "PATCH", `/api/application/nodes/${node1}`, {
        disk_overallocation_percent: null,
        memory_overallocation_percent: null,
        reserved_shared_cores: null,
        memory_reserve_mib: null,
        tags: ["Upper"],
      }),
    ).toMatchObject({
      status: 422,
      code: "validation_failed",
    });
  });

  const owner = await userId(admin.page, state.panelURL, state.owner.email);
  const eggId = await nativeEggId(admin);
  const base = { egg: "egg_id", egg_id: eggId, owner_id: owner, limits: LIMITS };

  await test.step("D21: deploy onto the only node with every tag; it installs there", async () => {
    const created = await ok<{ id: string }>(
      admin.page,
      state.panelURL,
      "POST",
      "/api/application/servers",
      201,
      {
        ...base,
        name: "e2e-parity-deploy-dind",
        deploy: { tags: [TAG_ALL, TAG_DIND], port_range: DEPLOY_PORTS },
      },
    );
    const installed = await waitForInstallDone(admin.page, created.id, 300_000);
    expect(installed.server.provisioning).toBe("ready");
    const view = await ok<{
      server: { node_id: string; primary_allocation?: { ip: string; port: number } | null };
    }>(admin.page, state.panelURL, "GET", `/api/application/servers/${created.id}`, 200);
    expect(view.server.node_id, "placed on the second node").toBe(second);
    const primary = view.server.primary_allocation;
    expect(primary?.ip, "an allocation of the second node").toBe(n.net.address);
    expect(primary?.port, "inside the port range").toBeGreaterThanOrEqual(DEPLOY_PORTS.start);
    expect(primary?.port, "inside the port range").toBeLessThanOrEqual(DEPLOY_PORTS.end);
  });

  await test.step("D21: the port range leaves only the first node", async () => {
    const created = await ok<{ id: string }>(
      admin.page,
      state.panelURL,
      "POST",
      "/api/application/servers",
      201,
      {
        ...base,
        name: "e2e-parity-deploy-range",
        deploy: { tags: [TAG_ALL], port_range: NODE1_ONLY_PORTS },
      },
    );
    const view = await ok<{
      server: { node_id: string; primary_allocation?: { ip: string; port: number } | null };
    }>(admin.page, state.panelURL, "GET", `/api/application/servers/${created.id}`, 200);
    expect(view.server.node_id, "placed on the first node").toBe(node1);
    expect(view.server.primary_allocation?.port, "inside the port range").toBeGreaterThanOrEqual(
      NODE1_ONLY_PORTS.start,
    );
    expect(view.server.primary_allocation?.port, "inside the port range").toBeLessThanOrEqual(
      NODE1_ONLY_PORTS.end,
    );
  });

  await test.step("D21, D65: no candidate → 422 no_deployable_node with reasons for tagged nodes only", async () => {
    const res = await admin.page.request.post("/api/application/servers", {
      headers: { Origin: state.panelURL },
      data: {
        ...base,
        name: "e2e-parity-deploy-none",
        deploy: { tags: [TAG_DIND], port_range: NODE1_ONLY_PORTS },
      },
    });
    const body = (await res.json()) as {
      code?: string;
      deploy_rejections?: Array<{ node_id: string; reason: string }>;
    };
    expect({ status: res.status(), code: body.code }).toEqual({
      status: 422,
      code: "no_deployable_node",
    });
    expect(body.deploy_rejections, "only the tagged node, with its reason").toEqual([
      { node_id: second, reason: "allocation_unavailable" },
    ]);
    const nowhere = await admin.page.request.post("/api/application/servers", {
      headers: { Origin: state.panelURL },
      data: {
        ...base,
        name: "e2e-parity-deploy-nowhere",
        deploy: { tags: [TAG_ALL, "e2e-nowhere"] },
      },
    });
    expect(nowhere.status()).toBe(422);
    expect(
      ((await nowhere.json()) as { deploy_rejections?: unknown[] }).deploy_rejections,
      "no node carries every tag",
    ).toEqual([]);
    expect(
      await refused(admin.page, state.panelURL, "POST", "/api/application/servers", {
        ...base,
        name: "e2e-parity-deploy-both",
        node_id: node1,
        deploy: { tags: [TAG_ALL] },
      }),
      "node_id and deploy together",
    ).toMatchObject({ status: 422, code: "validation_failed" });
  });

  await test.step("D57: the second node reports samples too", async () => {
    await expectNodeSamples(admin, state, second);
  });
});
