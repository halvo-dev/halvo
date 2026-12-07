// SPEC-0009 AC-16, enforcement part (TASK-0089): `auth.mfa_required =
// admins` forces a root admin without a factor through first-factor setup
// (D8, D38, D40, D49, D84; ADR-0029).
//
// - The setting is auth trust: only a human root session in sudo mode may
//   change it (D49). `e2e-auth-root` enrolls TOTP first, then sets it.
// - `e2e-auth-root2` (root, no factor) has a session from before the
//   change: its next request finds the policy version changed and the
//   session dropped to `mfa_setup_required` (D40). A fresh login lands there
//   too; only the setup routes and logout answer; TOTP setup with a
//   harness-computed code rotates it to authenticated and shows the recovery
//   codes once (D38). A plain user is not covered by `admins`.
// - The setting goes back to `none` in a finally block: until then every
//   root admin without a factor (the run's e2e-admin included) is held at
//   setup, which is why this project runs after every other auth project.

import { randomBytes } from "node:crypto";
import { patchSettings, setting } from "../harness/activity.ts";
import {
  apiLogin,
  apiOK,
  authAccount,
  authPasswordLabel,
  authState,
  enrollTotp,
  loginAs,
  setupFirstTotp,
  sudoPassword,
} from "../harness/auth.ts";
import { expect, login, test } from "../harness/fixtures.ts";
import { call } from "../harness/network.ts";
import { type PowSolution, powFor } from "../harness/pow.ts";
import { secretValue } from "../harness/run-state.ts";
import { authUi, loginForm, routes } from "../harness/ui.ts";

// AC: SPEC-0009 AC-16
test("AC-16: enforcement admins forces a root admin without a factor through setup (D8, D40)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const root = authAccount("root");
  const rootPassword = authPasswordLabel("root");
  const root2 = authAccount("root2");
  const root2Password = authPasswordLabel("root2");

  const r = await openSession("auth-enforce-root", { access: "nonPrivileged" });
  await loginAs(r, root, rootPassword, "authenticated");
  await sudoPassword(r, rootPassword);
  await enrollTotp(r, "root");

  const early = await openSession("auth-enforce-root2-early", { access: "nonPrivileged" });
  await loginAs(early, root2, root2Password, "authenticated");
  expect((await call(early.page, url, "GET", "/api/application/nodes")).status).toBe(200);

  try {
    await test.step("D49: only a root session in sudo mode changes auth.mfa_required", async () => {
      const saved = await patchSettings(r.page, url, { "auth.mfa_required": "admins" });
      expect(setting(saved, "auth.mfa_required").value).toBe("admins");
    });

    await test.step("D40: the earlier session of the root admin without a factor drops to setup", async () => {
      expect((await call(early.page, url, "GET", "/api/application/nodes")).problem).toMatchObject({
        status: 403,
        code: "mfa_required",
      });
      expect(await authState(early.page)).toBe("mfa_setup_required");
    });

    const fresh = await openSession("auth-enforce-root2", { access: "nonPrivileged" });
    await test.step("a fresh login lands in mfa_setup_required; only setup and logout answer (D38)", async () => {
      await loginAs(fresh, root2, root2Password, "mfa_setup_required");
      for (const path of [
        "/api/client/servers",
        "/api/application/nodes",
        "/api/client/account/mfa",
      ]) {
        expect((await call(fresh.page, url, "GET", path)).problem, path).toMatchObject({
          status: 403,
          code: "mfa_required",
        });
      }
    });

    await test.step("first-factor TOTP setup → authenticated, recovery codes once (D38)", async () => {
      await setupFirstTotp(fresh, "root2");
      expect(await authState(fresh.page)).toBe("authenticated");
      await apiOK(fresh.page, url, "GET", "/api/application/nodes", 200);
    });

    await test.step("a plain user is not covered by admins", async () => {
      const plain = await openSession("auth-enforce-plain", { access: "nonPrivileged" });
      await loginAs(plain, authAccount("keys"), authPasswordLabel("keys"), "authenticated");
    });
  } finally {
    // Back to the default, so no later run state holds a root admin at setup.
    await sudoPassword(r, rootPassword);
    const reset = await patchSettings(r.page, url, { "auth.mfa_required": "none" });
    expect(setting(reset, "auth.mfa_required").value).toBe("none");
  }
});

