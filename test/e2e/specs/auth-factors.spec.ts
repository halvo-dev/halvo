// SPEC-0009 AC-16, factor part (TASK-0089): TOTP enrollment → logout →
// login with TOTP, the same through the login page, and a passkey through
// Chromium's virtual authenticator with the public URL on localhost.
//
// - TOTP (D2, S-10): the harness computes RFC 6238 codes from the secret
//   the panel shows once (harness/totp.ts); no clock injection and no sleep.
//   The confirm uses the current step s, the login right after it step
//   s + 1 (accepted ±1); the confirm's own code is refused at the MFA step
//   (a step at or below the last accepted one). A known password alone
//   reaches only the challenge (D38).
// - Passkeys (D6, D47): registration needs sudo; the usernameless login with
//   user verification is `authenticated` at once (it is both factors, D1);
//   its challenge is single use.
// - Sudo in the UI (D9; TASK-0096 round 2, the gap TASK-0089 left): an
//   action that answers `sudo_required` opens the sudo dialog, which offers
//   the account's passkey and recovery codes next to the password; the
//   passkey (virtual authenticator, user verification) and, in a new
//   session, a recovery code each confirm and the SPA retries the action
//   once; the recovery code is used up afterwards.
// - The first test checks the harness itself (no product code): the public
//   URL is localhost and the virtual authenticator creates and asserts a
//   discoverable credential for RP ID localhost on this Chromium.
//
// TOTP secrets and recovery codes are registered as secrets when they arrive
// (harness/auth.ts), so the artifact scan finds any copy (negative case 1).

import type { Cookie } from "@playwright/test";
import {
  type AccountSession,
  apiOK,
  authAccount,
  authPasswordLabel,
  authState,
  enrollTotp,
  loginAs,
  logout,
  type MfaStatus,
  type PasskeyRegistered,
  registerRecoveryCodes,
  sessionCookie,
  sudoPassword,
  type WebAuthnAssertionOptions,
  type WebAuthnRegistrationOptions,
} from "../harness/auth.ts";
import { expect, expectNoAxeViolations, type Session, test } from "../harness/fixtures.ts";
import { call } from "../harness/network.ts";
import { registerSecret, secretValue } from "../harness/run-state.ts";
import { totpAt } from "../harness/totp.ts";
import { loginForm, mfaStep, routes, sudoDialog } from "../harness/ui.ts";
import {
  addVirtualAuthenticator,
  createCredential,
  getAssertion,
  randomChallenge,
} from "../harness/webauthn.ts";

test.describe.configure({ mode: "serial" });

const SESSIONS = "/api/client/account/sessions";

// AC: SPEC-0009 AC-16
test("D6 (harness): the public URL is localhost and the virtual authenticator works there", async ({
  run: state,
  openSession,
}) => {
  const panel = new URL(state.panelURL);
  expect(panel.hostname, "D6: a host name as RP ID").toBe("localhost");
  const s = await openSession("auth-harness-webauthn", { access: "nonPrivileged" });
  await s.page.goto("/");
  expect(new URL(s.page.url()).origin).toBe(panel.origin);
  expect(await s.page.evaluate(() => window.isSecureContext), "localhost is secure").toBe(true);
  const authenticator = await addVirtualAuthenticator(s.context, s.page);
  try {
    const userId = randomChallenge(16);
    const created = await createCredential(s.page, {
      rp: { id: "localhost", name: "Halvo E2E harness" },
      user: { id: userId, name: "harness", displayName: "harness" },
      challenge: randomChallenge(),
      pubKeyCredParams: [{ type: "public-key", alg: -7 }],
      authenticatorSelection: { residentKey: "required", userVerification: "required" },
      attestation: "none",
    });
    expect(await authenticator.credentialIds()).toHaveLength(1);
    const asserted = await getAssertion(s.page, {
      challenge: randomChallenge(),
      rpId: "localhost",
      allowCredentials: [],
      userVerification: "required",
    });
    expect(asserted.id, "the discoverable credential answers a usernameless request").toBe(
      created.id,
    );
    const response = asserted.response as { userHandle?: string };
    expect(response.userHandle).toBe(userId);
  } finally {
    await authenticator.remove();
  }
});

