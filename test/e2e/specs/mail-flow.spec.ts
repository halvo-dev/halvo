// SPEC-0008 AC-15, mail part (TASK-0075): SMTP delivery into a test sink,
// account setup for an unknown email added as a subuser, and the forgot
// password flow end to end in the SPA.
//
// - The sink (harness/smtpsink.ts, node:net) listens on loopback; the admin
//   sets `mail.encryption = none` and `mail.allow_private_network` (D11,
//   D33). Without the flag the test mail is refused; with it, it arrives.
//   An SMTP credential over `none` is refused (D46 (2): AUTH needs TLS), and
//   the settings read returns `has_value` only (D20).
// - The owner adds an unknown email as a subuser → one `account_setup` mail
//   (no `subuser_added`, D17) whose link carries the token only in the
//   fragment (`/account-setup#token=…`) → the setup page → sign-in with the
//   chosen password; the used link no longer works (D15).
// - Forgot password: sign-in page → "Forgot your password?" → the request
//   page answers like for an unknown address (D16: same status and body, no
//   mail for the unknown one) → the reset mail's link (`#token=` only) → new
//   password → S-03: the panel session ends at once, and the daemon ends the
//   account's held SFTP session and console socket within 5 s of the confirm
//   (as AC-46 for a password change) → `password_changed` → sign-in with the
//   new password; the old one and the used link fail.
//
// Mails are rendered in the instance default locale `en` (D13, until
// P-AUTH-09), so no German copy reaches the sink; the formal "Sie" of the DE
// templates is asserted in internal/panel/mail templates_test.go.
// Link tokens are registered as secrets as soon as a mail arrives, before
// any page opens a link, so traces and HAR files are redacted.

import { randomBytes } from "node:crypto";
import {
  ACCOUNT_ACTIVITY,
  type ActivityEvent,
  adminActivityPath,
  getSettings,
  holdConsole,
  type MailTestResult,
  patchSettings,
  SETTINGS,
  setting,
} from "../harness/activity.ts";
import { sudoPassword } from "../harness/auth.ts";
import { SUBUSER_GRANT } from "../harness/coreops.ts";
import { createServer, waitForInstallDone, waitForRuntime } from "../harness/eggs.ts";
import { getSftpDetails, type SftpDetails, sftpTarget } from "../harness/files.ts";
import { expect, expectNoAxeViolations, login, test } from "../harness/fixtures.ts";
import { call, ok, powerAction, userId } from "../harness/network.ts";
import { eggIdByName } from "../harness/resources.ts";
import { readState, registerSecret, secretValue } from "../harness/run-state.ts";
import { holdSession } from "../harness/sftp.ts";
import {
  linksIn,
  parseMessage,
  type ReceivedMail,
  type SmtpSink,
  startSmtpSink,
} from "../harness/smtpsink.ts";
import { authUi, routes } from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const NATIVE_EGG_NAME = "Halvo test server";
const SERVER_NAME = "e2e-mail";
const LIMITS = { memory_mib: 256, cpu_percent: 100, disk_mib: 1024 };
/** D41/D19: a due mail waits at most one delivery period (15 s) plus the send. */
const MAIL_TIMEOUT_MS = 90_000;
const FROM = "panel@example.test";
/** S-03, as AC-46 of SPEC-0003 for a password change: held sessions end within 5 s. */
const REVOCATION_BOUND_MS = 5_000;
/** A guard against a hang only; the bound above is what is asserted. */
const HANG_GUARD_MS = 30_000;

function guarded<T>(p: Promise<T>, what: string): Promise<T> {
  let timer: NodeJS.Timeout | undefined;
  return Promise.race([
    p,
    new Promise<T>((_, reject) => {
      timer = setTimeout(
        () => reject(new Error(`${what} did not happen within ${HANG_GUARD_MS} ms`)),
        HANG_GUARD_MS,
      );
    }),
  ]).finally(() => clearTimeout(timer));
}

const nonce = () => randomBytes(4).toString("hex");
const NEW_EMAIL = `e2e-new-${nonce()}@example.test`;
const UNKNOWN_EMAIL = `e2e-unknown-${nonce()}@example.test`;
const newAccount = { username: NEW_EMAIL, email: NEW_EMAIL };

