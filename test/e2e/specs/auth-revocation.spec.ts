// SPEC-0009 AC-16, D41 part (TASK-0089): ending a session or deleting an API
// key ends the data-path tokens issued under it, also those already in use:
// a running console WebSocket, a file download and a backup download.
//
// - revoke-others (D11, D41): the victim session holds all three; another
//   session of the same account in sudo mode revokes the others. The three
//   end within 5 s of the response (the RevokeUser path of S-03, bounded as
//   SPEC-0003 AC-46), the victim's cookie is dead, the acting session lives
//   on a rotated ID.
// - API-key deletion (D16, D41, LockForIssueKey): the three are issued on
//   requests with the key (Bearer, from the runner's process); deleting the
//   key (sudo) ends them within 5 s and the key is 401 token_invalid at once.
//
// The streams are held by not reading past their first chunk. The file
// download is a 256 MiB file of random bytes (the size of SPEC-0003 AC-46 in
// m3-files.spec.ts, far more than the buffers on the path hold); the backup
// of the 64 MiB payload is throttled to 1 MiB/s on the node as in
// backups-flow.spec.ts. Right before the revocation each download must
// still deliver a chunk and the console must still be open; afterwards the
// console's close carries `session_revoked`, and only then are the
// downloads drained (a complete body is no evidence; see expectAllEnded).
// The console socket is the runner's own (harness/activity.ts
// holdConsoleToken). Console, files and backup tokens and the API key are
// registered as secrets.

import { randomBytes } from "node:crypto";
import type { components } from "../../../web/api-client/src/schema.ts";
import { type HeldConsole, holdConsole, holdConsoleToken } from "../harness/activity.ts";
import {
  apiOK,
  authAccount,
  authPasswordLabel,
  authState,
  bearer,
  type ConsoleToken,
  createAccountKey,
  type FilesTokenBody,
  type HeldStream,
  holdStream,
  loginAs,
  ownedServer,
  type SessionsRevoked,
  sudoPassword,
  within,
} from "../harness/auth.ts";
import {
  admitBackupOperation,
  type Backup,
  BackupOperationFailure,
  backupPath,
  type DownloadGrant,
  downloadBackup,
  retryBusyOperation,
  waitForBackup,
} from "../harness/backups.ts";
import { waitForRuntime } from "../harness/eggs.ts";
import { downloadForm, type FilesToken, filesToken, fsFetch, q } from "../harness/files.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import { call, powerAction } from "../harness/network.ts";
import { readState, registerSecret } from "../harness/run-state.ts";

test.describe.configure({ mode: "serial" });

/** S-03 as SPEC-0003 AC-46: held data-path sessions end within 5 s. */
const REVOCATION_BOUND_MS = 5_000;
const HANG_GUARD_MS = 30_000;
/** The backed-up payload; its download is throttled, so 64 MiB is held. */
const PAYLOAD_BYTES = 64 * 1024 * 1024;
const PAYLOAD = "d41-payload.bin";
/** The unthrottled file download: more than the buffers on the path hold. */
const LARGE_FILE_BYTES = 256 * 1024 * 1024;
const LARGE_FILE = "d41-large.bin";
/**
 * How long a download waits out 409 backup_repository_busy (SPEC-0006 D113).
 * The fixture's backup is often the first of a node_local repository made in
 * this run; its follow-up management command held the repository for 44 s
 * once on a loaded host (load average above 20), past the usual 30 s.
 */
const ADMISSION_TIMEOUT_MS = 120_000;
const account = authAccount("keys");
const password = authPasswordLabel("keys");

type NodeSettingsUpdate = components["schemas"]["NodeSettingsUpdate"];
const downloadLimit = (kib: number): NodeSettingsUpdate => ({
  disk_overallocation_percent: null,
  memory_overallocation_percent: null,
  reserved_shared_cores: null,
  memory_reserve_mib: null,
  backup_download_limit_kib: kib,
});