// AC: SPEC-0009 AC-16
test("AC-16: TOTP enrollment → logout → login with the code of step now + 1 (D2, S-10)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const account = authAccount("totp");
  const password = authPasswordLabel("totp");
  const s = await openSession("auth-totp", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");

  const enrolled =
    await test.step("sudo, then enroll TOTP; recovery codes once (D2, D3, D9)", async () => {
      expect(
        (await call(s.page, url, "POST", "/api/client/account/mfa/totp/setup")).problem,
        "D9: enrollment needs sudo",
      ).toMatchObject({ status: 403, code: "sudo_required" });
      await sudoPassword(s, password);
      const result = await enrollTotp(s, "totp");
      const status = await apiOK<MfaStatus>(s.page, url, "GET", "/api/client/account/mfa", 200);
      expect(status).toMatchObject({ factors: ["totp"], recovery_codes_remaining: 10 });
      return result;
    });
  const confirmStep = enrolled.device.lastStep as number;

  await test.step("logout; a known password now reaches only the challenge (D38)", async () => {
    await logout(s);
    const login = await loginAs(s, account, password, "mfa_pending");
    expect(login.factors).toEqual(["totp"]);
    expect(await authState(s.page)).toBe("mfa_pending");
    for (const path of ["/api/client/servers", "/api/client/account/mfa", SESSIONS]) {
      expect((await call(s.page, url, "GET", path)).problem, path).toMatchObject({
        status: 403,
        code: "mfa_required",
      });
    }
  });

  await test.step("S-10: the confirm's own code (step s) is refused at the MFA step", async () => {
    const replay = await call(s.page, url, "POST", "/api/client/auth/mfa/totp", {
      code: totpAt(enrolled.device.secret, confirmStep),
    });
    expect(replay.problem).toMatchObject({ status: 422, code: "mfa_invalid" });
    expect(await authState(s.page)).toBe("mfa_pending");
  });

  await test.step("the code of step s + 1 → authenticated on a rotated session ID (D1)", async () => {
    const before = await sessionCookie(s);
    const { code, step } = enrolled.device.next();
    expect(step, "the login right after enrollment uses step now + 1").toBe(confirmStep + 1);
    const result = await apiOK<{ state: string }>(
      s.page,
      url,
      "POST",
      "/api/client/auth/mfa/totp",
      200,
      { code },
    );
    expect(result.state).toBe("authenticated");
    await s.captureSessionCookie();
    expect(await sessionCookie(s), "D1: the session ID rotates").not.toBe(before);
    expect(await authState(s.page)).toBe("authenticated");
    const sessions = await apiOK<{ data: AccountSession[] }>(s.page, url, "GET", SESSIONS, 200);
    expect(sessions.data.find((x) => x.current)).toMatchObject({
      state: "authenticated",
      auth_method: "password",
    });
  });
});

// AC: SPEC-0009 AC-16
test("AC-16 (UI): the login page asks for the TOTP code after the password", async ({
  run: state,
  openSession,
}) => {
  const account = authAccount("totp-ui");
  const password = authPasswordLabel("totp-ui");
  const s = await openSession("auth-totp-ui", { access: "nonPrivileged" });
  await loginAs(s, account, password, "authenticated");
  await sudoPassword(s, password);
  const { device } = await enrollTotp(s, "totp-ui");
  await logout(s);

  await s.page.goto(routes.login);
  const form = loginForm(s.page);
  await form.identifier.fill(account.username);
  await s.untraced(async () => {
    await form.password.fill(secretValue(password));
    await form.submit.click();
  });
  // TASK-0088: the second step is its own route, /login/mfa.
  await s.page.waitForURL((u) => u.pathname === `${routes.login}/mfa`, { timeout: 30_000 });
  const step = mfaStep(s.page);
  await expect(step.code).toBeVisible();
  await expectNoAxeViolations(s.page, "the MFA step of the login page");
  await step.code.fill(device.next().code);
  await step.submit.click();
  await s.page.waitForURL((u) => !u.pathname.startsWith(routes.login), { timeout: 30_000 });
  await s.captureSessionCookie();
  expect(await authState(s.page)).toBe("authenticated");
});

