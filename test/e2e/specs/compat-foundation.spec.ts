// SPEC-0016 AC-01, end-to-end part (TASK-0527): the API of Pterodactyl and
// Pelican shares its paths with the native one, on the shipped `halvo serve`.
//
// - The web interface never sends a bearer to the panel, so none of its
//   requests can end up at the compatible API (D1, D2). The API is on, which
//   is its default, while the pages load.
// - A key in the format of another panel gets the answers of that panel, also
//   next to the session cookie of an admin; a path that only Halvo has is a
//   404 of its own (D3). A native key on the same path is answered natively.
// - Without `compat.enabled`, and after it was deleted, the key is refused.
//
// Keys are registered when they appear (S-13).

import { SETTINGS } from "../harness/activity.ts";
import {
  type ApiKeyCreate,
  type ApiKeyCreated,
  apiOK,
  bearer,
  createAccountKey,
  loginAs,
  sudoPassword,
} from "../harness/auth.ts";
import { expect, type Session, test } from "../harness/fixtures.ts";
import { registerSecret } from "../harness/run-state.ts";
import { routes } from "../harness/ui.ts";

test.describe.configure({ mode: "serial" });

const KEYS = "/api/client/account/api-keys";
const ACCOUNT = "/api/client/account";
/** A path of the native API that the other panels do not have. */
const NATIVE_ONLY = "/api/client/servers/1a2b3c4d/console-token";

interface CompatErrors {
  errors: Array<{ code: string; status: string; detail: string; meta?: { halvo_code?: string } }>;
}

async function createCompatKey(root: Session, url: string, body: ApiKeyCreate) {
  const created = await apiOK<ApiKeyCreated>(root.page, url, "POST", KEYS, 201, body);
  registerSecret("api-key", created.key);
  return created;
}

/** The one error of an answer in the shape of the other panels. */
async function compatError(url: string, path: string, key: string, method = "GET") {
  const res = await fetch(new URL(path, url), {
    method,
    headers: { Authorization: `Bearer ${key}`, Accept: "application/json" },
    redirect: "manual",
    signal: AbortSignal.timeout(30_000),
  });
  const { errors } = (await res.json()) as CompatErrors;
  expect(errors, `${method} ${path}`).toHaveLength(1);
  expect(errors[0]?.status).toBe(String(res.status));
  return { status: res.status, code: errors[0]?.code };
}

// AC: SPEC-0016 AC-01
test("AC-01: the web interface sends no bearer to the panel (D1, D2; T-A06)", async ({
  run: state,
  openSession,
}) => {
  const root = await openSession("compat-spa", { access: "privileged" });
  const { page } = root;
  const seen: Array<Promise<{ path: string; bearer: boolean }>> = [];
  page.on("request", (request) => {
    const target = new URL(request.url());
    if (target.origin === new URL(state.panelURL).origin && target.pathname.startsWith("/api/")) {
      seen.push(
        request
          .allHeaders()
          .then((headers) => ({ path: target.pathname, bearer: "authorization" in headers })),
      );
    }
  });
  await loginAs(root, state.admin, "admin-password", "authenticated");
  for (const path of [
    routes.servers,
    routes.account,
    `${routes.account}/api-keys`,
    routes.nodes,
    routes.eggs,
    "/admin/users",
    "/admin/settings",
  ]) {
    await page.goto(path);
    await expect(page.getByRole("heading").first()).toBeVisible({ timeout: 30_000 });
    await page.waitForLoadState("load");
  }
  const requests = await Promise.all(seen);
  const paths = new Set(requests.map((r) => r.path));
  // Both shared prefixes were asked, or the check says nothing.
  expect([...paths].some((p) => p.startsWith("/api/client/"))).toBe(true);
  expect([...paths].some((p) => p.startsWith("/api/application/"))).toBe(true);
  expect(requests.filter((r) => r.bearer).map((r) => r.path)).toEqual([]);
});

// AC: SPEC-0016 AC-01
test("AC-01: a compatible key and the native API do not mix (D1, D3, D12; T-A06)", async ({
  run: state,
  openSession,
}) => {
  const url = state.panelURL;
  const root = await openSession("compat-keys", { access: "privileged" });
  await loginAs(root, state.admin, "admin-password", "authenticated");
  await sudoPassword(root, "admin-password");
  const native = await createAccountKey(root, { description: "e2e compat: native" });

  for (const [format, prefix] of [
    ["pterodactyl", "ptlc_"],
    ["pelican", "pacc_"],
  ] as const) {
    const created = await createCompatKey(root, url, { description: `e2e ${format}`, format });
    expect(created.key.startsWith(prefix), format).toBe(true);

    await test.step(`${format}: its own answers, never the native ones`, async () => {
      expect(await compatError(url, NATIVE_ONLY, created.key, "POST")).toEqual({
        status: 404,
        code: "NotFoundHttpException",
      });
      // The key counts, not the session of the admin next to it.
      const both = await root.page.request.post(NATIVE_ONLY, {
        headers: { Authorization: `Bearer ${created.key}`, Origin: url },
      });
      expect(both.status()).toBe(404);
      expect(((await both.json()) as CompatErrors).errors[0]?.code).toBe("NotFoundHttpException");
      // A native key, and the session alone, on a path that both APIs have.
      const asNative = await bearer<unknown>(native.key, "GET", ACCOUNT, undefined, url);
      expect(asNative.code, "a native problem or none").not.toBe("NotFoundHttpException");
      const account = await apiOK<{ username: string }>(root.page, url, "GET", ACCOUNT, 200);
      expect(account.username).toBe(state.admin.username);
    });

    await test.step(`${format}: refused while the API is off`, async () => {
      const refused = { status: 401, code: "AuthenticationException" };
      await apiOK(root.page, url, "PATCH", SETTINGS, 200, { values: { "compat.enabled": false } });
      try {
        await expect
          .poll(() => compatError(url, NATIVE_ONLY, created.key, "POST"), { timeout: 10_000 })
          .toEqual(refused);
      } finally {
        await apiOK(root.page, url, "PATCH", SETTINGS, 200, { values: { "compat.enabled": true } });
      }
      await expect
        .poll(async () => (await compatError(url, NATIVE_ONLY, created.key, "POST")).status, {
          timeout: 10_000,
        })
        .toBe(404);
      // A path that the other panel has asks for the key first.
      const known = () =>
        fetch(new URL(ACCOUNT, url), {
          headers: { Authorization: `Bearer ${created.key}` },
          signal: AbortSignal.timeout(30_000),
        }).then((res) => res.status);
      expect(await known()).not.toBe(401);
      await apiOK(root.page, url, "DELETE", `${KEYS}/${created.id}`, 204);
      expect(await compatError(url, ACCOUNT, created.key)).toEqual(refused);
    });
  }
  await apiOK(root.page, url, "DELETE", `${KEYS}/${native.id}`, 204);
});
