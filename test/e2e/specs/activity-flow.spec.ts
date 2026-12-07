// SPEC-0008 AC-15, webhook and activity part, and AC-23's end-to-end scan
// (TASK-0075).
//
// - A **global** webhook on a loopback receiver (harness/webhookreceiver.ts,
//   node:http): refused while `webhooks.allow_private_network` is off, saved
//   once it is on; a server webhook to loopback stays refused (D22, T-W01).
//   The secret is shown once (43 characters of base64url, D59).
// - Signatures (D25, D46 (6), D50, D59): the test send and every delivery
//   verify with the shown secret over `timestamp + "." + body`; after a
//   rotation the next attempt signs with kid 2 and the old secret fails.
// - D23: a webhook whose endpoint answers 500 is deactivated after 50 failed
//   deliveries in a row (`consecutive_failures`), each tried once (a 500 is
//   final), and gets nothing afterwards.
// - D10, D-SFTP-06: an SFTP upload of 50 files in one session yields
//   `server:sftp.write` events whose `file_count` sums to 50 in at most 2
//   events (a minute boundary may split the aggregate), reported by the node.
// - D39, D54 (AC-23, end-to-end part): a password that is not a hidden
//   variable and a URL with a token go through the console, then the server
//   crashes; `server:console.command` holds only `length` and `source`,
//   `server:crashed` only `exit_code`, `exit_reason` and
//   `buffered_line_count`; neither planted value is in any API response,
//   outbox or event row, webhook delivery or artifact (artifacts.spec.ts and
//   the teardown scan for them without redacting them).
// - Audit visibility and retention bounds (D4, D8, D20): the admin audit log
//   lists admin events and is 403 for an owner; retention settings outside
//   their bounds are refused.
// - The signed `server:backup.complete` delivery of a manual backup
//   (recorded by the backups module, TASK-0072).

