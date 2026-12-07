// SPEC-0009 AC-16, account part (TASK-0089, round 2): API keys on Bearer
// requests (D16–D20, D38, D56), account deletion (D26) and the email change
// (D33, D46) on the shipped panel.
//
// - API keys: creation needs sudo (T-A02) and shows the key once; Bearer
//   requests come from the runner's process (no cookie, no Origin, as an
//   integration sends them). Per § Access matrix an account key never
//   reaches account, human-auth or application routes (403
//   api_key_not_allowed), a cookie next to a Bearer header is 400, a key
//   with a broken checksum and a deleted key are 401 token_invalid. An
//   application key (halvo_a_…, admin.* scopes) is refused on client routes.
// - Account deletion: sudo, the password re-entered in the request; the
//   account's other session and its API key die with it, and the login
//   answers like an unknown user (D34).
// - Email change: the request needs sudo; the confirmation link reaches the
//   new address only, the confirm sets the address, ends every session
//   (RevokeUser) and the link is single use (D46).
//
// API keys and mail link tokens are registered as secrets when they arrive
// (negative case 1).

import { randomBytes } from "node:crypto";
import type { components } from "../../../web/api-client/src/schema.ts";
import { patchSettings } from "../harness/activity.ts";
import {
  type ApiKeyCreated,
  apiLogin,
  apiOK,
  authAccount,
  authPasswordLabel,
  authState,
  bearer,
  createAccountKey,
  loginAs,
  sudoPassword,
} from "../harness/auth.ts";
import { expect, login, test } from "../harness/fixtures.ts";
import { call } from "../harness/network.ts";
import { readState, registerSecret, secretValue } from "../harness/run-state.ts";
import { linksIn, parseMessage, type SmtpSink, startSmtpSink } from "../harness/smtpsink.ts";
import { waitFor } from "../harness/wait.ts";

type Account = components["schemas"]["Account"];
type ApiKey = components["schemas"]["ApiKey"];

test.describe.configure({ mode: "serial" });

const KEYS = "/api/client/account/api-keys";
const APP_KEYS = "/api/application/api-keys";
/** SPEC-0008 D41/D19: a due mail waits at most one delivery period (15 s) plus the send. */
const MAIL_TIMEOUT_MS = 90_000;

// AC: SPEC-0009 AC-16
test("AC-16: account API keys on Bearer requests follow § Access matrix (D16, D18, D20, D38)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const account = authAccount("apikey");
  const password = authPasswordLabel("apikey");
  const s = await openSession("auth-apikey", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");

  const key = await test.step("creation needs sudo; the key is shown once (D9, D16)", async () => {
    expect(
      (await call(s.page, url, "POST", KEYS, { description: "E2E bearer" })).problem,
      "D9, T-A02: creating an API key needs sudo",
    ).toMatchObject({ status: 403, code: "sudo_required" });
    await sudoPassword(s, password);
    const created = await createAccountKey(s, { description: "E2E bearer" });
    expect(created).toMatchObject({ kind: "account", description: "E2E bearer" });
    expect(created.key.slice("halvo_k_".length, "halvo_k_".length + 8)).toBe(created.prefix);
    const listed = await call<{ data: ApiKey[] }>(s.page, url, "GET", KEYS);
    expect(listed.status).toBe(200);
    const row = listed.body?.data.find((k) => k.id === created.id);
    expect(row, "the key is listed").toMatchObject({ prefix: created.prefix, kind: "account" });
    expect(JSON.stringify(listed.body), "the list never carries the key (S-13)").not.toContain(
      created.key,
    );
    return created;
  });

  await test.step("an account key never reaches account, human-auth or application routes (D38)", async () => {
    for (const [method, path, body] of [
      ["GET", "/api/client/account", undefined],
      ["GET", KEYS, undefined],
      ["GET", "/api/client/account/sessions", undefined],
      ["GET", "/api/client/auth/state", undefined],
      ["POST", "/api/client/auth/sudo", { method: "password", password: "x" }],
      ["POST", KEYS, { description: "key from a key" }],
      ["GET", "/api/application/users", undefined],
      ["GET", APP_KEYS, undefined],
    ] as const) {
      const r = await bearer(key.key, method, path, body);
      expect({ status: r.status, code: r.code }, `${method} ${path} with an account key`).toEqual({
        status: 403,
        code: "api_key_not_allowed",
      });
    }
  });

  await test.step("a broken checksum is token_invalid; cookie and Bearer together are 400 (D16, D18)", async () => {
    const last = key.key.at(-1) === "a" ? "b" : "a";
    const tampered = `${key.key.slice(0, -1)}${last}`;
    registerSecret("api-key", tampered);
    expect(await bearer(tampered, "GET", "/api/client/servers")).toMatchObject({
      status: 401,
      code: "token_invalid",
    });
    // On a route class keys reach (an account route would refuse the key
    // first, api_key_not_allowed); the check comes before the key itself.
    const both = await s.page.request.fetch("/api/client/servers", {
      headers: { Origin: url, Authorization: `Bearer ${key.key}` },
    });
    expect(both.status(), "cookie + Bearer").toBe(400);
  });

  await test.step("deleting the key (sudo) ends it at the next request (D20)", async () => {
    await apiOK(s.page, url, "DELETE", `${KEYS}/${key.id}`, 204);
    await s.captureSessionCookie();
    expect(await bearer(key.key, "GET", "/api/client/servers")).toMatchObject({
      status: 401,
      code: "token_invalid",
    });
    const listed = await apiOK<{ data: ApiKey[] }>(s.page, url, "GET", KEYS, 200);
    expect(listed.data.map((k) => k.id)).not.toContain(key.id);
    expect(await authState(s.page), "the deleting session lives on").toBe("authenticated");
  });
});