// SPEC-0009 D15, D48, D59 (TASK-0152 panel, TASK-0154 web): with
// `auth.captcha = pow` the login carries a proof of work of purpose `login`.
// A request without one is 422 captcha_failed; the login page solves it in
// a Web Worker and signs in. The password reset request and the account-setup
// resend take a proof of their own purpose (reset, setup), each once; the
// runner solves those (harness/pow.ts) and the reset page solves its own. A
// root-only setting that every login depends on, so it runs here, in the last
// auth project, and returns to `off` in a finally block.
// AC: SPEC-0009 AC-16
test("AC-16 (D15, D48, D59): with auth.captcha = pow only requests with a proof of work of their purpose pass", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(4 * 60_000);
  const url = state.panelURL;
  const account = authAccount("apikey");
  const password = authPasswordLabel("apikey");
  const admin = await openSession("auth-captcha-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");
  await sudoPassword(admin, "admin-password");
  try {
    const saved = await patchSettings(admin.page, url, {
      "auth.captcha": "pow",
      "auth.captcha.pow_difficulty": 16,
    });
    expect(setting(saved, "auth.captcha").value).toBe("pow");

    const s = await openSession("auth-captcha-user", { access: "nonPrivileged" });
    const bare = await apiLogin(s, account, password);
    expect(bare.problem, "D48: a login without a proof of work").toMatchObject({
      status: 422,
      code: "captcha_failed",
    });
    expect(await authState(s.page)).toBe("none");

    await s.page.goto(routes.login);
    const form = loginForm(s.page);
    await form.identifier.fill(account.username);
    await s.untraced(async () => {
      await form.password.fill(secretValue(password));
      await form.submit.click();
    });
    await s.page.waitForURL((u) => !u.pathname.startsWith(routes.login), {
      timeout: 120_000,
    });
    await s.captureSessionCookie();
    expect(await authState(s.page), "the browser solved the PoW (TASK-0154)").toBe("authenticated");

    await test.step("D15, D48: reset and setup resend need a proof of work of their own purpose", async () => {
      const v = await openSession("auth-captcha-visitor", { access: "nonPrivileged" });
      const email = `e2e-captcha-${randomBytes(4).toString("hex")}@example.test`;
      const post = (path: string, captcha?: PowSolution) =>
        call(v.page, url, "POST", path, captcha === undefined ? { email } : { email, captcha });
      const failed = { status: 422, code: "captcha_failed" };
      const reset = "/api/client/auth/password-reset";
      const resend = "/api/client/auth/account-setup/resend";

      expect((await post(reset)).problem, "reset without a proof").toMatchObject(failed);
      const forLogin = await powFor(v.page, url, "login");
      expect((await post(reset, forLogin)).problem, "a login proof on reset").toMatchObject(failed);
      const forReset = await powFor(v.page, url, "reset");
      expect((await post(reset, forReset)).status, "reset with its proof").toBe(202);
      expect((await post(reset, forReset)).problem, "single use").toMatchObject(failed);

      expect((await post(resend)).problem, "resend without a proof").toMatchObject(failed);
      expect(
        (await post(resend, await powFor(v.page, url, "reset"))).problem,
        "a reset proof on the setup resend",
      ).toMatchObject(failed);
      expect((await post(resend, await powFor(v.page, url, "setup"))).status).toBe(202);

      // TASK-0154: the reset page solves its own challenge in the browser.
      const ui = authUi(v.page);
      await v.page.goto(routes.passwordReset);
      await ui.email.fill(email);
      const answered = v.page.waitForResponse(
        (r) => r.url().endsWith(reset) && r.request().method() === "POST",
      );
      await ui.sendResetLink.click();
      const res = await answered;
      expect(res.request().postDataJSON()?.captcha?.kind, "the page sent a proof").toBe("pow");
      expect(res.status()).toBe(202);
      await expect(ui.checkInbox).toBeVisible();
    });
  } finally {
    const reset = await patchSettings(admin.page, url, { "auth.captcha": "off" });
    expect(setting(reset, "auth.captcha").value).toBe("off");
  }
});