import { randomBytes } from "node:crypto";
import {
  ACCOUNT_ACTIVITY,
  type ActivityEvent,
  adminActivityPath,
  allPages,
  fileCountSum,
  patchSettings,
  plantedIn,
  queryRows,
  SCANNED_TABLES,
  type ServerActivityEvent,
  sendConsoleLines,
  serverActivityPath,
  tableRowsQuery,
  type Webhook,
  type WebhookCreated,
  type WebhookDelivery,
  type WebhookTestResult,
} from "../harness/activity.ts";
import {
  admitBackupOperation,
  type Backup,
  backupPath,
  waitForBackup,
} from "../harness/backups.ts";
import { createServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import { ok, powerAction, refused, userId } from "../harness/network.ts";
import { scanTree } from "../harness/redact.ts";
import { eggIdByName } from "../harness/resources.ts";
import {
  LOGS_DIR,
  readPlanted,
  readState,
  registerPlanted,
  registerSecret,
  secretValue,
} from "../harness/run-state.ts";
import { sftpOK } from "../harness/sftp.ts";
import {
  header,
  type ReceivedRequest,
  startWebhookReceiver,
  verifySignature,
  type WebhookReceiver,
} from "../harness/webhookreceiver.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER_NAME = "e2e-activity";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
const WEBHOOKS = "/api/application/webhooks";
/** D23: failed deliveries in a row that deactivate a webhook. */
const DEACTIVATE_AFTER = 50;
/** D10: files uploaded in one SFTP session. */
const SFTP_FILES = 50;
/** The dispatcher polls every second and runs at least every 10 s (dispatch.go). */
const DELIVERY_TIMEOUT_MS = 90_000;
/** D10: an aggregate becomes an event after its minute, then rides the next batch. */
const NODE_EVENT_TIMEOUT_MS = 3 * 60_000;
const SUBSCRIBED = [
  "admin:settings.update",
  "server:sftp.write",
  "server:console.command",
  "server:crashed",
  "server:backup.complete",
];

const nonce = () => randomBytes(4).toString("hex");
const OK_PATH = `/ok/${nonce()}`;
const FAIL_PATH = `/fail/${nonce()}`;

let receiver: WebhookReceiver;
const shared: { serverId?: string; webhookId?: string; secretLabel?: string } = {};

test.beforeAll(async () => {
  receiver = await startWebhookReceiver("webhook-receiver.log");
});
test.afterAll(async () => {
  await receiver?.close();
});

function fromFlow<K extends keyof typeof shared>(key: K): NonNullable<(typeof shared)[K]> {
  const value = shared[key];
  if (value === undefined) throw new Error(`${key} is missing: the setup step failed`);
  return value as NonNullable<(typeof shared)[K]>;
}

const nowSeconds = () => Math.floor(Date.now() / 1000);
const event = (r: ReceivedRequest) => header(r, "X-Halvo-Event");
const at = (path: string) => (r: ReceivedRequest) => r.path === path;

/** Asserts the D59 headers of one delivery and its signature with the current secret. */
function expectSigned(r: ReceivedRequest, kid: number): void {
  expect(header(r, "Content-Type")).toBe("application/json");
  expect(header(r, "X-Halvo-Delivery")).toMatch(/^whd_[0-9a-z]{26}$/);
  // Freshness against the receive time, not the assertion time (polls may be minutes later).
  expect(verifySignature(r, secretValue(fromFlow("secretLabel")), Math.floor(r.at / 1000))).toEqual(
    {
      ok: true,
      kid,
      timestamp: Number(header(r, "X-Halvo-Timestamp")),
    },
  );
}

async function adminSession(
  openSession: (n: string, o: { access: "privileged" }) => Promise<Session>,
  name: string,
) {
  const admin = await openSession(name, { access: "privileged" });
  await login(admin, readState().admin, "admin-password");
  return admin;
}

// AC: SPEC-0008 AC-15
test("setup: a running server of the owner and a global webhook on the loopback receiver", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const node = readState().nodeId;
  if (node === undefined) throw new Error("M1 did not enroll the node");
  const admin = await adminSession(openSession, "activity-setup-admin");
  const owner = await openSession("activity-setup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  await test.step("a running server of the owner", async () => {
    const body = {
      name: SERVER_NAME,
      node_id: node,
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
      // SPEC-0006 D18: a backup slot for the (pending) backup.complete step.
      backup_limit: 2,
    };
    const { id } = await createServer(admin, url, body);
    await waitForInstallDone(admin.page, id, 120_000);
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
    shared.serverId = id;
  });
  const serverId = fromFlow("serverId");

  const create = {
    name: "E2E receiver",
    type: "regular" as const,
    endpoint: receiver.url(OK_PATH),
    events: SUBSCRIBED,
  };
  await test.step("D22: a loopback endpoint is refused while the private network is off", async () => {
    expect(await refused(admin.page, url, "POST", WEBHOOKS, create)).toMatchObject({
      status: 422,
      code: "webhook_endpoint_refused",
    });
  });

  await test.step("with webhooks.allow_private_network the global webhook is saved", async () => {
    await patchSettings(admin.page, url, { "webhooks.allow_private_network": true });
    const created = await ok<WebhookCreated>(admin.page, url, "POST", WEBHOOKS, 201, create);
    registerSecret("webhook-secret", created.secret);
    shared.secretLabel = "webhook-secret";
    shared.webhookId = created.id;
    expect(created).toMatchObject({
      scope: "global",
      server_id: null,
      active: true,
      secret_version: 1,
    });
    expect(created.id).toMatch(/^whk_[0-9a-z]{26}$/);
    expect(created.secret, "D59: 32 bytes as unpadded base64url").toMatch(/^[A-Za-z0-9_-]{43}$/);
    // D42: the endpoint's path is masked on every read.
    expect(created.endpoint_display.includes(OK_PATH)).toBe(false);
    const read = await ok<Webhook>(admin.page, url, "GET", `${WEBHOOKS}/${created.id}`, 200);
    expect(JSON.stringify(read).includes(created.secret), "D25: the secret is shown once").toBe(
      false,
    );
    expect(read.endpoint_display.includes(OK_PATH)).toBe(false);
  });

  await test.step("T-W01: a server webhook never reaches a private address", async () => {
    expect(
      await refused(owner.page, url, "POST", `/api/client/servers/${serverId}/webhooks`, {
        ...create,
        events: ["server:sftp.write"],
      }),
    ).toMatchObject({ status: 422, code: "webhook_endpoint_refused" });
  });
});