// AC: SPEC-0009 AC-16
test("AC-16: an application key is refused on client routes and dies with its deletion (D17, D38, D56)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const admin = await openSession("auth-appkey-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  expect(
    (
      await call(admin.page, url, "POST", APP_KEYS, {
        description: "E2E application key",
        scopes: ["admin.users.read"],
      })
    ).problem,
    "D9: creating an application key needs sudo",
  ).toMatchObject({ status: 403, code: "sudo_required" });
  await sudoPassword(admin, "admin-password");
  const created = await apiOK<ApiKeyCreated>(admin.page, url, "POST", APP_KEYS, 201, {
    description: "E2E application key",
    scopes: ["admin.users.read"],
  });
  registerSecret("api-key", created.key);
  expect(created.key).toMatch(/^halvo_a_[a-z2-7]{32}_[a-z2-7]{7}$/);
  expect(created).toMatchObject({ kind: "application" });

  for (const [method, path] of [
    ["GET", "/api/client/servers"],
    ["GET", "/api/client/account"],
    ["GET", APP_KEYS],
  ] as const) {
    const r = await bearer(created.key, method, path);
    expect({ status: r.status, code: r.code }, `${method} ${path} with an application key`).toEqual(
      { status: 403, code: "api_key_not_allowed" },
    );
  }
  await apiOK(admin.page, url, "DELETE", `${APP_KEYS}/${created.id}`, 204);
  expect(await bearer(created.key, "GET", "/api/application/users")).toMatchObject({
    status: 401,
    code: "token_invalid",
  });
});

// AC: SPEC-0009 AC-16
test("AC-16 (D26): account deletion needs sudo and the password; its sessions and keys die with it", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const account = authAccount("delete");
  const password = authPasswordLabel("delete");
  const s = await openSession("auth-delete", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");
  const other = await openSession("auth-delete-other", { access: "nonPrivileged" });
  await loginAs(other, account, password, "authenticated");

  expect(
    (await call(s.page, url, "DELETE", "/api/client/account", { password: "x" })).problem,
    "D9: deleting the account needs sudo",
  ).toMatchObject({ status: 403, code: "sudo_required" });
  await sudoPassword(s, password);
  const key = await createAccountKey(s, { description: "E2E key of a deleted account" });

  const wrong = await call(s.page, url, "DELETE", "/api/client/account", {
    password: `wrong-${randomBytes(8).toString("hex")}`,
  });
  expect(wrong.problem, "D26: the password is re-entered in the request").toMatchObject({
    code: "invalid_credentials",
  });
  expect(await authState(s.page), "a refused deletion keeps the session").toBe("authenticated");

  await s.untraced(async () => {
    const r = await call(s.page, url, "DELETE", "/api/client/account", {
      password: secretValue(password),
    });
    expect(r.status, `account deletion (${r.problem.code ?? "no code"})`).toBe(204);
  });
  expect(await authState(s.page), "the deleting session ends").toBe("none");
  expect(await authState(other.page), "the account's other session ends").toBe("none");
  expect(
    await bearer(key.key, "GET", "/api/client/servers"),
    "D20: its API key ends",
  ).toMatchObject({
    status: 401,
    code: "token_invalid",
  });

  const again = await apiLogin(s, account, password);
  const unknown = await apiLogin(
    s,
    { username: `e2e-auth-gone-${randomBytes(4).toString("hex")}`, email: "" },
    password,
  );
  expect(again.problem, "D34: a deleted user logs in like an unknown one").toEqual(unknown.problem);
  expect(again.problem).toMatchObject({ status: 401, code: "invalid_credentials" });
});

