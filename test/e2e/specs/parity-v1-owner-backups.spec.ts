// TASK-0609: backups of a server owner on the real panel and daemon, on the
// node's own disk (kind node_local).
//
// What only the real stack shows: a download that breaks off goes on from
// the same byte and the pieces make the file whose checksum the panel shows,
// and "delete all" removes the snapshots from the node or, with one locked
// backup, none of them. Create, restore, the gateways and the revocation of
// a running download are backups-flow.spec.ts and auth-revocation.spec.ts.

import { createHash, randomBytes } from "node:crypto";
import { join } from "node:path";
import { gunzipSync } from "node:zlib";
import {
  admitBackupOperation,
  type Backup,
  backupPath,
  type DownloadGrant,
  waitForBackup,
} from "../harness/backups.ts";
import { filesToken, fsFetch, q } from "../harness/files.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { ok } from "../harness/network.ts";
import { rootArgv } from "../harness/node.ts";
import { capture } from "../harness/proc.ts";
import { readState, registerSecret } from "../harness/run-state.ts";
import {
  adminSession,
  answer,
  cleanUp,
  nodeId,
  ownerSession,
  readyServer,
  type Schemas,
  url,
} from "../tools/parity-v1/stack.ts";

const made: string[] = [];
const sha256 = (data: Uint8Array) => createHash("sha256").update(data).digest("hex");

/** Backups of the node go to its own disk; keeps a target that exists already. */
async function useNodeDisk(admin: Session): Promise<void> {
  const targets = await ok<Schemas["BackupTargetList"]>(
    admin.page,
    url(),
    "GET",
    "/api/application/backup-targets",
    200,
  );
  const target =
    targets.data.find((t) => t.kind === "node_local") ??
    (await ok<Schemas["BackupTarget"]>(
      admin.page,
      url(),
      "POST",
      "/api/application/backup-targets",
      201,
      { name: "E2E owner parity", kind: "node_local" },
    ));
  await bindTarget(admin, target.id);
}

/** Where the backups of the node's servers go; null is the state M1 leaves. */
async function bindTarget(admin: Session, target: string | null): Promise<void> {
  const bound = await admin.page.request.put(`/api/application/nodes/${nodeId()}/backup-target`, {
    headers: { Origin: url() },
    data: { target_id: target },
  });
  expect(bound.status(), `bind the backup target ${target}`).toBe(200);
}

async function backUp(owner: Session, server: string, name: string): Promise<Backup> {
  const { id } = await admitBackupOperation<Backup>(
    owner.page,
    url(),
    "POST",
    backupPath(server),
    { name },
    202,
    120_000,
  );
  return await waitForBackup(owner.page, url(), server, id);
}

/** The snapshot files (named by their IDs) that lie below the node's backup directory. */
async function snapshotsOnNode(ids: readonly string[]): Promise<string[]> {
  const state = readState();
  const [program, argv] = rootArgv(state.node, "find", [
    join(state.daemonDirs.root, "backups"), // --backups-dir (daemonRunArgs)
    "-type",
    "f",
    "-path",
    "*/snapshots/*",
  ]);
  const out = await capture(program, argv, {
    log: "owner-backups.log",
    timeoutMs: 60_000,
  });
  const names = new Set(out.split("\n").map((line) => line.slice(line.lastIndexOf("/") + 1)));
  return ids.filter((id) => names.has(id));
}

const snapshotId = (b: Backup): string => {
  if (b.snapshot_id === null) throw new Error(`backup ${b.id} has no snapshot`);
  return b.snapshot_id;
};

interface DownloadSession {
  url: string;
  cookie: string;
}

/** Exchanges the grant's one-time token for a session, as the browser's form POST does. */
async function openDownload(grant: DownloadGrant): Promise<DownloadSession> {
  const target = grant.url as string;
  const res = await fetch(target, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ token: grant.token as string }),
    redirect: "manual",
    signal: AbortSignal.timeout(30_000),
  });
  expect(res.status, "a resumable grant answers with a session").toBe(303);
  const cookie = (res.headers.getSetCookie()[0] ?? "").split(";")[0] as string;
  registerSecret("download-session-cookie", cookie.slice(cookie.indexOf("=") + 1));
  return {
    url: new URL(res.headers.get("location") ?? "", target).toString(),
    cookie,
  };
}