// AC: SPEC-0008 AC-15
test("D26, D50, D59: the test send is signed; a rotation signs the next attempt with kid 2", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const id = fromFlow("webhookId");
  const admin = await adminSession(openSession, "activity-test-admin");

  const send = async (kid: number) => {
    const before = receiver.requests.length;
    const result = await ok<WebhookTestResult>(
      admin.page,
      url,
      "POST",
      `${WEBHOOKS}/${id}/test`,
      200,
    );
    expect(result).toMatchObject({ status_code: 204, error_type: null, secret_version: kid });
    const got = await receiver.waitFor(
      (r) => receiver.requests.indexOf(r) >= before && event(r) === "halvo:webhook.test",
      15_000,
      "for the test send",
    );
    expect(got.path).toBe(OK_PATH);
    expectSigned(got, kid);
    return got;
  };

  const first = await test.step("the test send verifies with the shown secret (kid 1)", () =>
    send(1));
  const oldSecret = secretValue("webhook-secret");

  await test.step("rotate → kid 2; the old secret no longer verifies", async () => {
    const rotated = await ok<WebhookCreated>(
      admin.page,
      url,
      "POST",
      `${WEBHOOKS}/${id}/rotate-secret`,
      200,
    );
    registerSecret("webhook-secret", rotated.secret);
    expect(rotated.secret_version).toBe(2);
    expect(rotated.secret).not.toBe(oldSecret);
    shared.secretLabel = "webhook-secret#2";
    expect(secretValue("webhook-secret#2")).toBe(rotated.secret);
    const second = await send(2);
    expect(header(second, "X-Halvo-Delivery"), "D59: a fresh whd_ per test send").not.toBe(
      header(first, "X-Halvo-Delivery"),
    );
    expect(verifySignature(second, oldSecret, nowSeconds())).toEqual({
      ok: false,
      reason: "mismatch",
    });
  });
});

// AC: SPEC-0008 AC-15
test("D4, D8, D20: audit visibility and retention bounds", async ({ run: state, openSession }) => {
  const url = state.panelURL;
  const admin = await adminSession(openSession, "activity-audit-admin");
  const owner = await openSession("activity-audit-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  await test.step("the admin audit log lists the webhook and settings events", async () => {
    const created = await ok<{ data: ActivityEvent[] }>(
      admin.page,
      url,
      "GET",
      adminActivityPath({ event: "admin:webhook.create" }),
      200,
    );
    expect(
      created.data.some((e) => e.subjects.some((s) => s.id === fromFlow("webhookId"))),
      "admin:webhook.create names the webhook",
    ).toBe(true);
    const rotated = await ok<{ data: ActivityEvent[] }>(
      admin.page,
      url,
      "GET",
      adminActivityPath({ event: "admin:webhook.rotate-secret" }),
      200,
    );
    expect(rotated.data[0]?.properties).toEqual({ secret_version: 2 });
  });

  await test.step("an owner gets 403 on the audit log; its own account log has its sign-in", async () => {
    expect(await refused(owner.page, url, "GET", adminActivityPath())).toMatchObject({
      status: 403,
      code: "forbidden",
    });
    const own = await ok<{ data: ActivityEvent[] }>(owner.page, url, "GET", ACCOUNT_ACTIVITY, 200);
    expect(own.data.map((e) => e.event)).toContain("auth:login");
    expect(
      own.data.some((e) => e.event.startsWith("admin:")),
      "no admin events in an account log",
    ).toBe(false);
  });

  await test.step("retention outside its bounds is refused; 30 days is the floor (D8, T-B11)", async () => {
    for (const values of [
      { "activity.retention_days": 29 },
      { "activity.retention_days": 3651 },
      { "webhooks.retention_days": 0 },
      { "webhooks.retention_days": 366 },
    ]) {
      expect(
        await refused(admin.page, url, "PATCH", "/api/application/settings", { values }),
      ).toMatchObject({
        status: 422,
        code: "setting_invalid",
      });
    }
    const saved = await patchSettings(admin.page, url, { "activity.retention_days": 30 });
    expect(saved.find((s) => s.key === "activity.retention_days")?.value).toBe(30);
    await patchSettings(admin.page, url, { "activity.retention_days": null });
  });
});

