// TASK-0610: daemon settings that the node cannot apply.
//
// What only the real stack shows: the kernel refuses a port that another
// program holds, the reason reaches the panel, and nothing of the request
// stays behind: the other values, the listener and an open SFTP session are
// as before. The next correct change works and outlives the daemon. Changes
// that apply at once and settings locked by a flag are
// nodelink-v113.spec.ts; the rollback after a lost link is
// TestChangeWithoutTheLinkIsRolledBack with a controlled clock.

import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { ok, probePort } from "../harness/network.ts";
import { secretValue } from "../harness/run-state.ts";
import { holdSession, sftpOK } from "../harness/sftp.ts";
import {
  changeNode,
  daemonSettings,
  nodePath,
  restartDaemon,
  settingsAnswered,
} from "../tools/parity-v1/admin-node.ts";
import {
  adminSession,
  cleanUp,
  ownerSession,
  readyServer,
  type Schemas,
  url,
} from "../tools/parity-v1/stack.ts";

type Settings = Schemas["NodeDaemonSettings"];

const servers: string[] = [];

const change = (admin: Session, values: Schemas["NodeDaemonSettingsUpdate"]) =>
  ok<Settings>(admin.page, url(), "PATCH", `${nodePath()}/daemon-settings`, 200, values);

const inForce = (settings: Settings, name: string) =>
  settings.effective?.find((row) => row.name === name);

/** The value once the node reported it: the report follows the answer to a change. */
const reported = (admin: Session, name: string, value: string) =>
  expect
    .poll(async () => inForce(await daemonSettings(admin), name), {
      message: `the node reports ${name}`,
      timeout: 15_000,
    })
    .toMatchObject({ value, source: "remote" });

test.afterAll(async ({ openSession }) => {
  const admin = await adminSession(openSession, "admin-daemon-clean");
  await change(admin, { sftp_listen: null, log_max_file: null });
  await settingsAnswered(admin, "applied");
  await changeNode(admin, { pids: null });
  await restartDaemon(admin);
  await cleanUp(admin, { servers });
});

test("a refused listener changes nothing; the next one works and outlives the daemon", async ({
  run: state,
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-daemon");
  const owner = await ownerSession(openSession, "admin-daemon-owner");
  const id = await readyServer(admin, "parity-daemon");
  servers.push(id);
  await restartDaemon(admin, { sftpByPanel: true });
  const target = async () =>
    sftpTarget((await getSftpDetails(owner.page, id)).details as SftpDetails);
  // The report of the new process follows its Hello.
  await expect
    .poll(async () => inForce(await settingsAnswered(admin, "applied"), "sftp_listen"), {
      message: "the panel may move the SFTP listener",
      timeout: 30_000,
    })
    .toMatchObject({ source: "default", locked: false });
  const original = await settingsAnswered(admin, "applied");
  const old = await target();

  const held = holdSession(old, "owner-password");
  try {
    await held.ready;
    let ended = false;
    void held.closed.then(
      () => {
        ended = true;
      },
      () => undefined, // stop() below ends the session without a close of the server
    );
    // The port of the run's PostgreSQL: Docker publishes it on this node.
    const taken = new URL(secretValue("database-url")).port;
    await change(admin, { sftp_listen: `127.0.0.1:${taken}`, log_max_file: 7 });
    const refused = await settingsAnswered(admin, "rejected");
    expect(refused.rejected_fields).toEqual([{ field: "sftp_listen", code: "daemon_port_in_use" }]);
    for (const name of ["sftp_listen", "log_max_file"]) {
      expect(inForce(refused, name), name).toEqual(inForce(original, name));
    }
    expect(await target(), "the owner still sees the listener that works").toEqual(old);
    await sftpOK(old, "owner-password", "ls", ["."]);

    await change(admin, { sftp_listen: state.sftpListen });
    const applied = await settingsAnswered(admin, "applied");
    expect(applied.rejected_fields).toEqual([]);
    await reported(admin, "log_max_file", "7");
    await expect
      .poll(async () => `127.0.0.1:${(await target()).port}`, {
        message: "the owner sees the new listener",
        timeout: 30_000,
      })
      .toBe(state.sftpListen);
    await sftpOK(await target(), "owner-password", "ls", ["."]);
    expect(ended, "the session from before both changes is still open").toBe(false);
  } finally {
    await held.stop();
  }

  await restartDaemon(admin, { sftpByPanel: true });
  await settingsAnswered(admin, "applied");
  await reported(admin, "sftp_listen", state.sftpListen);
  await sftpOK(await target(), "owner-password", "ls", ["."]);
  expect(await probePort(state, "tcp", "127.0.0.1", old.port), "the old listener").toBeNull();
});

// TASK-0722 AC-04
test("the panel shows the values in force after a change of the node's settings", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "admin-daemon-shown");
  await changeNode(admin, { pids: 300 });
  await settingsAnswered(admin, "applied");
  await reported(admin, "pids", "300");
});
