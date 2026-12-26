// SPEC-0009 AC-15 (TASK-0088): the sudo dialog and the account security page.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { navigation } from "@/features/account/identities-section";
import type { Schemas } from "@/lib/api";
import { makeAccount } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import {
  makeAuthState,
  makeMfaStatus,
  serveAuthState,
  serveSudo,
  stubCredentials,
} from "@/test/auth";
import { deferred } from "@/test/deferred";
import { server } from "@/test/msw";

const CODES = Array.from({ length: 10 }, (_, index) => `zyxwv-tsrq${String(index + 2)}`);

function passkey(overrides: Partial<Schemas["Passkey"]> = {}): Schemas["Passkey"] {
  return {
    id: "pk_01jd0000000000000000000001",
    name: "Laptop",
    created_at: "2026-11-02T12:00:00Z",
    last_used_at: null,
    backup_eligible: true,
    backup_state: true,
    suspect: false,
    ...overrides,
  };
}

function serveSecurity({
  mfa = makeMfaStatus(),
  passkeys = [] as Schemas["Passkey"][],
  identities = [] as Schemas["Identity"][],
  sessions = [] as Schemas["AccountSession"][],
} = {}) {
  signIn();
  server.use(
    onGet("/api/client/account/mfa", () => json(mfa)),
    onGet("/api/client/account/passkeys", () => json({ data: passkeys })),
    onGet("/api/client/account/identities", () => json({ data: identities })),
    onGet("/api/client/account/sessions", () => json({ data: sessions, next_cursor: null })),
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("sudo dialog (SPEC-0009 D9, D64)", () => {
  it("puts Cancel and the method's own button into one footer; Enter submits", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["totp"] }) });
    serveAuthState(makeAuthState());
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/auth/sudo", async ({ request }) => {
        bodies.push(await request.json());
        return problem("invalid_credentials");
      }),
    );
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Create new codes" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    const footerOf = (name: string) =>
      within(dialog).getByRole("button", { name }).closest('[data-slot="dialog-footer"]');
    await within(dialog).findByLabelText("Password", { selector: "input[type=password]" });
    expect(footerOf("Confirm")).not.toBeNull();
    expect(footerOf("Confirm")).toBe(footerOf("Cancel"));

    await user.click(
      within(dialog).getByRole("radio", { name: "Code from your authenticator app" }),
    );
    expect(footerOf("Confirm")).toBe(footerOf("Cancel"));
    await user.type(within(dialog).getByLabelText("6-digit code"), "123456{Enter}");
    await waitFor(() => expect(bodies).toEqual([{ method: "totp", code: "123456" }]));
  });

  it("returns the focus to the button that opened it, with the methods in the cache too", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["totp"] }) });
    serveAuthState(makeAuthState());
    const { user } = renderApp("/account/security");
    const trigger = await screen.findByRole("button", { name: "Create new codes" });
    for (let round = 0; round < 2; round += 1) {
      await user.click(trigger);
      const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" });
      await waitFor(() => expect(dialog).toContainElement(document.activeElement as HTMLElement));
      await user.keyboard("{Escape}");
      await waitFor(() => expect(dialog).not.toBeInTheDocument());
      await waitFor(() => expect(trigger).toHaveFocus());
    }
  });

  // AC: SPEC-0009 AC-15
  it("asks for a confirmation before TOTP setup, then shows the QR code and the codes once", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: [] }) });
    serveAuthState(makeAuthState());
    const sudoBodies: unknown[] = [];
    server.use(
      onPost("/api/client/auth/sudo", async ({ request }) => {
        const body = await request.json();
        sudoBodies.push(body);
        if (body.password !== "correct horse battery staple") return problem("invalid_credentials");
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onPost("/api/client/account/mfa/totp/setup", () =>
        json({
          secret: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          otpauth_uri: "otpauth://totp/Halvo:admin?secret=ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          qr_png: "iVBORw0KGgo=",
        }),
      ),
      onPost("/api/client/account/mfa/totp/confirm", () =>
        json({ recovery_codes: { codes: CODES } }),
      ),
    );
    const { user, queryClient } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Set up authenticator app" }));

    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    // Only the methods the account has: a password and an emailed code here.
    expect(
      within(dialog).getByLabelText("Password", { selector: "input[type=radio]" }),
    ).toBeChecked();
    expect(within(dialog).getByLabelText("Code by email")).toBeInTheDocument();
    expect(within(dialog).queryByLabelText("Passkey")).not.toBeInTheDocument();
    const password = within(dialog).getByLabelText("Password", {
      selector: "input[type=password]",
    });
    await user.type(password, "wrong password");
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The password is not correct.",
    );
    await user.clear(password);
    await user.type(password, "correct horse battery staple");
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    const setup = await screen.findByRole("dialog", { name: "Set up an authenticator app" });
    expect(sudoBodies.at(-1)).toEqual({
      method: "password",
      password: "correct horse battery staple",
    });
    await user.type(within(setup).getByLabelText("Code from the app"), "123456");
    await user.click(within(setup).getByRole("button", { name: "Activate" }));
    expect(await screen.findByRole("heading", { name: "Your recovery codes" })).toBeInTheDocument();
    expect(screen.getByRole("list", { name: "Recovery codes" })).toHaveTextContent(CODES[0] ?? "");
    const cache = serializedQueryCache(queryClient);
    expect(cache).not.toContain(CODES[0]);
    expect(cache).not.toContain("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567");
    expect(cache).not.toContain("correct horse battery staple");
    await user.click(screen.getByRole("button", { name: "I have stored the codes" }));
    expect(screen.queryByRole("heading", { name: "Your recovery codes" })).not.toBeInTheDocument();
    // WCAG 2.4.3: the setup button became "Remove", so the focus goes to the section heading.
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Second factor" })).toHaveFocus(),
    );
  });

  // AC: SPEC-0009 AC-15
  it("cancelling the confirmation runs nothing", async () => {
    serveSecurity();
    serveAuthState(makeAuthState());
    let setups = 0;
    server.use(
      onPost("/api/client/account/mfa/totp/setup", () => {
        setups += 1;
        return problem("internal");
      }),
    );
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Set up authenticator app" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(setups).toBe(0);
    expect(screen.queryByText(/request failed/)).not.toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("offers TOTP, recovery code and the linked provider of the account", async () => {
    serveSecurity({
      mfa: makeMfaStatus({ factors: ["totp"], recovery_codes_remaining: 4 }),
    });
    server.use(
      onGet("/api/client/account", () =>
        json(makeAccount({ has_password: false, email_verified: false })),
      ),
      onGet("/api/client/account/identities", () =>
        json({
          data: [
            {
              id: "ido_01jd0000000000000000000001",
              idp_id: "idp_01jd0000000000000000000001",
              idp_name: "Firmen-Login",
              kind: "oidc" as const,
              external_name: null,
              created_at: "2026-11-03T12:00:00Z",
            },
          ],
        }),
      ),
    );
    serveAuthState(makeAuthState());
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Create new codes" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    expect(within(dialog).queryByLabelText("Password")).not.toBeInTheDocument();
    expect(within(dialog).getByLabelText("Code from your authenticator app")).toBeChecked();
    expect(within(dialog).getByLabelText("Recovery code")).toBeInTheDocument();
    await user.click(within(dialog).getByLabelText("Sign in again with Firmen-Login"));
    expect(
      within(dialog).getByRole("link", { name: "Continue with Firmen-Login" }),
    ).toHaveAttribute("href", "/api/client/auth/sudo/oauth/idp_01jd0000000000000000000001/start");
  });
});