// AC: SPEC-0008 AC-15
test("D23: a delivery is signed; 50 failed deliveries deactivate a webhook", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const admin = await adminSession(openSession, "activity-deliveries-admin");
  const failing = await ok<WebhookCreated>(admin.page, url, "POST", WEBHOOKS, 201, {
    name: "E2E failing receiver",
    type: "regular",
    endpoint: receiver.url(FAIL_PATH),
    events: ["admin:settings.update"],
  });
  registerSecret("webhook-secret-failing", failing.secret);
  const failed = () => receiver.requests.filter(at(FAIL_PATH)).length;

  await test.step(`${DEACTIVATE_AFTER} settings updates → ${DEACTIVATE_AFTER} final failures`, async () => {
    for (let i = 0; i < DEACTIVATE_AFTER; i++) {
      // Alternating values, so every update changes the key (default true → false → true …).
      await patchSettings(admin.page, url, { "mail.notify.reinstall_finished": i % 2 === 1 });
    }
    let read: Webhook | undefined;
    await expect
      .poll(
        async () => {
          read = await ok<Webhook>(admin.page, url, "GET", `${WEBHOOKS}/${failing.id}`, 200);
          return read.active;
        },
        {
          message: "the failing webhook is deactivated",
          timeout: 4 * 60_000,
          intervals: [1000, 2000],
        },
      )
      .toBe(false);
    expect(read?.deactivated_reason).toBe("consecutive_failures");
    expect(failed(), "D23/D67: a 400 is final, one attempt per delivery").toBe(DEACTIVATE_AFTER);
    const log = await allPages<WebhookDelivery>(
      admin.page,
      url,
      `${WEBHOOKS}/${failing.id}/deliveries?limit=100`,
    );
    expect(log.items).toHaveLength(DEACTIVATE_AFTER);
    for (const d of log.items) {
      expect(d).toMatchObject({
        event: "admin:settings.update",
        state: "failed",
        status_code: 400,
        attempts: 1,
      });
    }
  });

  await test.step("the deactivated webhook gets nothing; the active one gets the event, signed", async () => {
    const before = receiver.requests.length;
    // The last of the 50 updates set true; this one changes it again.
    await patchSettings(admin.page, url, { "mail.notify.reinstall_finished": false });
    const got = await receiver.waitFor(
      (r) =>
        receiver.requests.indexOf(r) >= before &&
        r.path === OK_PATH &&
        event(r) === "admin:settings.update",
      DELIVERY_TIMEOUT_MS,
      "admin:settings.update after the deactivation",
    );
    expectSigned(got, 2);
    const body = JSON.parse(got.body.toString("utf8")) as Record<string, unknown>;
    expect(Object.keys(body).sort(), "D24: the regular payload").toEqual(
      ["actor", "event", "occurred_at", "properties", "server", "subjects"].sort(),
    );
    expect(body).toMatchObject({
      event: "admin:settings.update",
      actor: { kind: "user" },
      server: null,
      properties: { changed: ["mail.notify.reinstall_finished"] },
    });
    expect((body.actor as { id: string }).id).toMatch(/^usr_/);
    expect(failed(), "nothing for a deactivated webhook").toBe(DEACTIVATE_AFTER);
    // D23: deliveries are written in the event's transaction, so the event
    // above either wrote one for the deactivated webhook or never will.
    const failedLog = await allPages<WebhookDelivery>(
      admin.page,
      url,
      `${WEBHOOKS}/${failing.id}/deliveries?limit=100`,
    );
    expect(failedLog.items, "no delivery row for a deactivated webhook").toHaveLength(
      DEACTIVATE_AFTER,
    );
    const rows = await queryRows(
      state,
      `SELECT count(*) FROM webhooks.deliveries WHERE webhook_id = '${failing.id.replace(/[^0-9a-z_]/g, "")}'`,
    );
    expect(rows, "webhooks.deliveries rows of the deactivated webhook").toEqual([
      String(DEACTIVATE_AFTER),
    ]);
    const log = await ok<{ data: WebhookDelivery[] }>(
      admin.page,
      url,
      "GET",
      `${WEBHOOKS}/${fromFlow("webhookId")}/deliveries?limit=5`,
      200,
    );
    expect(
      log.data.some((d) => d.state === "sent" && d.status_code === 204 && d.secret_version === 2),
    ).toBe(true);
    await patchSettings(admin.page, url, { "mail.notify.reinstall_finished": null });
  });
});