// AC: SPEC-0009 AC-16
test("AC-16 (D9, D46): an email change request needs sudo", async ({ run: state, openSession }) => {
  const url = state.panelURL;
  const s = await openSession("auth-email-sudo", { access: "nonPrivileged" });
  await loginAs(s, authAccount("email"), authPasswordLabel("email"), "authenticated");
  expect(
    (
      await call(s.page, url, "POST", "/api/client/account/email", {
        email: `e2e-auth-email-${randomBytes(4).toString("hex")}@example.test`,
      })
    ).problem,
    "D9, T-A02: an email change needs sudo",
  ).toMatchObject({ status: 403, code: "sudo_required" });
  expect(await authState(s.page)).toBe("authenticated");
});

// AC: SPEC-0009 AC-16
test("AC-16 (D46): the link to the new address confirms the change and ends every session", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(4 * 60_000);
  const url = state.panelURL;
  const account = authAccount("email");
  const password = authPasswordLabel("email");
  const newAddress = `e2e-auth-email-new-${randomBytes(4).toString("hex")}@example.test`;
  const admin = await openSession("auth-email-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  const sink: SmtpSink = await startSmtpSink("smtp-sink-auth.log");
  const mailTo = (address: string) => sink.messages.find((m) => m.to.includes(address));
  try {
    await sudoPassword(admin, "admin-password");
    await patchSettings(admin.page, url, {
      "mail.host": "127.0.0.1",
      "mail.port": sink.port,
      "mail.encryption": "none",
      "mail.from_address": "panel@example.test",
      "mail.allow_private_network": true,
    });
    const s = await openSession("auth-email", { access: "nonPrivileged" });
    await loginAs(s, account, password, "authenticated");
    const other = await openSession("auth-email-other", { access: "nonPrivileged" });
    await loginAs(other, account, password, "authenticated");
    await sudoPassword(s, password);
    await apiOK(s.page, url, "POST", "/api/client/account/email", 202, { email: newAddress });

    await waitFor(
      "the confirmation mail and the notice",
      async () => {
        return mailTo(newAddress) !== undefined && mailTo(account.email) !== undefined;
      },
      { timeoutMs: MAIL_TIMEOUT_MS },
    );
    const links = linksIn(parseMessage(mailTo(newAddress)?.raw ?? "").text).filter((l) =>
      l.startsWith(`${url}/account/email/confirm`),
    );
    expect(links, "one confirmation link to the new address (D80)").toHaveLength(1);
    const token = new URLSearchParams(new URL(links[0] as string).hash.slice(1)).get("token") ?? "";
    expect(token.length).toBeGreaterThanOrEqual(32);
    registerSecret("email-change-token", token);
    expect(
      mailTo(account.email)?.raw ?? "",
      "the old address gets a notice, never the link",
    ).not.toContain(token);

    const before = await apiOK<Account>(s.page, url, "GET", "/api/client/account", 200);
    expect(before.email, "the change applies on confirmation only").toBe(account.email);
    await apiOK(s.page, url, "POST", "/api/client/account/email/confirm", 204, { token });
    expect(await authState(s.page), "D46: RevokeUser ends the requesting session").toBe("none");
    expect(await authState(other.page), "D46: and every other one").toBe("none");
    const replay = await call(s.page, url, "POST", "/api/client/account/email/confirm", { token });
    expect(replay.problem, "the link is single use").toMatchObject({ code: "token_invalid" });
    await loginAs(s, account, password, "authenticated");
    const after = await apiOK<Account>(s.page, url, "GET", "/api/client/account", 200);
    expect(after).toMatchObject({ email: newAddress, email_verified: true });
  } finally {
    await patchSettings(admin.page, readState().panelURL, {
      "mail.host": null,
      "mail.allow_private_network": false,
    }).catch(() => undefined);
    await sink.close();
  }
});