describe("second factors (SPEC-0009 D3, D7, D90)", () => {
  // AC: SPEC-0009 AC-15
  it("explains mfa_last_factor next to the factor and stays on the page", async () => {
    serveSecurity({
      mfa: makeMfaStatus({ factors: ["totp"], required: true, recovery_codes_remaining: 10 }),
    });
    serveSudo();
    server.use(onDelete("/api/client/account/mfa/totp", () => problem("mfa_last_factor")));
    const { user, router } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Remove authenticator app" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Remove the authenticator app?",
    });
    await user.click(within(dialog).getByRole("button", { name: "Remove" }));
    expect(
      await screen.findByText(/This is your last second factor, and this panel requires one/),
    ).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/account/security");
  });

  // AC: SPEC-0009 AC-15
  it("sends an unfinished session (403 mfa_required) to the second step instead", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["totp"], recovery_codes_remaining: 10 }) });
    serveSudo();
    server.use(onDelete("/api/client/account/mfa/totp", () => problem("mfa_required")));
    const { user, router } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Remove authenticator app" }));
    const dialog = await screen.findByRole("alertdialog");
    serveAuthState(makeAuthState({ state: "mfa_pending", factors: ["totp"] }));
    await user.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/login/mfa"));
    expect(router.state.location.search).toEqual({ next: "/account/security" });
  });

  // AC: SPEC-0009 AC-15
  it("regenerates recovery codes and shows them once", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["email"], recovery_codes_remaining: 2 }) });
    serveSudo();
    server.use(onPost("/api/client/account/mfa/recovery-codes", () => json({ codes: CODES })));
    const { user } = renderApp("/account/security");
    expect(
      await screen.findByText("2 of 10 codes left. Each code works once."),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Create new codes" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Create new recovery codes?" });
    await user.click(within(dialog).getByRole("button", { name: "Create new codes" }));
    expect(await screen.findByText(/Your old recovery codes no longer work/)).toBeInTheDocument();
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      CODES[1],
    );
    screen.getByRole("button", { name: "I have stored the codes" }).focus();
    await user.keyboard("{Enter}");
    expect(screen.queryByText(/Your old recovery codes no longer work/)).not.toBeInTheDocument();
    // WCAG 2.4.3: the focus goes back to the button that asked for the new codes.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Create new codes" })).toHaveFocus(),
    );
  });

  // TASK-0492 AC-01, AC-02. WCAG 2.4.3, 4.1.2: the confirmation stays open until the
  // factors are loaded again; meanwhile the codes appear behind the modal, where the
  // page is aria-hidden. Their heading takes the focus only once the dialog is gone.
  it("moves the focus to the codes only after the confirmation closes", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["totp"], recovery_codes_remaining: 2 }) });
    serveSudo();
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    let statusRequests = 0;
    server.use(
      onPost("/api/client/account/mfa/recovery-codes", () => json({ codes: CODES })),
      onGet("/api/client/account/mfa", async () => {
        statusRequests += 1;
        if (statusRequests > 1) await held;
        return json(makeMfaStatus({ factors: ["totp"], recovery_codes_remaining: 10 }));
      }),
    );
    const hiddenFocus: string[] = [];
    const onFocusIn = (event: FocusEvent) => {
      const target = event.target;
      if (target instanceof HTMLElement && target.closest('[aria-hidden="true"], [inert]')) {
        hiddenFocus.push(target.textContent ?? target.tagName);
      }
    };
    document.addEventListener("focusin", onFocusIn);
    try {
      const { user } = renderApp("/account/security");
      await user.click(await screen.findByRole("button", { name: "Create new codes" }));
      const dialog = await screen.findByRole("alertdialog", { name: "Create new recovery codes?" });
      await user.click(within(dialog).getByRole("button", { name: "Create new codes" }));
      // The codes are rendered behind the open confirmation while the refetch is held.
      await waitFor(() => expect(statusRequests).toBe(2));
      const heading = await screen.findByRole("heading", {
        name: "Your recovery codes",
        hidden: true,
      });
      expect(heading.closest('[aria-hidden="true"]')).not.toBeNull();
      // Give the deferred heading focus several frames to (wrongly) fire.
      for (let round = 0; round < 5; round += 1) {
        await new Promise((resolve) => requestAnimationFrame(resolve));
      }
      expect(screen.getByRole("alertdialog", { name: "Create new recovery codes?" })).toBeVisible();
      expect(heading).not.toHaveFocus();
      expect(hiddenFocus).toEqual([]);

      release();
      await waitFor(() =>
        expect(
          screen.queryByRole("alertdialog", { name: "Create new recovery codes?" }),
        ).not.toBeInTheDocument(),
      );
      await waitFor(() =>
        expect(screen.getByRole("heading", { name: "Your recovery codes" })).toHaveFocus(),
      );
      expect(hiddenFocus).toEqual([]);
    } finally {
      document.removeEventListener("focusin", onFocusIn);
      release();
    }
  });

  // AC: SPEC-0009 AC-15
  // WCAG 2.4.3: the focus return never takes the focus
  // from a control the user moved to before the frame, whatever the markup.
  it("leaves the focus where the user moved it before the return frame", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["totp"], recovery_codes_remaining: 2 }) });
    serveSudo();
    server.use(onPost("/api/client/account/mfa/recovery-codes", () => json({ codes: CODES })));
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Create new codes" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Create new recovery codes?" });
    await user.click(within(dialog).getByRole("button", { name: "Create new codes" }));
    const done = await screen.findByRole("button", { name: "I have stored the codes" });
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Your recovery codes" })).toHaveFocus(),
    );
    // Frames run only when the test says so.
    const frames: FrameRequestCallback[] = [];
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((frame) => {
      frames.push(frame);
      return frames.length;
    });
    done.focus();
    await user.keyboard("{Enter}");
    const remove = screen.getByRole("button", { name: "Remove authenticator app" });
    remove.focus();
    for (const frame of frames.splice(0)) frame(performance.now());
    expect(remove).toHaveFocus();
  });

  // AC: SPEC-0009 AC-15
  it("shows the admin notice without a second factor (ADR-0029)", async () => {
    serveSecurity();
    renderApp("/account/security");
    expect(
      await screen.findByText(/You are an administrator without a second factor/),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("shows loading and error states of the factors", async () => {
    signIn();
    server.use(
      onGet("/api/client/account/mfa", () => problem("internal")),
      onGet("/api/client/account/passkeys", () => new Promise<never>(() => {})),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onGet("/api/client/account/sessions", () => json({ data: [], next_cursor: null })),
    );
    renderApp("/account/security");
    expect(await screen.findByText("Your second factors could not be loaded")).toBeInTheDocument();
    expect(screen.getByText("Loading your passkeys…")).toBeInTheDocument();
    expect(screen.getByText("No external account is linked.")).toBeInTheDocument();
  });
});

describe("passkeys (SPEC-0009 D6, D47)", () => {
  // AC: SPEC-0009 AC-15
  it("adds a passkey through navigator.credentials", async () => {
    const { create } = stubCredentials();
    serveSecurity();
    serveSudo();
    let body: Schemas["PasskeyRegistration"] | undefined;
    server.use(
      onPost("/api/client/account/passkeys/options", () =>
        json({
          challenge_id: "wac_01jd0000000000000000000009",
          expires_at: "2026-11-25T10:05:00Z",
          public_key: {
            rp: { id: "localhost", name: "Halvo" },
            user: { id: "dXNy", name: "admin", displayName: "admin" },
            challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk",
            pubKeyCredParams: [{ type: "public-key" as const, alg: -7 }],
          },
        }),
      ),
      onPost("/api/client/account/passkeys", async ({ request }) => {
        body = await request.json();
        return json(
          { passkey: passkey({ name: body.name }), recovery_codes: { codes: CODES } },
          201,
        );
      }),
    );
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Add passkey" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a passkey" });
    const name = within(dialog).getByLabelText("Name of the passkey");
    await user.clear(name);
    await user.type(name, "Telefon");
    await user.click(within(dialog).getByRole("button", { name: "Create passkey" }));
    expect(await screen.findByText("The passkey “Telefon” was added.")).toBeInTheDocument();
    expect(create).toHaveBeenCalledOnce();
    expect(body?.name).toBe("Telefon");
    // The first factor brings the recovery codes (FactorEnrolled, D3).
    expect(screen.getByRole("heading", { name: "Your recovery codes" })).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("renames and removes passkeys; a suspect one can only be removed", async () => {
    stubCredentials();
    serveSecurity({
      passkeys: [
        passkey(),
        passkey({ id: "pk_01jd0000000000000000000002", name: "Alt", suspect: true }),
      ],
    });
    serveSudo();
    const renamed: unknown[] = [];
    server.use(
      onPatch("/api/client/account/passkeys/{passkey_id}", async ({ request, params }) => {
        renamed.push({ id: params.passkey_id, ...(await request.json()) });
        return json(passkey({ name: "Laptop privat" }));
      }),
      onDelete("/api/client/account/passkeys/{passkey_id}", () =>
        problem("identity_last_login_method"),
      ),
    );
    const { user } = renderApp("/account/security");
    expect(await screen.findByText("Blocked")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Rename passkey Alt" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Rename passkey Laptop" }));
    const rename = await screen.findByRole("dialog", { name: "Rename passkey" });
    await user.clear(within(rename).getByLabelText("Name of the passkey"));
    await user.type(within(rename).getByLabelText("Name of the passkey"), "Laptop privat");
    await user.click(within(rename).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(renamed).toEqual([{ id: "pk_01jd0000000000000000000001", name: "Laptop privat" }]);

    await user.click(screen.getByRole("button", { name: "Remove passkey Alt" }));
    const remove = await screen.findByRole("alertdialog");
    await user.click(within(remove).getByRole("button", { name: "Remove" }));
    expect(await within(remove).findByRole("alert")).toHaveTextContent(
      "This is the last way to sign in to the account.",
    );
  });
});