let sink: SmtpSink;
const shared: { serverId?: string } = {};

test.beforeAll(async () => {
  sink = await startSmtpSink("smtp-sink.log");
});
test.afterAll(async () => {
  await sink?.close();
});

const mailsTo = (address: string) => sink.messages.filter((m) => m.to.includes(address));

/**
 * The single link of a mail that points at `path` on the panel, its token
 * registered as `label` before it is returned. Asserts D13/D15/D16: the
 * panel's public URL, no query, the token only in the fragment, the same
 * link in the HTML part.
 */
function linkToken(
  mail: ReceivedMail,
  path: string,
  label: string,
): { link: string; token: string } {
  const parsed = parseMessage(mail.raw);
  const panelURL = readState().panelURL;
  const links = linksIn(parsed.text).filter((l) => l.startsWith(`${panelURL}${path}`));
  expect(links, `one ${path} link in the text part`).toHaveLength(1);
  const link = links[0] as string;
  const url = new URL(link);
  const token = new URLSearchParams(url.hash.slice(1)).get("token") ?? "";
  expect(token.length, "a link token").toBeGreaterThanOrEqual(32);
  registerSecret(label, token);
  expect(url.pathname).toBe(path);
  expect(url.search, "no query: the token never reaches a server log").toBe("");
  expect(url.hash).toBe(`#token=${token}`);
  expect(parsed.html, "the HTML part links the same URL").toContain(link);
  // The token appears only as the fragment of that link.
  const textWithoutLink = parsed.text.split(link).join("");
  expect(textWithoutLink.includes(token), "token outside the link").toBe(false);
  return { link, token };
}

// AC: SPEC-0008 AC-15
test("D11, D19, D33: the test mail reaches the loopback sink only with mail.allow_private_network", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const admin = await openSession("mail-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  // The SMTP connection keys are root_only: changing them needs the human
  // root admin's session in sudo mode (SPEC-0009 D49, D87).
  await sudoPassword(admin, "admin-password");

  await test.step("encryption none on loopback, private network still off → refused", async () => {
    const saved = await patchSettings(admin.page, url, {
      "mail.host": "127.0.0.1",
      "mail.port": sink.port,
      "mail.encryption": "none",
      "mail.from_address": FROM,
      "mail.from_name": "Halvo E2E",
    });
    expect(setting(saved, "mail.encryption")).toMatchObject({ value: "none", source: "database" });
    expect(setting(saved, "mail.allow_private_network").value).toBe(false);
    const result = await ok<MailTestResult>(admin.page, url, "POST", `${SETTINGS}/mail/test`, 200, {
      to: state.admin.email,
    });
    expect(result.ok, "D33: a loopback SMTP host needs mail.allow_private_network").toBe(false);
    expect(result.error_type).toBe("urn:halvo:problem:mail_send_failed");
    // The dial policy refused before any TCP connection, not a later SMTP stage.
    expect(sink.connections(), "D33: no connection to the sink without the flag").toBe(0);
    expect(sink.verbs).toEqual([]);
    expect(mailsTo(state.admin.email)).toHaveLength(0);
  });

  await test.step("with mail.allow_private_network the test mail arrives", async () => {
    await patchSettings(admin.page, url, { "mail.allow_private_network": true });
    const result = await ok<MailTestResult>(admin.page, url, "POST", `${SETTINGS}/mail/test`, 200, {
      to: state.admin.email,
    });
    expect(result, "D19: a synchronous send").toMatchObject({ ok: true, error_type: null });
    const mail = await sink.waitFor((m) => m.to.includes(state.admin.email), 15_000, "test mail");
    expect(mail.from).toBe(FROM);
    const parsed = parseMessage(mail.raw);
    expect(parsed.headers.get("from")).toContain(FROM);
    expect(parsed.subject.length).toBeGreaterThan(0);
    expect(sink.connections(), "the flag lets the dial through").toBeGreaterThan(0);
    expect(sink.verbs, "no AUTH over mail.encryption = none").not.toContain("AUTH");
    expect(sink.verbs, "no STARTTLS over mail.encryption = none").not.toContain("STARTTLS");
  });

  await test.step("D46 (2): an SMTP credential over plaintext is refused and never echoed", async () => {
    const password = randomBytes(24).toString("base64url");
    registerSecret("smtp-password", password);
    await patchSettings(admin.page, url, {
      "mail.username": "e2e-smtp-user",
      "mail.password": password,
    });
    const r = await call<MailTestResult>(admin.page, url, "POST", `${SETTINGS}/mail/test`, {
      to: state.admin.email,
    });
    expect(r.status).toBe(200);
    expect(r.body).toMatchObject({
      ok: false,
      error_type: "urn:halvo:problem:mail_send_failed",
      detail: "SMTP authentication requires TLS or STARTTLS.",
    });
    const list = await getSettings(admin.page, url);
    expect(setting(list, "mail.password")).toMatchObject({ value: null, has_value: true });
    expect(JSON.stringify(list).includes(password), "D20: secrets are write-only").toBe(false);
    const audit = await ok<{ data: ActivityEvent[] }>(
      admin.page,
      url,
      "GET",
      adminActivityPath({ event: "admin:settings.update" }),
      200,
    );
    expect(
      audit.data.some((e) =>
        ((e.properties.changed as string[] | undefined) ?? []).includes("mail.password"),
      ),
      "D20: the audit log names the changed key",
    ).toBe(true);
    expect(JSON.stringify(audit).includes(password), "the audit log never holds the value").toBe(
      false,
    );
    const cleared = await patchSettings(admin.page, url, {
      "mail.username": null,
      "mail.password": null,
    });
    expect(setting(cleared, "mail.password").has_value).toBe(false);
  });
});

