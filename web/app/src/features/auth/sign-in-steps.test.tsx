// SPEC-0009 AC-15 (TASK-0088): login, the second step for each factor, the
// first-factor setup, the passkey and OAuth buttons and the recovery page.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import type { Schemas } from "@/lib/api";
import { makeAccount, makeSession, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache } from "@/test/app";
import { FAKE_CREDENTIAL_ID, makeAuthState, serveAuthState, stubCredentials } from "@/test/auth";
import { server } from "@/test/msw";

const PASSWORD = "correct horse battery staple";
const CODES = Array.from(
  { length: 10 },
  (_, index) => `abcde-fgh${String(index).padStart(2, "2")}`,
);
const PENDING_EXPIRY = "2026-11-25T10:10:00Z";

function serveServers() {
  server.use(
    onGet("/api/client/auth/session", () => json(makeSession())),
    onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
  );
}

function pending(factors: Schemas["MfaFactorKind"][]) {
  serveAuthState(
    makeAuthState({ state: "mfa_pending", factors, pending_expires_at: PENDING_EXPIRY }),
  );
}

async function signIn(user: ReturnType<typeof renderApp>["user"]) {
  await user.type(await screen.findByLabelText("Username or email address"), "admin");
  await user.type(screen.getByLabelText("Password"), PASSWORD);
  await user.click(screen.getByRole("button", { name: "Sign in" }));
}