describe("linked accounts and sessions (SPEC-0009 D11, D41, D63, D72)", () => {
  // AC: SPEC-0009 AC-15
  it("links a provider after the sudo check by leaving for the panel's link route", async () => {
    serveSecurity();
    serveSudo();
    server.use(
      onGet("/api/client/auth/oauth/providers", () =>
        json({
          data: [{ id: "idp_01jd0000000000000000000002", kind: "github" as const, name: "GitHub" }],
        }),
      ),
    );
    const assign = vi.spyOn(navigation, "assign").mockImplementation(() => {});
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Link GitHub" }));
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith(
        "/api/client/account/identities/idp_01jd0000000000000000000002/link",
      ),
    );
  });

  // AC: SPEC-0009 AC-15
  it("shows the OAuth failure of a link or IdP sudo from the fragment", async () => {
    serveSecurity();
    renderApp("/account/security#error=oauth_failed");
    expect(await screen.findByText("The external account could not be used")).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("signs out the other sessions with the D72 warning", async () => {
    serveSecurity({
      sessions: [
        {
          id: "ses_01jd0000000000000000000001",
          device_label: "Chrome on macOS",
          ip: "203.0.113.24",
          created_at: "2026-11-24T08:00:00Z",
          last_seen_at: "2026-11-24T10:00:00Z",
          remember: true,
          current: true,
          state: "authenticated",
          auth_method: "password",
        },
        {
          id: "ses_01jd0000000000000000000002",
          device_label: "Firefox on Linux",
          ip: null,
          created_at: "2026-11-24T08:00:00Z",
          last_seen_at: "2026-11-24T09:00:00Z",
          remember: false,
          current: false,
          state: "authenticated",
          auth_method: "oidc",
        },
      ],
    });
    serveSudo();
    server.use(onPost("/api/client/account/sessions/revoke-others", () => json({ revoked: 1 })));
    const { user } = renderApp("/account/security");
    expect(await screen.findByText("This session")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Sign out session Chrome on macOS" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sign out all other sessions" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Sign out all other sessions?" });
    expect(dialog).toHaveTextContent("running consoles, file transfers and SFTP connections end");
    await user.click(within(dialog).getByRole("button", { name: "Sign out" }));
    expect(await screen.findByText("1 session was signed out.")).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("does not trust a browser clock behind the panel's for sudo (F2)", async () => {
    serveSecurity({ mfa: makeMfaStatus({ factors: ["email"], recovery_codes_remaining: 2 }) });
    // The panel is 5 minutes ahead; its sudo ticket ended a minute ago by its own clock.
    const ahead = () => Date.now() + 300_000;
    serveAuthState(makeAuthState({ sudo_until: new Date(ahead() - 60_000).toISOString() }), {
      serverNow: ahead,
    });
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Create new codes" }));
    expect(await screen.findByRole("dialog", { name: "Confirm it is you" })).toBeInTheDocument();
  });

  // AC: SPEC-0009 AC-15
  it("asks again when the sudo window ends while a dialog is open (F2)", async () => {
    serveSecurity({
      sessions: [
        {
          id: "ses_01jd0000000000000000000002",
          device_label: "Firefox on Linux",
          ip: null,
          created_at: "2026-11-24T08:00:00Z",
          last_seen_at: "2026-11-24T09:00:00Z",
          remember: false,
          current: false,
          state: "authenticated",
          auth_method: "password",
        },
      ],
    });
    serveSudo();
    let attempts = 0;
    server.use(
      onDelete("/api/client/account/sessions/{session_id}", () => {
        attempts += 1;
        return attempts === 1 ? problem("sudo_required") : new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/sudo", () =>
        json({ sudo_until: new Date(Date.now() + 900_000).toISOString() }),
      ),
    );
    const { user } = renderApp("/account/security");
    await user.click(
      await screen.findByRole("button", { name: "Sign out session Firefox on Linux" }),
    );
    const confirm = await screen.findByRole("alertdialog");
    await user.click(within(confirm).getByRole("button", { name: "Sign out" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    await user.type(
      await within(sudo).findByLabelText("Password", { selector: "input[type=password]" }),
      "pw",
    );
    await user.click(within(sudo).getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("The session was signed out.")).toBeInTheDocument();
    expect(attempts).toBe(2);
  });
});

it("marks old-domain passkeys and tells the owner to register a replacement", async () => {
  stubCredentials();
  serveSecurity({ passkeys: [passkey({ requires_reregistration: true })] });
  renderApp("/account/security");
  expect(await screen.findByText("Register again")).toBeInTheDocument();
  expect(screen.getByText(/This passkey belongs to the previous panel domain/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Add passkey" })).toBeEnabled();
});

describe("dialogs stay while their request runs", () => {
  it("keeps the TOTP setup open against Cancel and Escape until it can show the error", async () => {
    serveSecurity();
    serveSudo();
    const finished = deferred();
    let requests = 0;
    server.use(
      onPost("/api/client/account/mfa/totp/setup", () =>
        json({
          secret: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          otpauth_uri: "otpauth://totp/Halvo:test?secret=ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
          qr_png: "iVBORw0KGgo=",
        }),
      ),
      onPost("/api/client/account/mfa/totp/confirm", async () => {
        requests += 1;
        await finished.promise;
        return problem("internal");
      }),
    );
    try {
      const { user } = renderApp("/account/security");
      await user.click(await screen.findByRole("button", { name: "Set up authenticator app" }));
      const dialog = await screen.findByRole("dialog", { name: "Set up an authenticator app" });
      await user.type(within(dialog).getByLabelText("Code from the app"), "123456");
      await user.click(within(dialog).getByRole("button", { name: "Activate" }));
      const checking = await within(dialog).findByRole("button", { name: "Checking…" });
      // Not `disabled`: the focus stays on it. A second press sends nothing.
      expect(checking).toHaveAttribute("aria-disabled", "true");
      expect(checking).toHaveFocus();
      await user.click(checking);

      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await user.keyboard("{Escape}");

      finished.resolve();
      expect(await within(dialog).findByRole("alert")).toBeVisible();
      expect(requests).toBe(1);
      // Settled: Cancel works again.
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(dialog).not.toBeInTheDocument());
    } finally {
      finished.resolve();
    }
  });

  it("keeps the passkey dialogs open the same way", async () => {
    stubCredentials();
    serveSecurity({ passkeys: [passkey()] });
    serveSudo();
    let finished = deferred();
    server.use(
      onPost("/api/client/account/passkeys/options", async () => {
        await finished.promise;
        return problem("internal");
      }),
      onPatch("/api/client/account/passkeys/{passkey_id}", async () => {
        await finished.promise;
        return problem("internal");
      }),
    );
    try {
      const { user } = renderApp("/account/security");
      for (const [opener, title, action] of [
        ["Add passkey", "Add a passkey", "Create passkey"],
        ["Rename passkey Laptop", "Rename passkey", "Save"],
      ] as const) {
        finished = deferred();
        await user.click(await screen.findByRole("button", { name: opener }));
        const dialog = await screen.findByRole("dialog", { name: title });
        await user.click(within(dialog).getByRole("button", { name: action }));
        await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
        await user.keyboard("{Escape}");
        finished.resolve();
        expect(await within(dialog).findByRole("alert")).toBeVisible();
        await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
        await waitFor(() => expect(dialog).not.toBeInTheDocument());
      }
    } finally {
      finished.resolve();
    }
  });
});

describe("sudo dialog while the methods load", () => {
  /** Opens the dialog with the last method list held back until `loaded` resolves. */
  async function openLoading(mfa = makeMfaStatus()) {
    serveSecurity({ mfa });
    serveAuthState(makeAuthState());
    const loaded = deferred();
    server.use(
      onGet("/api/client/account/identities", async () => {
        await loaded.promise;
        return json({ data: [] });
      }),
    );
    const { user } = renderApp("/account/security");
    await user.click(await screen.findByRole("button", { name: "Set up authenticator app" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    return { user, dialog, loaded };
  }

  it("lets a key press that began on Cancel finish after they arrived", async () => {
    const { user, dialog, loaded } = await openLoading();
    try {
      const cancel = within(dialog).getByRole("button", { name: "Cancel" });
      cancel.focus();
      expect(cancel).toHaveFocus();
      await user.keyboard("[Space>]");

      loaded.resolve();
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" });
      expect(within(dialog).getByRole("button", { name: "Cancel" })).toBe(cancel);
      expect(cancel).toHaveFocus();
      await user.keyboard("[/Space]");

      await waitFor(() => expect(dialog.isConnected).toBe(false));
    } finally {
      loaded.resolve();
    }
  });

  it("focuses the first field, unless the user already moved in the dialog", async () => {
    const { user, dialog, loaded } = await openLoading();
    try {
      const cancel = within(dialog).getByRole("button", { name: "Cancel" });
      await waitFor(() => expect(cancel).toHaveFocus());
      await user.keyboard("{Shift}");
      loaded.resolve();
      await within(dialog).findByLabelText("Password", { selector: "input[type=password]" });
      expect(cancel).toHaveFocus();
    } finally {
      loaded.resolve();
    }
  });
});

describe("entries that differ only in their time", () => {
  function sameDayTimestamps() {
    const first = new Date(Date.now() - 7 * 86_400_000);
    first.setUTCHours(8, 0, 10, 0);
    const second = new Date(first.getTime() + 30_000);
    return [first.toISOString(), second.toISOString()];
  }

  /** The full time of a row, as its `<time dateTime={at}>` shows it. */
  function shownTime(row: HTMLElement | undefined, at: string | undefined) {
    const times = [...(row?.querySelectorAll("time") ?? [])];
    return times.findLast((time) => time.dateTime === at)?.textContent ?? "missing";
  }

  it("tells two sessions apart in the list and in the confirmation", async () => {
    const stamps = sameDayTimestamps();
    serveSecurity({
      sessions: stamps.map((at, index) => ({
        id: `ses_01jd000000000000000000000${index + 1}`,
        device_label: "Chrome on macOS",
        ip: "203.0.113.24",
        created_at: at,
        last_seen_at: at,
        remember: true,
        current: false,
        state: "authenticated",
        auth_method: "password",
      })),
    });
    serveSudo();

    const { user } = renderApp("/account/security");
    const list = await screen.findByRole("list", { name: "Sessions" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(new Set(rows.map((row) => row.textContent)).size).toBe(2);

    const signOut = within(rows[1] as HTMLElement).getByRole("button");
    const time = shownTime(rows[1], stamps[1]);
    expect(signOut).toHaveAccessibleDescription(expect.stringContaining(time));
    await user.click(signOut);
    expect(await screen.findByRole("alertdialog")).toHaveTextContent(`Signed in ${time} with`);
  });

  it("tells two passkeys of the same name apart in the list and in the confirmation", async () => {
    const stamps = sameDayTimestamps();
    serveSecurity({
      passkeys: stamps.map((at, index) =>
        passkey({
          id: `pk_01jd000000000000000000000${index + 1}`,
          name: "My passkey",
          created_at: at,
        }),
      ),
    });
    serveSudo();

    const { user } = renderApp("/account/security");
    const list = await screen.findByRole("list", { name: "Passkeys" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(new Set(rows.map((row) => row.textContent)).size).toBe(2);

    const remove = within(rows[1] as HTMLElement).getByRole("button", { name: /^Remove/ });
    const time = shownTime(rows[1], stamps[1]);
    expect(remove).toHaveAccessibleDescription(time);
    await user.click(remove);
    expect(await screen.findByRole("alertdialog")).toHaveTextContent(`Added ${time}`);
  });
});