// AC: SPEC-0008 AC-15
test("AC-15: an unknown email added as subuser gets a setup mail → setup page → sign-in", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  const url = state.panelURL;
  const node = readState().nodeId;
  if (node === undefined) throw new Error("M1 did not enroll the node");
  const admin = await openSession("mail-setup-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const owner = await openSession("mail-setup-owner", { access: "nonPrivileged" });
  await login(owner, state.owner, "owner-password");

  await test.step("a server of the owner", async () => {
    const { id } = await createServer(admin, url, {
      name: SERVER_NAME,
      node_id: node,
      egg_id: await eggIdByName(admin.page, NATIVE_EGG_NAME),
      owner_id: await userId(admin.page, url, state.owner.email),
      limits: LIMITS,
    });
    await waitForInstallDone(admin.page, id, 120_000);
    // Running, so the new account can hold a console socket for the S-03 check.
    expect(await powerAction(owner.page, url, id, "start")).toMatchObject({ status: 202 });
    await waitForRuntime(owner.page, id, "running", 120_000);
    shared.serverId = id;
  });
  const serverId = shared.serverId as string;

  let setup: { link: string; token: string } | undefined;
  await test.step("the owner adds the unknown email → one account_setup mail (D15, D17)", async () => {
    const created = await ok<{ id: string; email: string }>(
      owner.page,
      url,
      "POST",
      `/api/client/servers/${serverId}/subusers`,
      201,
      // Console and SFTP, so the reset flow can hold both sessions (S-03).
      { email: NEW_EMAIL, permissions: SUBUSER_GRANT },
    );
    expect(created.id).toMatch(/^sub_[0-9a-z]{26}$/);
    const mail = await sink.waitFor(
      (m) => m.to.includes(NEW_EMAIL),
      MAIL_TIMEOUT_MS,
      "account_setup",
    );
    setup = linkToken(mail, "/account-setup", "mail-setup-token");
  });
  const { link } = setup as { link: string; token: string };

  const fresh = await openSession("mail-setup-newuser", { access: "nonPrivileged" });
  const password = randomBytes(24).toString("base64url");
  registerSecret("setup-password", password);
  await test.step("the setup page sets the password from the fragment token", async () => {
    await fresh.page.goto(link);
    const ui = authUi(fresh.page);
    await expect(ui.setupTitle).toBeVisible();
    // useUrlToken drops the fragment from the address bar at once.
    await expect.poll(() => new URL(fresh.page.url()).hash).toBe("");
    await expectNoAxeViolations(fresh.page, "account setup form");
    await fresh.untraced(async () => {
      await ui.newPassword.fill(password);
      await ui.repeatPassword.fill(password);
      await ui.setupSubmit.click();
      await expect(ui.setupDone).toBeVisible();
    });
  });

  await test.step("sign-in with the email and the chosen password", async () => {
    await login(fresh, newAccount, "setup-password");
    const activity = await ok<{ data: ActivityEvent[] }>(
      fresh.page,
      url,
      "GET",
      ACCOUNT_ACTIVITY,
      200,
    );
    const names = activity.data.map((e) => e.event);
    expect(names, "D5: the account's own events").toEqual(
      expect.arrayContaining(["account:setup", "auth:login"]),
    );
  });

  await test.step("the used setup link no longer works (D15: single use)", async () => {
    const again = await openSession("mail-setup-reuse", { access: "nonPrivileged" });
    const ui = authUi(again.page);
    await again.page.goto(link);
    // The page checks the token only on submit (POST account-setup → token_invalid).
    await again.untraced(async () => {
      await ui.newPassword.fill(password);
      await ui.repeatPassword.fill(password);
      await ui.setupSubmit.click();
    });
    await expect(ui.setupInvalid).toBeVisible();
  });

  expect(mailsTo(NEW_EMAIL), "D17: account_setup replaces subuser_added").toHaveLength(1);
});