const request = (
  session: DownloadSession,
  headers: Record<string, string> = {},
  method: "GET" | "HEAD" = "GET",
) =>
  fetch(session.url, {
    method,
    headers: { Cookie: session.cookie, ...headers },
    signal: AbortSignal.timeout(60_000),
  });

/** Reads at least `bytes` of a download and then drops the connection. */
async function breakOffAfter(res: Response, bytes: number): Promise<Buffer> {
  const reader = (res.body as ReadableStream<Uint8Array>).getReader();
  const chunks: Uint8Array[] = [];
  let got = 0;
  while (got < bytes) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    got += value.byteLength;
  }
  await reader.cancel();
  return Buffer.concat(chunks);
}

/** How many backups a server may make in ten minutes; null is the default, 2. */
const throttle = (admin: Session, value: number | null) =>
  ok(admin.page, url(), "PATCH", "/api/application/settings", 200, {
    values: { "backups.throttle_limit": value },
  });

test.beforeAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-backups-target");
  await useNodeDisk(admin);
  await throttle(admin, 10);
});

test.afterAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-backups-clean");
  await throttle(admin, null);
  await cleanUp(admin, { servers: made });
  await bindTarget(admin, null);
});

// Task: TASK-0771 AC-04
// AC: SPEC-0006 AC-73
test("a broken-off download goes on where it stopped and has the shown checksum", async ({
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const admin = await adminSession(openSession, "owner-backups-resume-admin");
  const owner = await ownerSession(openSession, "owner-backups-resume");
  const id = await readyServer(admin, "parity-backups-resume", {
    backup_limit: 2,
  });
  made.push(id);
  // Random data does not compress, so the archive is larger than any buffer
  // between the daemon's file and this client.
  const world = randomBytes(24 * 1024 * 1024);
  const written = await fsFetch(
    await filesToken(owner.page, url(), id, "write"),
    `/content?path=${q("world.bin")}&mode=create`,
    {
      method: "PUT",
      headers: { "Content-Type": "application/octet-stream" },
      body: new Uint8Array(world),
    },
  );
  expect(written.status).toBe(201);
  const backup = await backUp(owner, id, "Resume me");

  const grant = await test.step("the panel names the size and the checksum", async () => {
    const first = await admitBackupOperation<DownloadGrant>(
      owner.page,
      url(),
      "POST",
      `${backupPath(id, backup.id)}/download`,
      undefined,
      202,
      60_000,
    );
    let latest = first;
    await expect
      .poll(
        async () => {
          latest = await ok<DownloadGrant>(
            owner.page,
            url(),
            "GET",
            `${backupPath(id, backup.id)}/downloads/${first.download_id}`,
            200,
          );
          if (latest.token !== null) registerSecret("backup-download-token", latest.token);
          return latest.state;
        },
        {
          message: "the download is prepared",
          timeout: 120_000,
          intervals: [250, 500, 1000],
        },
      )
      .toBe("ready");
    expect(latest).toMatchObject({
      resumable: true,
      sha256: expect.stringMatching(/^\w{64}$/),
    });
    return latest;
  });
  const size = grant.size_bytes as number;
  expect(size).toBeGreaterThan(world.byteLength);

  const session = await openDownload(grant);
  const head = await request(session, {}, "HEAD");
  const etag = head.headers.get("etag") ?? "";
  await test.step("HEAD tells size, ETag and digest without a body", async () => {
    expect(head.status).toBe(200);
    expect(head.headers.get("content-length")).toBe(String(size));
    expect(head.headers.get("accept-ranges")).toBe("bytes");
    expect(etag).toMatch(/^"[^"]+"$/);
    expect(head.headers.get("repr-digest")).toBe(
      `sha-256=:${Buffer.from(grant.sha256 as string, "hex").toString("base64")}:`,
    );
    expect((await head.arrayBuffer()).byteLength).toBe(0);
  });

  let downloaded = "";
  await test.step("the pieces before and after the break make the whole file", async () => {
    const start = await breakOffAfter(await request(session), 1024 * 1024);
    expect(start.byteLength, "the first download broke off").toBeLessThan(size);
    const rest = await request(session, {
      Range: `bytes=${start.byteLength}-`,
      "If-Range": etag,
    });
    expect(rest.status).toBe(206);
    expect(rest.headers.get("content-range")).toBe(`bytes ${start.byteLength}-${size - 1}/${size}`);
    const whole = Buffer.concat([start, Buffer.from(await rest.arrayBuffer())]);
    expect(whole.byteLength).toBe(size);
    downloaded = sha256(whole);
    expect(downloaded).toBe(grant.sha256);
    // The archive is a tar of the server's files: the file is in it as it was.
    expect(gunzipSync(whole).includes(world), "world.bin is in the archive").toBe(true);
  });

  await test.step("a file that changed meanwhile is sent in full, a range past its end is not", async () => {
    const changed = await request(session, {
      Range: "bytes=10-19",
      "If-Range": '"another"',
    });
    expect(changed.status).toBe(200);
    expect(changed.headers.get("content-length")).toBe(String(size));
    await changed.body?.cancel();
    const past = await request(session, { Range: `bytes=${size}-` });
    expect(past.status).toBe(416);
    expect(past.headers.get("content-range")).toBe(`bytes */${size}`);
    await past.body?.cancel();
  });

  await test.step("the backup's own page shows the same checksum", async () => {
    await expect
      .poll(
        async () =>
          (await ok<Backup>(owner.page, url(), "GET", backupPath(id, backup.id), 200))
            .archive_sha256,
        {
          message: "archive_sha256 of the backup",
          timeout: 60_000,
          intervals: [250, 500, 1000],
        },
      )
      .toBe(grant.sha256);
    await owner.page.goto(`/servers/${id}/backups`);
    await owner.page.getByRole("button", { name: "Details of Resume me" }).click();
    const shown = owner.page.locator("[data-checksum=file]");
    await expect(shown.getByText(downloaded, { exact: true })).toBeVisible();
    await expect(
      shown.getByRole("button", { name: "Copy the checksum of the download file" }),
    ).toBeVisible();
  });
});

test("delete all removes every backup from the node, or none while one is locked", async ({
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const admin = await adminSession(openSession, "owner-backups-all-admin");
  const owner = await ownerSession(openSession, "owner-backups-all");
  const id = await readyServer(admin, "parity-backups-all", {
    backup_limit: 3,
  });
  made.push(id);
  const backups: Backup[] = [];
  for (const name of ["One", "Two", "Three"]) {
    const res = await fsFetch(
      await filesToken(owner.page, url(), id, "write"),
      `/content?path=${q(`${name}.txt`)}&mode=create`,
      {
        method: "PUT",
        headers: { "Content-Type": "application/octet-stream" },
        body: `${name}\n`,
      },
    );
    expect(res.status).toBe(201);
    backups.push(await backUp(owner, id, name));
  }
  const snapshots = backups.map(snapshotId);
  expect(await snapshotsOnNode(snapshots), "all three lie on the node").toEqual(snapshots);

  const lockTwo = (locked: boolean) =>
    ok<Backup>(owner.page, url(), "PATCH", backupPath(id, backups[1]?.id), 200, { locked });
  const list = async () =>
    (await ok<Schemas["BackupList"]>(owner.page, url(), "GET", backupPath(id), 200)).data;

  await test.step("one locked backup refuses the whole batch", async () => {
    await lockTwo(true);
    await expect
      .poll(async () => await answer(owner, "DELETE", backupPath(id)), {
        message: "the repository is free, the locked backup refuses",
        timeout: 120_000,
        intervals: [250, 500, 1000],
      })
      .toEqual({ status: 409, code: "backup_locked" });
    expect((await list()).map((b) => b.deletion_state)).toEqual([null, null, null]);
    expect(await snapshotsOnNode(snapshots)).toEqual(snapshots);
  });

  await test.step("unlocked, all go: from the list and from the node's disk", async () => {
    await lockTwo(false);
    await admitBackupOperation(
      owner.page,
      url(),
      "DELETE",
      backupPath(id),
      undefined,
      202,
      120_000,
    );
    await expect
      .poll(async () => (await list()).length, {
        message: "the list is empty",
        timeout: 180_000,
        intervals: [500, 1000, 2000],
      })
      .toBe(0);
    expect(await snapshotsOnNode(snapshots)).toEqual([]);
  });

  await test.step("the slots are free again", async () => {
    expect((await backUp(owner, id, "Afterwards")).state).toBe("succeeded");
  });
});
