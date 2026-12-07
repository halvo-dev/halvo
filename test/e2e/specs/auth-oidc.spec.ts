// SPEC-0009 AC-16, OIDC part (TASK-0089): login through an external
// identity provider against the fake provider of the run (tools/fakeidp).
//
// - The provider listens with TLS on loopback; its CA is created per run.
//   The panel reaches it only through a provider row with
//   `allow_private_network` and that CA as `ca_pem` (D78): a second row
//   without the flag never dials (the provider sees no discovery request)
//   and the start answers the neutral SPA redirect.
// - Creating a provider is auth trust (D89): sudo plus a human root session.
// - The user links the identity from the account (sudo, `oauth_link`, D63),
//   logs out and logs in with the provider (`oauth_login`): PKCE S256,
//   state and nonce (D13); the panel's back channel exchanges the code with
//   the client secret and the verifier (the provider counts the exchanges).
// - A replayed callback (the state is single use, 5 min) creates no session
//   and redirects to `/login#error=oauth_failed` (T-A01).
//
// The browser never trusts the run CA: a Playwright route on the panel's
// start routes performs the start and the provider's /authorize from the
// runner's process (the CA pinned, the end user named, the browser's fetch
// metadata kept) and hands the browser the provider's redirect to the
// callback (harness/oidc.ts); the callback and everything after it are real
// top-level navigations. Codes and states are registered as secrets before the browser
// follows them; access and ID tokens never reach the browser.

import { randomBytes } from "node:crypto";
import type { Cookie } from "@playwright/test";
import type { components } from "../../../web/api-client/src/schema.ts";
import {
  type AccountSession,
  apiOK,
  authAccount,
  authPasswordLabel,
  authState,
  type IdentityProvider,
  type IdentityProviderCreate,
  loginAs,
  logout,
  sessionCookie,
  sudoPassword,
} from "../harness/auth.ts";
import { expect, login, type Session, test } from "../harness/fixtures.ts";
import {
  type EndUser,
  type FakeIdp,
  IDP_CLIENT_ID,
  idpGet,
  routeIdp,
  startFakeIdp,
} from "../harness/oidc.ts";
import { readState, registerSecret, secretValue } from "../harness/run-state.ts";

test.describe.configure({ mode: "serial" });

const PROVIDERS = "/api/application/identity-providers";
const CLIENT_SECRET = "idp-client-secret";

let idp: FakeIdp;

test.beforeAll(async () => {
  registerSecret(CLIENT_SECRET, randomBytes(32).toString("base64url"));
  // The flow's own instance: only the panel's callback path is a valid
  // redirect_uri, and the harness check below uses another instance, so its
  // deliberate refusal never shows up in these counters.
  idp = await startFakeIdp(
    CLIENT_SECRET,
    "fakeidp",
    `${readState().panelURL}/api/client/auth/oauth/`,
  );
});
test.afterAll(() => {
  idp?.stop();
});

const providerBody = (
  name: string,
  caPem: string,
  allowPrivate: boolean,
  secret: string,
): IdentityProviderCreate => ({
  kind: "oidc",
  name,
  client_id: IDP_CLIENT_ID,
  client_secret: secret,
  issuer: idp.issuer,
  scopes: ["openid", "email"],
  allowed_algs: ["RS256"],
  allow_private_network: allowPrivate,
  ca_pem: caPem,
  create_users: false,
  link_by_email: false,
  enabled: true,
});

type Identity = components["schemas"]["Identity"];

/** Waits until the redirect chain of a top-level navigation is back on an SPA page. */
async function backInTheSpa(session: Session, panelURL: string): Promise<void> {
  await session.page.waitForURL((u) => u.origin === panelURL && !u.pathname.startsWith("/api/"), {
    timeout: 30_000,
  });
}

/** The Location of a manual (not followed) GET in the session's context. */
async function location(session: Session, path: string): Promise<string | null> {
  const res = await session.page.request.get(path, {
    maxRedirects: 0,
    headers: { "Sec-Fetch-Site": "none" },
  });
  expect(res.status(), `GET ${path}`).toBe(302);
  return res.headers().location ?? null;
}

