// SPEC-0009 AC-16, SFTP part (TASK-0089): SSH key management and the
// key-only mode (D9, D21, D23; TASK-0151), and SFTP login with an Ed25519
// key (D22, D42; T-A03; TASK-0086, TASK-0087).
//
// The account adds the public half in sudo mode; tools/sftpclient logs in
// with the private half on its stdin (-auth publickey) and the host key
// pinned to the fingerprint the panel shows. A key another account owns
// fails like a wrong password; key-only mode refuses the password; removing
// the key ends the held key session within 5 s (D42: RevokeUser in the
// removing transaction, as SPEC-0003 AC-46) and refuses the next login. The
// private keys are registered as secrets before use.

import { randomBytes } from "node:crypto";
import {
  apiOK,
  authAccount,
  authPasswordLabel,
  loginAs,
  ownedServer,
  type SshKey,
  sudoPassword,
  within,
} from "../harness/auth.ts";
import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, login, test } from "../harness/fixtures.ts";
import { call } from "../harness/network.ts";
import { registerSecret } from "../harness/run-state.ts";
import { holdSession, parseDigest, sftp, sftpOK } from "../harness/sftp.ts";
import { generateEd25519 } from "../harness/sshkey.ts";

test.describe.configure({ mode: "serial" });

const KEYS = "/api/client/account/ssh-keys";
/**
 * D42: the removal writes RevokeUser in its transaction, and the daemon
 * re-checks at once when the watermark changes (SPEC-0003 D27 (1)), so the
 * held session ends within 5 s, as AC-46 for a password change. The 60 s
 * check is the worst case for an offline node (AC-23, TASK-0086), not what a
 * connected node shows; a 60 s bound could not tell RevokeUser from the
 * lease renewal's "key still exists" fallback.
 */
const KEY_REVOCATION_BOUND_MS = 5_000;
const HANG_GUARD_MS = 90_000;

// AC: SPEC-0009 AC-16
test("AC-16: SSH keys need sudo, are unique per account, and key-only mode refuses the password (D9, D21, D23)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const account = authAccount("sftp");
  const password = authPasswordLabel("sftp");
  const admin = await openSession("auth-sshkeys-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const serverId = await ownedServer(
    admin,
    account,
    `e2e-auth-sshkeys-${randomBytes(3).toString("hex")}`,
  );
  const s = await openSession("auth-sshkeys-user", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");
  const details = await getSftpDetails(s.page, serverId);
  expect(details.status).toBe(200);
  const target = sftpTarget(details.details as SftpDetails);
  const key = generateEd25519("e2e-auth-sshkeys");
  registerSecret("ssh-private-key", key.privatePem);

  const added =
    await test.step("adding needs sudo; type and fingerprint as OpenSSH computes them", async () => {
      expect(
        (
          await call(s.page, url, "POST", KEYS, {
            name: "E2E managed key",
            public_key: key.publicLine,
          })
        ).problem,
        "D9, T-A02: adding a key needs sudo",
      ).toMatchObject({ status: 403, code: "sudo_required" });
      await sudoPassword(s, password);
      const created = await apiOK<SshKey>(s.page, url, "POST", KEYS, 201, {
        name: "E2E managed key",
        public_key: key.publicLine,
      });
      expect(created).toMatchObject({
        name: "E2E managed key",
        type: "ssh-ed25519",
        fingerprint: key.fingerprint,
      });
      const listed = await apiOK<{ data: SshKey[] }>(s.page, url, "GET", KEYS, 200);
      expect(listed.data.find((k) => k.id === created.id)).toMatchObject({
        fingerprint: key.fingerprint,
      });
      return created;
    });

  await test.step("D21: the same key twice and a malformed key are refused", async () => {
    expect(
      (await call(s.page, url, "POST", KEYS, { name: "again", public_key: key.publicLine }))
        .problem,
    ).toMatchObject({ status: 409, code: "ssh_key_exists" });
    expect(
      (
        await call(s.page, url, "POST", KEYS, {
          name: "broken",
          public_key: `ssh-ed25519 ${randomBytes(24).toString("base64")} broken`,
        })
      ).problem,
    ).toMatchObject({ status: 422, code: "ssh_key_invalid" });
  });

  await test.step("D23: key-only mode refuses the password SFTP login; switching back allows it", async () => {
    await sftpOK(target, password, "ls", ["."]);
    await apiOK(s.page, url, "PATCH", "/api/client/account/sftp", 200, { password_login: false });
    expect((await sftp(target, password, "ls", ["."])).outcome, "key-only").toBe("auth_failed");
    await apiOK(s.page, url, "PATCH", "/api/client/account/sftp", 200, { password_login: true });
    await sftpOK(target, password, "ls", ["."]);
  });

  await test.step("removal (sudo) deletes the key; a second removal is 404", async () => {
    await apiOK(s.page, url, "DELETE", `${KEYS}/${added.id}`, 204);
    await s.captureSessionCookie();
    const listed = await apiOK<{ data: SshKey[] }>(s.page, url, "GET", KEYS, 200);
    expect(listed.data.map((k) => k.id)).not.toContain(added.id);
    expect((await call(s.page, url, "DELETE", `${KEYS}/${added.id}`)).problem).toMatchObject({
      status: 404,
      code: "not_found",
    });
  });
});