// AC: SPEC-0008 AC-15
test("AC-15, D10: 50 files over SFTP → server:sftp.write file_count sums to 50 in at most 2 events", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const id = fromFlow("serverId");
  const owner = await openSession("activity-sftp-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const sftp = await getSftpDetails(owner.page, id);
  expect(sftp.status, "the owner's SFTP details").toBe(200);
  const target = sftpTarget(sftp.details as SftpDetails);

  await test.step(`one SFTP session uploads ${SFTP_FILES} files`, async () => {
    const lines = await sftpOK(target, "owner-password", "fill-many", [
      ".",
      String(SFTP_FILES),
      "64",
    ]);
    expect(lines.filter((l) => l.startsWith("sha256 "))).toHaveLength(SFTP_FILES);
    expect(lines.at(-1)).toBe("ok");
  });

  let events: ServerActivityEvent[] = [];
  await test.step("the node's aggregate reaches the server activity", async () => {
    await expect
      .poll(
        async () => {
          events = (
            await allPages<ServerActivityEvent>(
              owner.page,
              url,
              serverActivityPath(id, "server:sftp.write"),
            )
          ).items;
          return fileCountSum(events);
        },
        {
          message: "file_count of server:sftp.write",
          timeout: NODE_EVENT_TIMEOUT_MS,
          intervals: [2000, 5000],
        },
      )
      .toBeGreaterThanOrEqual(SFTP_FILES);
    expect(fileCountSum(events)).toBe(SFTP_FILES);
    expect(events.length, "D10: per user, server and minute").toBeLessThanOrEqual(2);
    for (const e of events) {
      expect(e.reported_by_node).toBe(true);
      // D4 server projection: the owner, never a global usr_ ID.
      expect(e.actor.kind).toBe("user");
      expect(String(e.actor.id)).not.toMatch(/^usr_/);
      // D10, D53: up to 20 sample paths, each a file of this upload.
      const paths = e.properties.paths ?? [];
      expect(paths.length).toBeGreaterThan(0);
      expect(paths.length).toBeLessThanOrEqual(20);
      for (const p of paths) expect(p).toMatch(/file-\d{3}\.bin$/);
    }
  });

  await test.step("the global webhook gets the same aggregates, signed", async () => {
    let deliveries: ReceivedRequest[] = [];
    await expect
      .poll(
        () => {
          deliveries = receiver.requests.filter(
            (r) => r.path === OK_PATH && event(r) === "server:sftp.write",
          );
          return deliveries.reduce(
            (n, r) =>
              n +
              Number(
                (JSON.parse(r.body.toString("utf8")) as { properties: { file_count?: number } })
                  .properties.file_count ?? 0,
              ),
            0,
          );
        },
        {
          message: "server:sftp.write deliveries",
          timeout: DELIVERY_TIMEOUT_MS,
          intervals: [1000],
        },
      )
      .toBe(SFTP_FILES);
    for (const r of deliveries) expectSigned(r, 2);
    const body = JSON.parse((deliveries[0] as ReceivedRequest).body.toString("utf8")) as {
      server: { id: string } | null;
    };
    expect(body.server?.id).toBe(id);
  });
});