/** Every request the provider counted (discovery, JWKS, authorize, token, UserInfo). */
async function requestTotal(provider: FakeIdp): Promise<number> {
  return Object.values((await provider.stats()).requests).reduce((a, b) => a + b, 0);
}

// AC: SPEC-0009 AC-16
test("D78 (harness): the fake provider is reachable only with the run CA", async () => {
  const own = await startFakeIdp(CLIENT_SECRET, "fakeidp-harness");
  try {
    await harnessChecks(own);
  } finally {
    own.stop();
  }
});

async function harnessChecks(idp: FakeIdp): Promise<void> {
  const discovery = await idpGet(`${idp.issuer}/.well-known/openid-configuration`, idp.caPem, {});
  expect(discovery.status).toBe(200);
  expect(JSON.parse(discovery.body)).toMatchObject({
    issuer: idp.issuer,
    code_challenge_methods_supported: ["S256"],
  });
  await expect(
    idpGet(`${idp.issuer}/jwks`, undefined, {}),
    "the system roots do not trust the run CA",
  ).rejects.toThrow();
  // A complete authorization request without the harness's end-user headers
  // (what a browser following the redirect sends) gets no code.
  const query = new URLSearchParams({
    response_type: "code",
    client_id: IDP_CLIENT_ID,
    redirect_uri: `${new URL("/cb", "http://localhost").href}`,
    scope: "openid email",
    state: randomBytes(16).toString("base64url"),
    nonce: randomBytes(16).toString("base64url"),
    code_challenge: randomBytes(32).toString("base64url"),
    code_challenge_method: "S256",
  });
  const browserLike = await idpGet(`${idp.issuer}/authorize?${query}`, idp.caPem, {});
  expect(browserLike.status, "no end user without the harness headers").toBe(403);
  expect(browserLike.location).toBeNull();
  expect((await idp.stats()).refused).toEqual({ no_end_user: 1 });
}