describe("second step (SPEC-0009 D1, D7, AC-15)", () => {
  // AC: SPEC-0009 AC-15
  it("continues a password login at the second step and signs in with TOTP", async () => {
    pending(["totp", "email"]);
    serveServers();
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/auth/login", () =>
        json({ state: "mfa_pending" as const, factors: ["totp" as const] }),
      ),
      onPost("/api/client/auth/mfa/totp", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (body.code !== "123456") return problem("mfa_invalid");
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    const { user, router, queryClient } = renderApp("/login?next=/servers");
    await signIn(user);
    expect(await screen.findByLabelText("6-digit code")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 1, name: "Confirm it is you" }),
    ).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/login/mfa");
    // Only the factors the user has, plus a recovery code (D7).
    expect(screen.getByLabelText("Code from your authenticator app")).toBeChecked();
    expect(screen.getByLabelText("Code by email")).toBeInTheDocument();
    expect(screen.queryByLabelText("Passkey")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Recovery code")).toBeInTheDocument();
    expect(screen.getByText(/this step ends at/)).toBeInTheDocument();

    await user.type(screen.getByLabelText("6-digit code"), "111111");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The code is not correct.");
    expect(screen.getByLabelText("6-digit code")).toHaveValue("");
    expect(screen.getByLabelText("6-digit code")).toHaveFocus();

    await user.type(screen.getByLabelText("6-digit code"), "123 456");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(bodies).toEqual([{ code: "111111" }, { code: "123456" }]);
    expect(serializedQueryCache(queryClient)).not.toContain("123456");
  });

  // AC: SPEC-0009 AC-15
  it("checks the code format before sending and shows a lock with its wait", async () => {
    pending(["totp"]);
    let calls = 0;
    server.use(
      onPost("/api/client/auth/mfa/totp", () => {
        calls += 1;
        return problem("mfa_locked", { retryAfterSeconds: 120 });
      }),
    );
    const { user } = renderApp("/login/mfa");
    await user.type(await screen.findByLabelText("6-digit code"), "12ab");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(screen.getByLabelText("6-digit code")).toHaveAccessibleDescription(
      expect.stringContaining("Enter the 6 digits from your authenticator app."),
    );
    expect(calls).toBe(0);
    await user.clear(screen.getByLabelText("6-digit code"));
    await user.type(screen.getByLabelText("6-digit code"), "654321");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(
      await screen.findByText("Too many wrong codes. Try again in 2 minutes."),
    ).toHaveAttribute("role", "alert");
  });

  // AC: SPEC-0009 AC-15
  it("requests and verifies an email code", async () => {
    pending(["email"]);
    serveServers();
    let requested = 0;
    server.use(
      onPost("/api/client/auth/mfa/email/request", () => {
        requested += 1;
        return new Response(null, { status: 202 });
      }),
      onPost("/api/client/auth/mfa/email/verify", async ({ request }) =>
        (await request.json()).code === "12345678"
          ? json({ state: "authenticated" as const, user: makeUser() })
          : problem("mfa_invalid"),
      ),
    );
    const { user, router } = renderApp("/login/mfa");
    await user.click(await screen.findByRole("button", { name: "Send code by email" }));
    const input = await screen.findByLabelText("8-digit code from the email");
    expect(input).toHaveFocus();
    expect(screen.getByRole("button", { name: "Send a new code" })).toBeInTheDocument();
    await user.type(input, "12345678");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(requested).toBe(1);
  });

  // AC: SPEC-0009 AC-15
  it("uses a recovery code in lower case without spaces", async () => {
    pending(["totp"]);
    serveServers();
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/auth/mfa/recovery", async ({ request }) => {
        bodies.push(await request.json());
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    const { user, router } = renderApp("/login/mfa");
    await user.click(
      await screen.findByLabelText("Recovery code", { selector: "input[type=radio]" }),
    );
    await user.type(
      screen.getByLabelText("Recovery code", { selector: "input[type=text]" }),
      "ABCDE-FGH23",
    );
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(bodies).toEqual([{ code: "abcde-fgh23" }]);
  });

  // AC: SPEC-0009 AC-15
  it("confirms with a passkey through navigator.credentials", async () => {
    const { get } = stubCredentials();
    pending(["passkey"]);
    serveServers();
    let verified: Schemas["WebAuthnAssertion"] | undefined;
    server.use(
      onPost("/api/client/auth/mfa/passkey/options", () =>
        json({
          challenge_id: "wac_01jd0000000000000000000001",
          expires_at: PENDING_EXPIRY,
          public_key: {
            challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk",
            userVerification: "preferred" as const,
            allowCredentials: [{ id: FAKE_CREDENTIAL_ID, type: "public-key" as const }],
          },
        }),
      ),
      onPost("/api/client/auth/mfa/passkey/verify", async ({ request }) => {
        verified = await request.json();
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    const { user, router } = renderApp("/login/mfa");
    await user.click(await screen.findByRole("button", { name: "Use passkey" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(get).toHaveBeenCalledOnce();
    expect(verified?.challenge_id).toBe("wac_01jd0000000000000000000001");
    expect(verified?.credential.id).toBe(FAKE_CREDENTIAL_ID);
  });

  // AC: SPEC-0009 AC-15
  it("explains a cancelled passkey dialog and stays on the step", async () => {
    stubCredentials({ fail: new DOMException("cancelled", "NotAllowedError") });
    pending(["passkey"]);
    server.use(
      onPost("/api/client/auth/mfa/passkey/options", () =>
        json({
          challenge_id: "wac_01jd0000000000000000000001",
          expires_at: PENDING_EXPIRY,
          public_key: { challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk" },
        }),
      ),
    );
    const { user } = renderApp("/login/mfa");
    await user.click(await screen.findByRole("button", { name: "Use passkey" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "No passkey was used. The dialog was closed or timed out.",
    );
  });

  // AC: SPEC-0009 AC-15
  it("shows the end of the pending session instead of a dead form (D38)", async () => {
    pending(["totp"]);
    server.use(onPost("/api/client/auth/mfa/totp", () => problem("unauthorized")));
    const { user, router } = renderApp("/login/mfa");
    await user.type(await screen.findByLabelText("6-digit code"), "123456");
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(
      await screen.findByRole("heading", { name: "This sign-in step has ended" }),
    ).toHaveFocus();
    expect(screen.getByRole("link", { name: "Sign in again" })).toHaveAttribute("href", "/login");
    // A 401 of the step is an answer: no redirect loop to /login?next=.
    expect(router.state.location.pathname).toBe("/login/mfa");
  });

  // AC: SPEC-0009 AC-15
  it("without a session the step says it ended", async () => {
    serveAuthState({ state: "none" });
    renderApp("/login/mfa");
    expect(
      await screen.findByRole("heading", { name: "This sign-in step has ended" }),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("forwards a setup-required session from the second step to the setup", async () => {
    serveAuthState(
      makeAuthState({ state: "mfa_setup_required", pending_expires_at: PENDING_EXPIRY }),
    );
    const { router } = renderApp("/login/mfa");
    await waitFor(() => expect(router.state.location.pathname).toBe("/login/setup"));
  });

  // AC: SPEC-0009 AC-15
  it("sends a pending session from any app page to the second step (403 mfa_required)", async () => {
    pending(["totp"]);
    server.use(onGet("/api/client/auth/session", () => problem("mfa_required")));
    const { router } = renderApp("/servers");
    await waitFor(() => expect(router.state.location.pathname).toBe("/login/mfa"));
    expect(router.state.location.search).toEqual({ next: "/servers" });
    expect(await screen.findByLabelText("6-digit code")).toBeInTheDocument();
  });
});

describe("first-factor setup (SPEC-0009 D8, D38, AC-15)", () => {
  function setupRequired() {
    serveAuthState(
      makeAuthState({ state: "mfa_setup_required", pending_expires_at: PENDING_EXPIRY }),
    );
  }

  // AC: SPEC-0009 AC-15
  it("enrolls TOTP, shows the recovery codes once and then signs in", async () => {
    setupRequired();
    serveServers();
    server.use(
      onPost("/api/client/auth/login", () =>
        json({ state: "mfa_setup_required" as const, factors: [] }),
      ),
      onPost("/api/client/auth/setup/totp", () =>
        json({
          secret: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          otpauth_uri: "otpauth://totp/Halvo:admin?secret=ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          qr_png: "iVBORw0KGgo=",
        }),
      ),
      onPost("/api/client/auth/setup/totp/confirm", () =>
        json({
          state: "authenticated" as const,
          user: makeUser(),
          recovery_codes: { codes: CODES },
        }),
      ),
    );
    const { user, router, queryClient } = renderApp("/login");
    await signIn(user);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Set up a second factor" }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Use an authenticator app" }));
    expect(
      await screen.findByRole("img", { name: "QR code for your authenticator app" }),
    ).toHaveAttribute("src", "data:image/png;base64,iVBORw0KGgo=");
    expect(screen.getByText("ABCD EFGH IJKL MNOP QRST UVWX YZ23 4567")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Code from the app"), "123456");
    await user.click(screen.getByRole("button", { name: "Activate" }));

    const heading = await screen.findByRole("heading", { name: "Your recovery codes" });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(screen.getAllByRole("listitem").map((item) => item.textContent)).toEqual(CODES);
    // T-B07: the secret and the codes never reach the cache or browser storage.
    const stored = JSON.stringify({ ...window.sessionStorage, ...window.localStorage });
    for (const secret of [CODES[0] ?? "", "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"]) {
      expect(serializedQueryCache(queryClient)).not.toContain(secret);
      expect(stored).not.toContain(secret);
    }
    await user.click(screen.getByRole("button", { name: "I have stored the codes, continue" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
  });

  // AC: SPEC-0009 AC-15
  it("enrolls a passkey with a name", async () => {
    const { create } = stubCredentials();
    setupRequired();
    serveServers();
    let body: Schemas["PasskeyRegistration"] | undefined;
    server.use(
      onPost("/api/client/auth/setup/passkey/options", () =>
        json({
          challenge_id: "wac_01jd0000000000000000000002",
          expires_at: PENDING_EXPIRY,
          public_key: {
            rp: { id: "localhost", name: "Halvo" },
            user: { id: "dXNy", name: "admin", displayName: "admin" },
            challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk",
            pubKeyCredParams: [{ type: "public-key" as const, alg: -7 }],
          },
        }),
      ),
      onPost("/api/client/auth/setup/passkey", async ({ request }) => {
        body = await request.json();
        return json({
          state: "authenticated" as const,
          user: makeUser(),
          recovery_codes: { codes: CODES },
        });
      }),
    );
    const { user } = renderApp("/login/setup");
    // P-12 (TASK-0298): with passkey support the passkey is the one recommended choice.
    const choices = within(await screen.findByRole("list", { name: "Second factors" }));
    expect(choices.getAllByRole("listitem")[0]).toHaveTextContent("Use a passkey");
    expect(choices.getByText(/^Recommended:/)).toBeVisible();
    await user.click(await screen.findByRole("button", { name: "Use a passkey" }));
    const name = screen.getByLabelText("Name of the passkey");
    await user.clear(name);
    await user.type(name, "Arbeitslaptop");
    await user.click(screen.getByRole("button", { name: "Create passkey" }));
    expect(await screen.findByRole("heading", { name: "Your recovery codes" })).toBeInTheDocument();
    expect(create).toHaveBeenCalledOnce();
    expect(body?.name).toBe("Arbeitslaptop");
    expect(body?.challenge_id).toBe("wac_01jd0000000000000000000002");
  });

  // AC: SPEC-0009 AC-15
  it("explains that email codes need a confirmed address", async () => {
    setupRequired();
    server.use(onPost("/api/client/auth/setup/email", () => problem("mail_not_configured")));
    const { user } = renderApp("/login/setup");
    await user.click(await screen.findByRole("button", { name: "Receive codes by email" }));
    await user.click(screen.getByRole("button", { name: "Send code by email" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Mail is not set up yet.");
  });

  // AC: SPEC-0009 AC-15
  it("shows German text with the formal address", async () => {
    setupRequired();
    renderApp("/login/setup", { locale: "de" });
    expect(
      await screen.findByText(/Richten Sie jetzt einen ein, um die Anmeldung abzuschließen/),
    ).toBeInTheDocument();
  });
});

describe("login page extras (SPEC-0009 D6, D13, D14)", () => {
  // AC: SPEC-0009 AC-15
  it("signs in usernameless with a passkey", async () => {
    stubCredentials();
    serveServers();
    server.use(
      onGet("/api/client/auth/oauth/providers", () => json({ data: [] })),
      onPost("/api/client/auth/passkey/options", () =>
        json({
          challenge_id: "wac_01jd0000000000000000000003",
          expires_at: PENDING_EXPIRY,
          public_key: {
            challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk",
            userVerification: "required" as const,
          },
        }),
      ),
      onPost("/api/client/auth/passkey/verify", () =>
        json({ state: "authenticated" as const, user: makeUser() }),
      ),
    );
    const { user, router } = renderApp("/login");
    await user.click(await screen.findByRole("button", { name: "Sign in with a passkey" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
  });

  // AC: SPEC-0009 AC-15
  it("hides the passkey button without WebAuthn and lists the OAuth providers as links", async () => {
    server.use(
      onGet("/api/client/auth/oauth/providers", () =>
        json({
          data: [
            { id: "idp_01jd0000000000000000000001", kind: "oidc" as const, name: "Firmen-Login" },
          ],
        }),
      ),
    );
    renderApp("/login");
    expect(await screen.findByRole("link", { name: "Sign in with Firmen-Login" })).toHaveAttribute(
      "href",
      "/api/client/auth/oauth/idp_01jd0000000000000000000001/start",
    );
    expect(
      screen.queryByRole("button", { name: "Sign in with a passkey" }),
    ).not.toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("shows the neutral OAuth failure from the fragment and removes it", async () => {
    server.use(onGet("/api/client/auth/oauth/providers", () => json({ data: [] })));
    const { router } = renderApp("/login#error=oauth_failed");
    expect(
      await screen.findByText("Signing in with the external account did not work"),
    ).toBeInTheDocument();
    await waitFor(() => expect(router.state.location.hash).toBe(""));
  });
});

describe("recovery link (SPEC-0009 D45, D80)", () => {
  const TICKET = "recovery-ticket-0123456789abcdefghijklmnop";
  const NEW = "a brand new passphrase for the panel";

  // AC: SPEC-0009 AC-15
  it("reads the ticket from the fragment, removes it and continues at the setup", async () => {
    serveAuthState(
      makeAuthState({ state: "mfa_setup_required", pending_expires_at: PENDING_EXPIRY }),
    );
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/auth/recover", async ({ request }) => {
        bodies.push(await request.json());
        return json({ state: "mfa_setup_required" as const, factors: [] });
      }),
    );
    const { user, router } = renderApp(`/recover#token=${TICKET}`);
    await waitFor(() => expect(router.state.location.hash).toBe(""));
    await user.type(await screen.findByLabelText("New password"), NEW);
    await user.type(screen.getByLabelText("Repeat the new password"), NEW);
    await user.click(screen.getByRole("button", { name: "Save password and sign in" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/login/setup"));
    expect(bodies).toEqual([{ ticket: TICKET, new_password: NEW }]);
  });

  // AC: SPEC-0009 AC-15
  it("refuses a ticket in the query", async () => {
    let calls = 0;
    server.use(
      onPost("/api/client/auth/recover", () => {
        calls += 1;
        return problem("recovery_ticket_invalid");
      }),
    );
    renderApp(`/recover?token=${TICKET}`);
    expect(
      await screen.findByRole("heading", { name: "This recovery link does not work" }),
    ).toBeInTheDocument();
    expect(calls).toBe(0);
  });

  // AC: SPEC-0009 AC-15
  it("shows a used ticket as an invalid link", async () => {
    server.use(onPost("/api/client/auth/recover", () => problem("recovery_ticket_invalid")));
    const { user } = renderApp(`/recover#token=${TICKET}`);
    await user.type(await screen.findByLabelText("New password"), NEW);
    await user.type(screen.getByLabelText("Repeat the new password"), NEW);
    await user.click(screen.getByRole("button", { name: "Save password and sign in" }));
    expect(
      await screen.findByRole("heading", { name: "This recovery link does not work" }),
    ).toHaveFocus();
  });
});

// Task: TASK-0600 AC-01
describe("the page after a sign-in (redirect_to_admin)", () => {
  afterEach(() => window.sessionStorage.clear());

  const MARK = "halvo.sign-in-without-target";
  const PROVIDER = { id: "idp_01jd0000000000000000000001", kind: "oidc" as const, name: "Firma" };

  /** A panel where every password signs in; the account wants the admin area. */
  function serveStart({ root = true, wanted = true, grants = false, signedIn = false } = {}) {
    const user = makeUser({ root_admin: root });
    const base = makeAccount({ root_admin: root });
    let session = signedIn;
    serveServers();
    server.use(
      onGet("/api/client/auth/oauth/providers", () => json({ data: [PROVIDER] })),
      onGet("/api/client/auth/session", () =>
        session ? json(makeSession(user)) : problem("unauthorized"),
      ),
      onPost("/api/client/auth/login", () => {
        session = true;
        return json({ state: "authenticated" as const, user });
      }),
      onGet("/api/client/account", () =>
        json({ ...base, preferences: { ...base.preferences, redirect_to_admin: wanted } }),
      ),
      onGet("/api/client/account/admin-grants", () =>
        json({
          root,
          grants: grants
            ? [{ permission: "admin.nodes.read" as const, scope: { all: true, node_ids: [] } }]
            : [],
          auth_version: 1,
        }),
      ),
    );
  }

  async function signInAt(path: string) {
    const app = renderApp(path);
    await signIn(app.user);
    await waitFor(() => expect(app.router.state.location.pathname).not.toMatch(/^\/login/));
    return app.router.state.location.href;
  }

  it("is the admin area for a root admin who wants it", async () => {
    serveStart();
    expect(await signInAt("/login")).toBe("/admin");
  });

  it("is the admin area for a role holder too", async () => {
    serveStart({ root: false, grants: true });
    expect(await signInAt("/login")).toBe("/admin");
  });

  it.each([
    ["without the preference", { wanted: false }],
    ["without admin rights", { root: false }],
  ])("is the server list %s", async (_, options) => {
    serveStart(options);
    expect(await signInAt("/login")).toBe("/servers");
  });

  it("is always the page that was asked for", async () => {
    serveStart();
    expect(await signInAt("/account/security")).toBe("/account/security");
  });

  it("is the server list if that was asked for", async () => {
    serveStart();
    expect(await signInAt("/servers")).toBe("/servers");
  });

  it("does not take the bare panel address for a page", async () => {
    serveStart();
    expect(await signInAt("/")).toBe("/admin");
  });

  it.each(["https://evil.example/admin", "//evil.example", "/\\evil.example"])(
    "never leaves the panel for %s",
    async (next) => {
      serveStart();
      expect(await signInAt(`/login?next=${encodeURIComponent(next)}`)).toBe("/admin");
    },
  );

  it("is the server list when the account cannot be read", async () => {
    serveStart();
    server.use(onGet("/api/client/account", () => problem("internal")));
    expect(await signInAt("/login")).toBe("/servers");
  });

  it("opens the server list at the bare address in a running session", async () => {
    serveStart({ signedIn: true });
    const { router } = renderApp("/");
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
  });

  /** Follows the provider's link without leaving the test page. */
  async function leaveForProvider(path: string) {
    const { user, unmount } = renderApp(path);
    const link = await screen.findByRole("link", { name: "Sign in with Firma" });
    link.addEventListener("click", (event) => event.preventDefault());
    await user.click(link);
    unmount();
  }

  it("follows an external sign-in without a target, once", async () => {
    serveStart();
    await leaveForProvider("/login");
    // The mark holds no address.
    expect(window.sessionStorage.getItem(MARK)).toBe("1");
    serveStart({ signedIn: true });
    const back = renderApp("/");
    await waitFor(() => expect(back.router.state.location.pathname).toBe("/admin"));
    expect(window.sessionStorage.getItem(MARK)).toBeNull();
    back.unmount();
    const later = renderApp("/");
    await waitFor(() => expect(later.router.state.location.pathname).toBe("/servers"));
  });

  it("leaves no mark for an external sign-in with a target", async () => {
    serveStart();
    await leaveForProvider("/login?next=/account");
    expect(window.sessionStorage.getItem(MARK)).toBeNull();
  });

  it("forgets the mark with another sign-in and with a sign-out", async () => {
    serveStart();
    window.sessionStorage.setItem(MARK, "1");
    await signInAt("/login");
    expect(window.sessionStorage.getItem(MARK)).toBeNull();

    window.sessionStorage.setItem(MARK, "1");
    server.use(onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })));
    fireEvent.click(screen.getByRole("button", { name: /^User menu/ }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await waitFor(() => expect(window.sessionStorage.getItem(MARK)).toBeNull());
  });
});