// AC: SPEC-0008 AC-15
test("AC-15: forgot password end to end (D16); S-03 ends the panel session, SFTP and the console", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const signedIn = await openSession("mail-reset-old-session", { access: "nonPrivileged" });
  await login(signedIn, newAccount, "setup-password");
  const before = mailsTo(NEW_EMAIL).length;

  const unknown = await test.step("an unknown address gets 202 and no mail", async () => {
    const res = await signedIn.page.request.post("/api/client/auth/password-reset", {
      headers: { Origin: url },
      data: { email: UNKNOWN_EMAIL },
    });
    return { status: res.status(), body: await res.text() };
  });
  expect(unknown.status).toBe(202);

  const visitor = await openSession("mail-reset-visitor", { access: "nonPrivileged" });
  await test.step("sign-in page → forgot password → the same answer for a known address", async () => {
    const ui = authUi(visitor.page);
    await visitor.page.goto(routes.login);
    await ui.forgotLink.click();
    await expect(visitor.page).toHaveURL(/\/password-reset$/);
    await expectNoAxeViolations(visitor.page, "password reset request");
    await ui.email.fill(NEW_EMAIL);
    const answered = visitor.page.waitForResponse(
      (r) => r.url().endsWith("/api/client/auth/password-reset") && r.request().method() === "POST",
    );
    await ui.sendResetLink.click();
    const res = await answered;
    expect({ status: res.status(), body: await res.text() }, "D16: identical response").toEqual(
      unknown,
    );
    await expect(ui.checkInbox).toBeVisible();
  });

  let reset: { link: string; token: string } | undefined;
  await test.step("the reset mail links /password-reset/confirm#token= only", async () => {
    const mail = await sink.waitFor(
      (m) => mailsTo(NEW_EMAIL).indexOf(m) >= before,
      MAIL_TIMEOUT_MS,
      "password_reset",
    );
    reset = linkToken(mail, "/password-reset/confirm", "mail-reset-token");
  });
  const afterReset = mailsTo(NEW_EMAIL).length;
  const { link } = reset as { link: string; token: string };

  const serverId = shared.serverId;
  if (serverId === undefined) throw new Error("serverId is missing: the setup test failed");
  const held =
    await test.step("the account holds an SFTP session and a console socket", async () => {
      const details = await getSftpDetails(signedIn.page, serverId);
      expect(details.status, "the new account's SFTP details").toBe(200);
      const sftpSession = holdSession(sftpTarget(details.details as SftpDetails), "setup-password");
      const consoleSocket = await holdConsole(signedIn.page, url, serverId);
      await guarded(Promise.all([sftpSession.ready, consoleSocket.ready]), "both sessions ready");
      return { sftpSession, consoleSocket };
    });

  const newPassword = randomBytes(24).toString("base64url");
  registerSecret("reset-password", newPassword);
  let confirmedAt = 0;
  try {
    await test.step("the confirm page sets the new password", async () => {
      const ui = authUi(visitor.page);
      await visitor.page.goto(link);
      await expect(ui.resetTitle).toBeVisible();
      await expect.poll(() => new URL(visitor.page.url()).hash).toBe("");
      await visitor.untraced(async () => {
        await ui.newPassword.fill(newPassword);
        await ui.repeatPassword.fill(newPassword);
        const confirmed = visitor.page.waitForResponse(
          (r) =>
            r.url().endsWith("/api/client/auth/password-reset/confirm") &&
            r.request().method() === "POST",
        );
        await ui.saveNewPassword.click();
        const res = await confirmed;
        confirmedAt = Date.now();
        expect(res.status(), "confirm").toBe(204);
        await expect(ui.resetDone).toBeVisible();
      });
    });

    await test.step("S-03: the panel session ended in the confirm itself", async () => {
      // D16: the confirm ends all sessions before it answers; no polling.
      const res = await signedIn.page.request.get("/api/client/auth/session");
      expect(res.status(), "the session from before the reset").toBe(401);
    });

    await test.step(`S-03: the daemon ends SFTP and the console within ${REVOCATION_BOUND_MS} ms`, async () => {
      const [sftpClosed, consoleClosed] = await guarded(
        Promise.all([held.sftpSession.closed, held.consoleSocket.closed]),
        "the daemon ends both sessions",
      );
      expect(sftpClosed - confirmedAt, "SFTP ended after the confirm (ms)").toBeLessThanOrEqual(
        REVOCATION_BOUND_MS,
      );
      expect(
        consoleClosed.at - confirmedAt,
        `console ended after the confirm (ms; close ${consoleClosed.code}, ${consoleClosed.errorCode ?? "-"})`,
      ).toBeLessThanOrEqual(REVOCATION_BOUND_MS);
    });
  } finally {
    held.consoleSocket.stop();
    await held.sftpSession.stop();
  }

  await test.step("password_changed mail; no mail for the unknown address", async () => {
    const changed = await sink.waitFor(
      (m) => mailsTo(NEW_EMAIL).indexOf(m) >= afterReset,
      MAIL_TIMEOUT_MS,
      "password_changed",
    );
    const parsed = parseMessage(changed.raw);
    expect(parsed.subject, "D14: the password_changed template").toBe(
      "Your Halvo password was changed",
    );
    expect(parsed.text).toContain("all sessions were signed out");
    // password_changed carries no token link: only a link to request a reset.
    expect(linksIn(parsed.text).some((l) => l.includes("#token="))).toBe(false);
    expect(
      mailsTo(NEW_EMAIL).slice(afterReset),
      "exactly one mail after the reset mail",
    ).toHaveLength(1);
    expect(mailsTo(UNKNOWN_EMAIL), "D16: nothing for an unknown address").toHaveLength(0);
  });

  await test.step("the old password fails, the new one signs in, the link is used up", async () => {
    const old = await visitor.untraced(() =>
      visitor.page.request.post("/api/client/auth/login", {
        headers: { Origin: url },
        data: { identifier: NEW_EMAIL, password: secretValue("setup-password") },
      }),
    );
    expect(old.status(), "the old password").toBe(401);
    const after = await openSession("mail-reset-new-login", { access: "nonPrivileged" });
    await login(after, newAccount, "reset-password");
    const reuse = await openSession("mail-reset-reuse", { access: "nonPrivileged" });
    const ui = authUi(reuse.page);
    await reuse.page.goto(link);
    // The page checks the token only on submit (POST confirm → token_invalid).
    await reuse.untraced(async () => {
      await ui.newPassword.fill(newPassword);
      await ui.repeatPassword.fill(newPassword);
      await ui.saveNewPassword.click();
    });
    await expect(ui.resetInvalid).toBeVisible();
  });
});