test("AC-23, D39, D54: console and crash record metadata only; the planted values are nowhere", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const id = fromFlow("serverId");
  const admin = await adminSession(openSession, "activity-d39-admin");
  const owner = await openSession("activity-d39-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  const password = `Pw-${randomBytes(18).toString("base64url")}`;
  const token = randomBytes(24).toString("base64url");
  const tokenURL = `https://hooks.example.test/notify?token=${token}`;
  registerPlanted("planted-password", password);
  registerPlanted("planted-token", token);
  registerPlanted("planted-token-url", tokenURL);
  const line = `login admin ${password} ${tokenURL}`;

  await test.step("the line, then crash, over a console socket of the test runner", async () => {
    // Not from the browser: Playwright's HAR keeps a page's WebSocket frames,
    // which would put the planted values into an artifact (harness/activity.ts).
    await sendConsoleLines(owner.page, url, id, [line, "crash"], "crash");
  });

  let events: ServerActivityEvent[] = [];
  await test.step("server:console.command has length and source; server:crashed exit metadata", async () => {
    const find = () => ({
      command: events.find(
        (e) => e.event === "server:console.command" && e.properties.length === line.length,
      ),
      crashed: events.find((e) => e.event === "server:crashed"),
    });
    await expect
      .poll(
        async () => {
          events = (await allPages<ServerActivityEvent>(owner.page, url, serverActivityPath(id)))
            .items;
          const f = find();
          return f.command !== undefined && f.crashed !== undefined;
        },
        {
          message: "console and crash events from the node",
          timeout: NODE_EVENT_TIMEOUT_MS,
          intervals: [2000],
        },
      )
      .toBe(true);
    const { command, crashed } = find();
    expect(command?.properties, "D39: no line, only its length and source").toEqual({
      length: line.length,
      source: "websocket",
    });
    expect(command?.reported_by_node).toBe(true);
    // SPEC-0014 D63 (TASK-0132): the crash event also carries the restart
    // decision; the default crash policy restarts the first crash.
    expect(Object.keys(crashed?.properties ?? {}).sort(), "D54: exit metadata only").toEqual(
      ["buffered_line_count", "exit_code", "exit_reason", "restart_decision"].sort(),
    );
    expect(crashed?.properties.restart_decision).toBe("restarted");
    expect(crashed?.properties.exit_code).toBe(3);
    expect(Number(crashed?.properties.buffered_line_count)).toBeGreaterThan(0);
    await receiver.waitFor(
      (r) => r.path === OK_PATH && event(r) === "server:crashed",
      DELIVERY_TIMEOUT_MS,
      "server:crashed",
    );
  });

  await test.step("no API response, outbox row, event row or webhook delivery holds a planted value", async () => {
    const planted = readPlanted();
    expect(planted.map((p) => p.label).sort()).toEqual([
      "planted-password",
      "planted-token",
      "planted-token-url",
    ]);
    const texts: Array<[string, string]> = [];
    const add = (where: string, list: string[]) => {
      for (const t of list) texts.push([where, t]);
    };
    add("server activity (owner)", (await allPages(owner.page, url, serverActivityPath(id))).texts);
    add("account activity (owner)", (await allPages(owner.page, url, ACCOUNT_ACTIVITY)).texts);
    add("admin activity", (await allPages(admin.page, url, adminActivityPath())).texts);
    add(
      "webhook delivery log",
      (await allPages(admin.page, url, `${WEBHOOKS}/${fromFlow("webhookId")}/deliveries?limit=100`))
        .texts,
    );
    add(
      "received webhook requests",
      receiver.requests.map((r) => `${JSON.stringify(r.headers)}\n${r.body.toString("utf8")}`),
    );
    for (const table of SCANNED_TABLES) {
      const rows = await queryRows(state, tableRowsQuery(table));
      if (table === "activity.events")
        expect(rows.length, "the event rows were read").toBeGreaterThan(0);
      add(table, rows);
    }
    const found = texts.flatMap(([where, t]) =>
      plantedIn(t, planted).map((label) => `${label} in ${where}`),
    );
    expect(found).toEqual([]);
    // The product logs so far; artifacts.spec.ts and the teardown scan every artifact again.
    expect(scanTree(LOGS_DIR, planted).map((f) => `${f.label} in logs/${f.where}`)).toEqual([]);
  });
});

// AC: SPEC-0008 AC-15
test("AC-15: the global webhook gets a signed server:backup.complete", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const id = fromFlow("serverId");
  const node = readState().nodeId as string;
  const admin = await adminSession(openSession, "activity-backup-admin");
  const owner = await openSession("activity-backup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");
  const target = await ok<{ id: string }>(
    admin.page,
    url,
    "POST",
    "/api/application/backup-targets",
    201,
    {
      name: "E2E activity",
      kind: "node_local",
    },
  );
  const bound = await admin.page.request.put(`/api/application/nodes/${node}/backup-target`, {
    headers: { Origin: url },
    data: { target_id: target.id },
  });
  expect(bound.status(), "bind the node-local target").toBe(200);
  const row = await admitBackupOperation<Backup>(owner.page, url, "POST", backupPath(id), {
    name: "E2E activity",
  });
  const saved = await waitForBackup(owner.page, url, id, row.id);
  const got = await receiver.waitFor(
    (r) => r.path === OK_PATH && event(r) === "server:backup.complete",
    DELIVERY_TIMEOUT_MS,
    "server:backup.complete",
  );
  expectSigned(got, 2);
  const body = JSON.parse(got.body.toString("utf8")) as {
    server: { id: string } | null;
    subjects: Array<{ type: string; id: string }>;
  };
  expect(body.server?.id).toBe(id);
  expect(body.subjects).toEqual(expect.arrayContaining([{ type: "backup", id: saved.id }]));
});