// AC: SPEC-0009 AC-16
test("AC-16: passkey registration and the usernameless login through the virtual authenticator (D6, D47)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const account = authAccount("passkey");
  const password = authPasswordLabel("passkey");
  const s = await openSession("auth-passkey", { access: "nonPrivileged" });
  await s.page.goto("/");
  const authenticator = await addVirtualAuthenticator(s.context, s.page);
  try {
    await loginAs(s, account, password, "authenticated");
    expect(
      (await call(s.page, url, "POST", "/api/client/account/passkeys/options")).problem,
      "D9, T-A02: registering a passkey needs sudo",
    ).toMatchObject({ status: 403, code: "sudo_required" });
    await sudoPassword(s, password);

    await test.step("registration on RP ID localhost with user verification (D6, D9)", async () => {
      const options = await apiOK<WebAuthnRegistrationOptions>(
        s.page,
        url,
        "POST",
        "/api/client/account/passkeys/options",
        200,
      );
      expect(options.public_key.rp.id, "RP ID = the public URL's host").toBe("localhost");
      const credential = await createCredential(s.page, options.public_key);
      const registered = await apiOK<PasskeyRegistered>(
        s.page,
        url,
        "POST",
        "/api/client/account/passkeys",
        201,
        { challenge_id: options.challenge_id, credential, name: "E2E virtual authenticator" },
      );
      expect(registered.passkey.name).toBe("E2E virtual authenticator");
      registerRecoveryCodes("passkey", registered.recovery_codes);
      expect(await authenticator.credentialIds(), "a discoverable credential").toHaveLength(1);
    });

    await logout(s);

    let replayBody: unknown;
    let binding: Cookie | undefined;
    await test.step("usernameless login: UV passkey → authenticated at once (D1)", async () => {
      const options = await apiOK<WebAuthnAssertionOptions>(
        s.page,
        url,
        "POST",
        "/api/client/auth/passkey/options",
        200,
      );
      expect(options.public_key.allowCredentials ?? [], "usernameless (D6)").toEqual([]);
      expect(options.public_key.userVerification).toBe("required");
      const credential = await getAssertion(s.page, options.public_key);
      replayBody = { challenge_id: options.challenge_id, credential };
      // D47: the challenge row is bound to this browser through __Host-halvo_wa.
      binding = (await s.context.cookies()).find((c) => c.name === "__Host-halvo_wa");
      expect(binding, "the options set the __Host-halvo_wa binding cookie").toBeDefined();
      registerSecret("webauthn-binding-cookie", (binding as Cookie).value);
      const result = await apiOK<{ state: string }>(
        s.page,
        url,
        "POST",
        "/api/client/auth/passkey/verify",
        200,
        replayBody,
      );
      expect(result.state, "a UV passkey is both factors").toBe("authenticated");
      await s.captureSessionCookie();
      const sessions = await apiOK<{ data: AccountSession[] }>(s.page, url, "GET", SESSIONS, 200);
      expect(sessions.data.find((x) => x.current)).toMatchObject({ auth_method: "passkey" });
    });

    await test.step("D47: the challenge is single use; a replay with its binding cookie fails", async () => {
      // A fresh browser with the same __Host-halvo_wa cookie: the binding
      // matches, so only the consumed challenge row can refuse the replay.
      const other = await openSession("auth-passkey-replay", { access: "nonPrivileged" });
      await other.context.addCookies([binding as Cookie]);
      const replay = await call(
        other.page,
        url,
        "POST",
        "/api/client/auth/passkey/verify",
        replayBody,
      );
      expect(replay.problem).toMatchObject({ status: 422, code: "challenge_invalid" });
      expect(await authState(other.page)).toBe("none");
    });
  } finally {
    await authenticator.remove();
  }
});

/** The usernameless passkey login of the D6 test, in the session's own browser (its virtual authenticator). */
async function passkeyLogin(s: Session, url: string): Promise<void> {
  const options = await apiOK<WebAuthnAssertionOptions>(
    s.page,
    url,
    "POST",
    "/api/client/auth/passkey/options",
    200,
  );
  const binding = (await s.context.cookies()).find((c) => c.name === "__Host-halvo_wa");
  if (binding !== undefined) registerSecret("webauthn-binding-cookie", binding.value);
  const credential = await getAssertion(s.page, options.public_key);
  const result = await apiOK<{ state: string }>(
    s.page,
    url,
    "POST",
    "/api/client/auth/passkey/verify",
    200,
    { challenge_id: options.challenge_id, credential },
  );
  expect(result.state).toBe("authenticated");
  await s.captureSessionCookie();
}

/**
 * Creates an account API key on /account/api-keys; the first attempt is
 * refused with sudo_required and opens the sudo dialog, `confirm` answers
 * it, and the SPA retries the creation once (useSudo().run). The key is
 * registered the moment the 201 arrives.
 */