interface Fixture {
  serverId: string;
  backupId: string;
}

/** The server, its payload file and one backup of it, made once per run. */
let fixture: Fixture | undefined;

async function revocationFixture(admin: Session, owner: Session): Promise<Fixture> {
  if (fixture !== undefined) return fixture;
  const url = readState().panelURL;
  const node = readState().nodeId as string;
  const serverId = await ownedServer(
    admin,
    account,
    `e2e-auth-d41-${randomBytes(3).toString("hex")}`,
    { backupLimit: 2 },
  );
  expect(await powerAction(owner.page, url, serverId, "start")).toMatchObject({ status: 202 });
  await waitForRuntime(owner.page, serverId, "running", 120_000);
  const write = await filesToken(owner.page, url, serverId, "write");
  const put = await fsFetch(write, `/content?path=${q(PAYLOAD)}&mode=create`, {
    method: "PUT",
    body: new Uint8Array(randomBytes(PAYLOAD_BYTES)),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect(put.status, "write the payload").toBe(201);
  const targets = await apiOK<components["schemas"]["BackupTargetList"]>(
    admin.page,
    url,
    "GET",
    "/api/application/backup-targets",
    200,
  );
  const target =
    targets.data.find((t) => t.kind === "node_local") ??
    (await apiOK<components["schemas"]["BackupTarget"]>(
      admin.page,
      url,
      "POST",
      "/api/application/backup-targets",
      201,
      { name: "E2E auth D41", kind: "node_local" },
    ));
  await apiOK(admin.page, url, "PUT", `/api/application/nodes/${node}/backup-target`, 200, {
    target_id: target.id,
  });
  const row = await admitBackupOperation<Backup>(owner.page, url, "POST", backupPath(serverId), {
    name: "E2E auth D41",
  });
  const saved = await waitForBackup(owner.page, url, serverId, row.id);
  // Written after the backup, so the backup stays the 64 MiB payload.
  const writeLarge = await filesToken(owner.page, url, serverId, "write");
  const large = await fsFetch(writeLarge, `/content?path=${q(LARGE_FILE)}&mode=create`, {
    method: "PUT",
    body: new Uint8Array(randomBytes(LARGE_FILE_BYTES)),
    headers: { "Content-Type": "application/octet-stream" },
  });
  expect(large.status, "write the large file").toBe(201);
  fixture = { serverId, backupId: saved.id };
  return fixture;
}

/** Polls a backup download grant until it is ready; `get` reads it with the issuing credential. */
/**
 * A prepared backup download. A preparation that lost to an exclusive
 * repository job (SPEC-0006 D113, `backup_repository_busy`) is requested
 * once more (harness/backups.ts retryBusyOperation); any other failure fails.
 */
async function readyGrant(
  start: () => Promise<DownloadGrant>,
  get: (id: string) => Promise<DownloadGrant>,
): Promise<DownloadGrant> {
  return retryBusyOperation(async () => {
    const initial = await start();
    let grant = initial;
    await expect
      .poll(
        async () => {
          grant = await get(initial.download_id);
          if (grant.token !== null) registerSecret("backup-download-token", grant.token);
          return grant.state;
        },
        { message: "backup download preparation", timeout: 120_000, intervals: [250, 500, 1000] },
      )
      .not.toBe("preparing");
    if (grant.state === "failed") throw new BackupOperationFailure("download", grant.error_type);
    expect(grant.state, `download ${grant.error_type ?? ""}`).toBe("ready");
    return grant;
  });
}

interface Held {
  console: HeldConsole;
  /** Set once the console socket closed (to prove it was open at the revocation). */
  consoleClosed: () => boolean;
  file: HeldStream;
  backup: HeldStream;
}

async function holdAll(
  consoleSocket: HeldConsole,
  files: FilesToken,
  grant: DownloadGrant,
): Promise<Held> {
  await within(consoleSocket.ready, HANG_GUARD_MS, "console auth_ok");
  let closed = false;
  void consoleSocket.closed.then(() => {
    closed = true;
  });
  const download = await downloadForm(files, LARGE_FILE);
  expect(download.status, "file download").toBe(200);
  const backup = await downloadBackup(grant, AbortSignal.timeout(5 * 60_000));
  expect(backup.status, "backup download").toBe(200);
  return {
    console: consoleSocket,
    consoleClosed: () => closed,
    file: await holdStream(download),
    backup: await holdStream(backup),
  };
}

/**
 * Right before the revocation: the console has not closed and both downloads
 * still deliver, so an earlier end cannot pass for a revocation.
 */
async function expectAllAlive(held: Held): Promise<void> {
  expect(held.consoleClosed(), "the console is open right before the revocation").toBe(false);
  await held.file.expectAlive("the file download");
  await held.backup.expectAlive("the backup download");
}

async function expectAllEnded(held: Held, revokedAt: number): Promise<void> {
  // The console's close comes from the daemon's registry scan, which closes
  // every session of the revoked credential at once (raise-then-scan,
  // internal/daemon/revocation). Only then are the downloads drained: each
  // reads what the buffers hold and must see the stream end. Draining before
  // that let a full-speed local read take a whole unthrottled body while the
  // revocation was still on its way to the node.
  const closed = await within(held.console.closed, HANG_GUARD_MS, "the console's close");
  const [file, backup] = [held.file.drain(), held.backup.drain()];
  expect(closed.at - revokedAt, "console close after the revocation (ms)").toBeLessThanOrEqual(
    REVOCATION_BOUND_MS,
  );
  expect(closed.errorCode, "the daemon names the reason").toBe("session_revoked");
  for (const [what, ended, size] of [
    ["file download", file, LARGE_FILE_BYTES],
    ["backup download", backup, PAYLOAD_BYTES],
  ] as const) {
    const end = await within(ended, HANG_GUARD_MS, `the ${what}'s end`);
    expect(end.at - revokedAt, `${what} end after the revocation (ms)`).toBeLessThanOrEqual(
      REVOCATION_BOUND_MS,
    );
    expect(end.bytes, `a complete ${what} is no evidence of revocation`).toBeLessThan(size);
  }
}

async function throttled<T>(admin: Session, fn: () => Promise<T>): Promise<T> {
  const url = readState().panelURL;
  const node = readState().nodeId as string;
  await apiOK(admin.page, url, "PATCH", `/api/application/nodes/${node}`, 200, downloadLimit(1024));
  try {
    return await fn();
  } finally {
    await apiOK(admin.page, url, "PATCH", `/api/application/nodes/${node}`, 200, downloadLimit(0));
  }
}

// AC: SPEC-0009 AC-16
test("AC-16 (D41): revoke-others ends a running console, a file download and a backup download", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("auth-d41-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const victim = await openSession("auth-d41-victim", { access: "nonPrivileged" });
  await loginAs(victim, account, password, "authenticated");
  const { serverId, backupId } = await revocationFixture(admin, victim);

  await throttled(admin, async () => {
    // First, because the export is written at the node's download limit: that
    // takes longer than a files token lives.
    const grant = await readyGrant(
      () =>
        admitBackupOperation<DownloadGrant>(
          victim.page,
          url,
          "POST",
          `${backupPath(serverId, backupId)}/download`,
          undefined,
          202,
          ADMISSION_TIMEOUT_MS,
        ),
      (id) =>
        apiOK<DownloadGrant>(
          victim.page,
          url,
          "GET",
          `${backupPath(serverId, backupId)}/downloads/${id}`,
          200,
        ),
    );
    const held = await holdAll(
      await holdConsole(victim.page, url, serverId),
      await filesToken(victim.page, url, serverId, "read"),
      grant,
    );

    const actor = await openSession("auth-d41-actor", { access: "nonPrivileged" });
    await loginAs(actor, account, password, "authenticated");
    await sudoPassword(actor, password);
    await expectAllAlive(held);
    const revoked = await apiOK<SessionsRevoked>(
      actor.page,
      url,
      "POST",
      "/api/client/account/sessions/revoke-others",
      200,
    );
    const revokedAt = Date.now();
    expect(revoked.revoked, "the victim's session at least").toBeGreaterThanOrEqual(1);
    await actor.captureSessionCookie(); // re-stamped on a rotated ID (D41, D62)
    await expectAllEnded(held, revokedAt);
    expect(await authState(victim.page), "the victim's session is gone").toBe("none");
    expect(await authState(actor.page), "the acting session lives on").toBe("authenticated");
  });
});

// AC: SPEC-0009 AC-16
test("AC-16 (D41): deleting the issuing API key ends its console, file download and backup download", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(10 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("auth-key-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const s = await openSession("auth-key-owner", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");
  const { serverId, backupId } = await revocationFixture(admin, s);
  expect(
    (await call(s.page, url, "POST", "/api/client/account/api-keys", { description: "E2E D41" }))
      .problem,
    "D9, T-A02: creating an API key needs sudo",
  ).toMatchObject({ status: 403, code: "sudo_required" });
  await sudoPassword(s, password);
  const key = await createAccountKey(s, { description: "E2E D41" });

  await throttled(admin, async () => {
    // First, as above: the console and files tokens live a minute.
    const grant = await readyGrant(
      async () => {
        // As admitBackupOperation for the session: an exclusive repository
        // job (SPEC-0006 D113, 409 backup_repository_busy) is waited out.
        let r: Awaited<ReturnType<typeof bearer<DownloadGrant>>> | undefined;
        await expect
          .poll(
            async () => {
              r = await bearer<DownloadGrant>(
                key.key,
                "POST",
                `${backupPath(serverId, backupId)}/download`,
              );
              return r.status === 409 && r.code === "backup_repository_busy";
            },
            {
              message: "repository admits the key's download",
              timeout: ADMISSION_TIMEOUT_MS,
              intervals: [100, 250, 500],
            },
          )
          .toBe(false);
        expect(r?.status, `backup download with the key (${r?.code ?? ""})`).toBe(202);
        return r?.body as DownloadGrant;
      },
      async (id) => {
        const r = await bearer<DownloadGrant>(
          key.key,
          "GET",
          `${backupPath(serverId, backupId)}/downloads/${id}`,
        );
        expect(r.status).toBe(200);
        return r.body as DownloadGrant;
      },
    );
    const consoleGrant = await bearer<ConsoleToken>(
      key.key,
      "POST",
      `/api/client/servers/${serverId}/console-token`,
    );
    expect(consoleGrant.status, `console-token with the key (${consoleGrant.code ?? ""})`).toBe(
      200,
    );
    const files = await bearer<FilesTokenBody>(
      key.key,
      "POST",
      `/api/client/servers/${serverId}/files-token`,
      { access: "read" },
    );
    expect(files.status, `files-token with the key (${files.code ?? ""})`).toBe(200);
    registerSecret("files-token", (files.body as FilesTokenBody).token);
    const held = await holdAll(
      holdConsoleToken(consoleGrant.body as ConsoleToken, url),
      files.body as FilesToken,
      grant,
    );

    await expectAllAlive(held);
    await apiOK(s.page, url, "DELETE", `/api/client/account/api-keys/${key.id}`, 204);
    const revokedAt = Date.now();
    await expectAllEnded(held, revokedAt);
    await s.captureSessionCookie(); // the acting session is re-stamped (D41)
    const after = await bearer(key.key, "GET", "/api/client/servers");
    expect(after, "D20: the key ends at the next request").toMatchObject({
      status: 401,
      code: "token_invalid",
    });
    expect(await authState(s.page), "the deleting session lives on").toBe("authenticated");
  });
});