// AC: SPEC-0009 AC-16
test("AC-16: OIDC login against the fake provider (D13, D63, D78); a replayed callback fails (T-A01)", async ({
  run: state,
  openSession,
}) => {
  test.setTimeout(6 * 60_000);
  const url = state.panelURL;
  const admin = await openSession("auth-oidc-admin", { access: "privileged" });
  await login(admin, state.admin, "admin-password");

  let provider: IdentityProvider | undefined;
  await test.step("a provider without allow_private_network never dials the loopback IdP (D78)", async () => {
    await sudoPassword(admin, "admin-password");
    // Before the creation: a dial while creating or validating counts too.
    const before = await requestTotal(idp);
    const blocked = await apiOK<IdentityProvider>(admin.page, url, "POST", PROVIDERS, 201, {
      ...providerBody("E2E IdP (no private network)", idp.caPem, false, readClientSecret()),
    });
    const visitor = await openSession("auth-oidc-blocked", { access: "nonPrivileged" });
    const to = await location(visitor, `/api/client/auth/oauth/${blocked.id}/start`);
    expect(to, "the neutral SPA redirect, never the provider").toBe(
      `${url}/login#error=oauth_failed`,
    );
    expect(await requestTotal(idp), "no request of any kind without the flag").toBe(before);
    await apiOK(admin.page, url, "DELETE", `${PROVIDERS}/${blocked.id}`, 204);
  });

  await test.step("the provider with the flag and the run CA (D78, D89); the secret is write-only", async () => {
    provider = await apiOK<IdentityProvider>(admin.page, url, "POST", PROVIDERS, 201, {
      ...providerBody("E2E IdP", idp.caPem, true, readClientSecret()),
    });
    expect(provider).toMatchObject({
      kind: "oidc",
      has_client_secret: true,
      allow_private_network: true,
      redirect_uri: `${url}/api/client/auth/oauth/${provider.id}/callback`,
    });
    expect(JSON.stringify(provider).includes(readClientSecret()), "S-13").toBe(false);
  });
  const idpId = (provider as IdentityProvider).id;

  const account = authAccount("oidc");
  const password = authPasswordLabel("oidc");
  const endUser: EndUser = {
    subject: `e2e-oidc-${randomBytes(4).toString("hex")}`,
    email: account.email,
    emailVerified: true,
  };
  const user = await openSession("auth-oidc-user", { access: "nonPrivileged" });
  const route = await routeIdp(user.page, idp, () => endUser);

  await test.step("link the identity from the account: sudo, then oauth_link (D9, D63)", async () => {
    await loginAs(user, account, password, "authenticated");
    await sudoPassword(user, password);
    const sessionBefore = await sessionCookie(user);
    await user.page.goto(`/api/client/account/identities/${idpId}/link`);
    await backInTheSpa(user, url);
    expect(new URL(user.page.url()).hash, "no oauth_failed").not.toContain("error");
    expect(route.callbacks, "the provider sent the browser back once").toHaveLength(1);
    expect(
      route.callbacks[0]?.startsWith(`${url}/api/client/auth/oauth/${idpId}/callback?`),
      "D13: the fixed callback of this provider, also for oauth_link",
    ).toBe(true);
    expect(await sessionCookie(user), "D63: linking never replaces the session").toBe(
      sessionBefore,
    );
    const identities = await apiOK<{ data: Identity[] }>(
      user.page,
      url,
      "GET",
      "/api/client/account/identities",
      200,
    );
    expect(identities.data.map((i) => [i.idp_id, i.kind])).toEqual([[idpId, "oidc"]]);
  });

  await logout(user);

  let callback = "";
  await test.step("the login page's provider list; then oauth_login → authenticated", async () => {
    const providers = await apiOK<{ data: Array<Record<string, unknown>> }>(
      user.page,
      url,
      "GET",
      "/api/client/auth/oauth/providers",
      200,
    );
    const listed = providers.data.find((p) => p.id === idpId);
    expect(listed, "only id, kind and name").toEqual({ id: idpId, kind: "oidc", name: "E2E IdP" });
    const { tokens: exchanges, refused: refusedBefore } = await idp.stats();
    await user.page.goto(`/api/client/auth/oauth/${idpId}/start`);
    await backInTheSpa(user, url);
    callback = route.callbacks.at(-1) ?? "";
    expect(callback.startsWith(`${url}/api/client/auth/oauth/${idpId}/callback?`)).toBe(true);
    await user.captureSessionCookie();
    expect(await authState(user.page)).toBe("authenticated");
    const sessions = await apiOK<{ data: AccountSession[] }>(
      user.page,
      url,
      "GET",
      "/api/client/account/sessions",
      200,
    );
    expect(sessions.data.find((s) => s.current)).toMatchObject({ auth_method: "oidc" });
    const stats = await idp.stats();
    expect(stats.tokens, "one code exchange with a valid PKCE verifier").toBe(exchanges + 1);
    expect(stats.refused, "no refusal during the login").toEqual(refusedBefore);
  });

  await test.step("T-A01: the callback replayed with its binding cookie fails (single-use state)", async () => {
    // The browser's __Host-halvo_oauth cookie from the moment the provider
    // answered, restored in a fresh browser: the binding matches, so only the
    // consumed state row can refuse it (D13: 5 min, single use).
    const binding = route.bindings.at(-1) ?? null;
    expect(binding, "the start set the __Host-halvo_oauth binding cookie").not.toBeNull();
    const replay = await openSession("auth-oidc-replay", { access: "nonPrivileged" });
    await replay.context.addCookies([binding as Cookie]);
    const exchanges = (await idp.stats()).tokens;
    const res = await replay.page.request.get(callback, { maxRedirects: 0 });
    expect(res.status()).toBe(302);
    expect(res.headers().location).toBe(`${url}/login#error=oauth_failed`);
    expect(await authState(replay.page), "no session from the replay").toBe("none");
    expect((await idp.stats()).tokens, "the replayed code is never exchanged again").toBe(
      exchanges,
    );
  });
});

const readClientSecret = () => secretValue(CLIENT_SECRET);