async function createKeyThroughSudo(
  s: Session,
  description: string,
  confirm: (sudo: ReturnType<typeof sudoDialog>) => Promise<void>,
): Promise<void> {
  const { page } = s;
  await page.goto("/account/api-keys");
  await page.getByRole("button", { name: "New API key", exact: true }).click();
  await page.getByLabel("Description", { exact: true }).fill(description);
  const isCreate = (r: { request(): { method(): string }; url(): string }) =>
    r.request().method() === "POST" && new URL(r.url()).pathname === "/api/client/account/api-keys";
  const refused = page.waitForResponse(isCreate);
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const first = await refused;
  expect(first.status(), "creating a key without sudo").toBe(403);
  expect(((await first.json()) as { code?: string }).code).toBe("sudo_required");
  const sudo = sudoDialog(page);
  await expect(sudo.dialog).toBeVisible();
  await expect(sudo.method(/^password$/i), "the password is offered too").toBeVisible();
  const created = page.waitForResponse(isCreate);
  await confirm(sudo);
  const second = await created;
  const body = (await second.json().catch(() => ({}))) as { key?: string };
  if (typeof body.key === "string") registerSecret("api-key", body.key);
  expect(second.status(), "the SPA retries the creation once after sudo").toBe(201);
  await expect(sudo.dialog).toBeHidden();
  // The key is shown once in a labelled section of the page, not a dialog.
  const shown = page.getByRole("region", { name: "Your new API key" });
  await expect(shown).toBeVisible();
  await shown.getByRole("button", { name: "I have stored the key" }).click();
  await expect(shown).toBeHidden();
}

test("AC-16 (UI): a passkey and a recovery code confirm sudo in the dialog (D9, D3)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const account = authAccount("sudo-ui");
  const password = authPasswordLabel("sudo-ui");
  const s = await openSession("auth-sudo-ui", { access: "nonPrivileged" });
  await s.page.goto("/");
  const authenticator = await addVirtualAuthenticator(s.context, s.page);
  try {
    let recovery: string[] = [];
    await test.step("a passkey and recovery codes (sudo by password, D9)", async () => {
      await loginAs(s, account, password, "authenticated");
      await sudoPassword(s, password);
      const options = await apiOK<WebAuthnRegistrationOptions>(
        s.page,
        url,
        "POST",
        "/api/client/account/passkeys/options",
        200,
      );
      const credential = await createCredential(s.page, options.public_key);
      const registered = await apiOK<PasskeyRegistered>(
        s.page,
        url,
        "POST",
        "/api/client/account/passkeys",
        201,
        { challenge_id: options.challenge_id, credential, name: "E2E sudo authenticator" },
      );
      recovery = registerRecoveryCodes("sudo-ui", registered.recovery_codes);
      await logout(s);
    });

    await test.step("the dialog confirms with the passkey", async () => {
      await passkeyLogin(s, url);
      await createKeyThroughSudo(s, "E2E sudo by passkey", async (sudo) => {
        await sudo.method(/^passkey$/i).check();
        await sudo.dialog.getByRole("button", { name: "Use passkey", exact: true }).click();
      });
      await expectNoAxeViolations(s.page, "API keys after the passkey sudo");
      await logout(s);
    });

    await test.step("in a new session the dialog confirms with a recovery code, once", async () => {
      await passkeyLogin(s, url);
      const code = recovery[0] as string;
      await createKeyThroughSudo(s, "E2E sudo by recovery code", async (sudo) => {
        await sudo.method(/^recovery code$/i).check();
        await s.untraced(async () => {
          await sudo.dialog.getByRole("textbox", { name: "Recovery code", exact: true }).fill(code);
        });
        await sudo.confirm.click();
      });
      const mfa = await apiOK<MfaStatus>(s.page, url, "GET", "/api/client/account/mfa", 200);
      expect(mfa.recovery_codes_remaining, "the code is used up (D3)").toBe(9);
      await logout(s);
      await passkeyLogin(s, url);
      const again = await s.untraced(() =>
        call(s.page, url, "POST", "/api/client/auth/sudo", { method: "recovery_code", code }),
      );
      expect(again.problem, "a used recovery code confirms nothing").toMatchObject({
        status: 422,
        code: "mfa_invalid",
      });
    });
  } finally {
    await authenticator.remove();
  }
});