// AC: SPEC-0009 AC-16
test("AC-16: SFTP login with an Ed25519 key; key-only mode; key removal ends the session (D22, D23, D42)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const account = authAccount("sftp");
  const password = authPasswordLabel("sftp");
  const admin = await openSession("auth-sftp-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const serverId = await ownedServer(
    admin,
    account,
    `e2e-auth-sftp-${randomBytes(3).toString("hex")}`,
  );

  const s = await openSession("auth-sftp-user", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");
  const details = await getSftpDetails(s.page, serverId);
  expect(details.status).toBe(200);
  const target = sftpTarget(details.details as SftpDetails);

  const key = generateEd25519("e2e-auth-sftp");
  // A label of its own: the management test above registered
  // "ssh-private-key" first, and a repeated label is stored as "#2".
  registerSecret("ssh-private-key-login", key.privatePem);
  // T-A03: the other key is owned, by another account, so a fingerprint
  // lookup across every user's keys (instead of this user's) would accept it.
  const stranger = generateEd25519("e2e-auth-stranger");
  registerSecret("ssh-private-key-stranger", stranger.privatePem);
  const other = await openSession("auth-sftp-other-owner", { access: "nonPrivileged" });
  await loginAs(other, authAccount("keys"), authPasswordLabel("keys"), "authenticated");
  await sudoPassword(other, authPasswordLabel("keys"));
  const strangerKey = await apiOK<SshKey>(other.page, url, "POST", KEYS, 201, {
    name: "E2E key of another account",
    public_key: stranger.publicLine,
  });
  expect(strangerKey.fingerprint).toBe(stranger.fingerprint);

  const added = await test.step("add the public key in sudo mode (D9, D21)", async () => {
    expect(
      (await call(s.page, url, "POST", KEYS, { name: "E2E key", public_key: key.publicLine }))
        .problem,
      "D9: adding a key needs sudo",
    ).toMatchObject({ status: 403, code: "sudo_required" });
    await sudoPassword(s, password);
    const created = await apiOK<SshKey>(s.page, url, "POST", KEYS, 201, {
      name: "E2E key",
      public_key: key.publicLine,
    });
    expect(created).toMatchObject({
      name: "E2E key",
      type: "ssh-ed25519",
      fingerprint: key.fingerprint,
    });
    return created;
  });

  await test.step("the key logs in to SFTP; another account's key fails here (T-A03)", async () => {
    const fill = parseDigest(
      await sftpOK(target, { key: "ssh-private-key-login" }, "fill", ["key-login.bin", "4096"]),
    );
    expect(fill.bytes).toBe(4096);
    const listed = await sftpOK(target, { key: "ssh-private-key-login" }, "ls", ["."]);
    expect(listed.some((l) => l.endsWith(" key-login.bin"))).toBe(true);
    const foreign = await sftp(target, { key: "ssh-private-key-stranger" }, "ls", ["."]);
    expect(foreign.outcome, "another user's key, like a wrong password (D22)").toBe("auth_failed");
  });

  await test.step("D23: key-only mode refuses the password, the key still works", async () => {
    await apiOK(s.page, url, "PATCH", "/api/client/account/sftp", 200, { password_login: false });
    expect((await sftp(target, password, "ls", ["."])).outcome).toBe("auth_failed");
    await sftpOK(target, { key: "ssh-private-key-login" }, "stat", ["key-login.bin"]);
    await apiOK(s.page, url, "PATCH", "/api/client/account/sftp", 200, { password_login: true });
    await sftpOK(target, password, "stat", ["key-login.bin"]);
  });

  await test.step(`D42: removing the key ends the held key session within ${KEY_REVOCATION_BOUND_MS} ms`, async () => {
    const held = holdSession(target, { key: "ssh-private-key-login" });
    await held.ready;
    let closedEarly = false;
    void held.closed.then(() => {
      closedEarly = true;
    });
    try {
      expect(closedEarly, "the key session is alive right before the removal").toBe(false);
      await apiOK(s.page, url, "DELETE", `${KEYS}/${added.id}`, 204);
      const removedAt = Date.now();
      const closedAt = await within(held.closed, HANG_GUARD_MS, "the key session's close");
      expect(closedAt - removedAt, "key session close after the removal (ms)").toBeLessThanOrEqual(
        KEY_REVOCATION_BOUND_MS,
      );
    } finally {
      await held.stop();
    }
    const after = await sftp(target, { key: "ssh-private-key-login" }, "ls", ["."]);
    expect(after.outcome, "the removed key logs in no more").toBe("auth_failed");
  });
});
