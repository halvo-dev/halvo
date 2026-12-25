// TASK-0176 (SPEC-0009 D25, D26, D33, D46, D88; P-AUTH-09): the profile, the
// email change request and the account deletion on `/account`.
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { makeAccount, makeSession, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import {
  FAKE_CREDENTIAL_ID,
  makeAuthState,
  makeMfaStatus,
  removeCredentials,
  serveAuthState,
  serveSudo,
  stubCredentials,
} from "@/test/auth";
import { server } from "@/test/msw";

const PASSWORD = "correct horse battery staple";
const SUDO_CHALLENGE = {
  challenge_id: "wac_01jd0000000000000000000009",
  expires_at: "2026-11-25T12:05:00Z",
  public_key: {
    challenge: "Y2hhbGxlbmdlLWJ5dGVzLTAxMjM0NTY3ODk",
    userVerification: "required" as const,
  },
};

afterEach(() => {
  removeCredentials();
  vi.unstubAllGlobals();
});

/** The sudo dialog accepts the password once and the session is in sudo afterwards. */
function serveSudoDialog() {
  serveAuthState(makeAuthState());
  server.use(
    onGet("/api/client/account/mfa", () =>
      json({
        factors: [],
        passkeys: 0,
        recovery_codes_remaining: 0,
        required: false,
        email_verified: true,
      }),
    ),
    onGet("/api/client/account/identities", () => json({ data: [] })),
    onPost("/api/client/auth/sudo", async ({ request }) => {
      const body = await request.json();
      if (body.password !== PASSWORD) return problem("invalid_credentials");
      serveSudo();
      return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
    }),
  );
}

async function confirmSudo(user: ReturnType<typeof renderApp>["user"]) {
  const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
  await user.type(
    await within(dialog).findByLabelText("Password", { selector: "input[type=password]" }),
    PASSWORD,
  );
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
  await waitFor(() =>
    expect(screen.queryByRole("dialog", { name: "Confirm it is you" })).not.toBeInTheDocument(),
  );
}

function profileRegion() {
  return screen.findByRole("region", { name: "Profile" });
}

describe("profile (D25)", () => {
  it("shows the username, the address and whether it is confirmed", async () => {
    signIn();
    server.use(onGet("/api/client/account", () => json(makeAccount({ email_verified: false }))));
    renderApp("/account");
    const region = await profileRegion();
    expect(await within(region).findByLabelText("Username")).toHaveValue("admin");
    expect(within(region).getByText("admin@example.com")).toBeInTheDocument();
    expect(within(region).getByText("Not confirmed")).toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Account sections" });
    expect(within(nav).getByRole("link", { name: "Profile" })).toHaveAttribute(
      "data-status",
      "active",
    );
  });

  it("shows loading and a retry after a failed load", async () => {
    signIn();
    let fail = true;
    server.use(
      onGet("/api/client/account", () => (fail ? problem("internal") : json(makeAccount()))),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    expect(within(region).getByText("Loading your profile…")).toBeInTheDocument();
    expect(await within(region).findByText("Your profile could not be loaded")).toBeInTheDocument();
    fail = false;
    await user.click(within(region).getByRole("button", { name: "Try again" }));
    expect(await within(region).findByLabelText("Username")).toHaveValue("admin");
  });

  it("changes the username after the sudo confirmation and updates the session", async () => {
    signIn();
    serveSudoDialog();
    const bodies: unknown[] = [];
    let username = "admin";
    server.use(
      onGet("/api/client/auth/session", () => json(makeSession(makeUser({ username })))),
      onGet("/api/client/account", () => json(makeAccount({ username }))),
      onPatch("/api/client/account", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (body.username !== undefined) {
          // The first attempt has no sudo yet (D9).
          if (bodies.length === 1) return problem("sudo_required");
          username = body.username;
        }
        return json(makeAccount({ username }));
      }),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("Username");
    await user.clear(input);
    await user.type(input, "  Server-Admin ");
    await user.click(within(region).getByRole("button", { name: "Change username" }));
    await confirmSudo(user);
    expect(
      await within(region).findByText(
        "Your username is now server-admin. Use it for the next sign-in and for SFTP.",
      ),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ username: "server-admin" }, { username: "server-admin" }]);
    expect(within(region).getByLabelText("Username")).toHaveValue("server-admin");
    // The identity header (TASK-0288) shows the new username.
    const identity = screen.getByRole("region", { name: "Your account" });
    expect(await within(identity).findByText("server-admin")).toBeInTheDocument();
  });

  it("checks the username before sending", async () => {
    signIn();
    let calls = 0;
    server.use(
      onPatch("/api/client/account", () => {
        calls += 1;
        return json(makeAccount());
      }),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("Username");
    await user.click(within(region).getByRole("button", { name: "Change username" }));
    expect(within(region).getByText("This is already your username.")).toBeInTheDocument();
    await user.clear(input);
    await user.type(input, "ab");
    await user.click(within(region).getByRole("button", { name: "Change username" }));
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input).toHaveFocus();
    expect(input).toHaveAccessibleDescription(/Use 3 to 32 characters/);
    expect(calls).toBe(0);
  });

  it.each([
    ["conflict", "This username is already taken. Choose another one."],
    [
      "username_change_limited",
      "You can change your username at most 3 times in 30 days. Try again in 60 minutes.",
    ],
    ["rate_limited", "Too many requests. Try again in 60 minutes."],
    ["internal", "An unexpected error occurred on the panel."],
  ] as const)("shows %s for a username change", async (code, text) => {
    signIn();
    serveSudo();
    server.use(onPatch("/api/client/account", () => problem(code, { retryAfterSeconds: 3_600 })));
    const { user } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("Username");
    await user.clear(input);
    await user.type(input, "taken");
    await user.click(within(region).getByRole("button", { name: "Change username" }));
    expect(await within(region).findByText(text)).toBeInTheDocument();
  });
});

describe("email change request (D33, D46)", () => {
  it("sends the confirmation link after sudo and says where it went", async () => {
    signIn();
    serveSudoDialog();
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/account/email", async ({ request }) => {
        bodies.push(await request.json());
        if (bodies.length === 1) return problem("sudo_required");
        return new Response(null, { status: 202 });
      }),
    );
    const { user, queryClient } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("New email address");
    expect(input).toHaveAccessibleDescription(/every session of your account is signed out/);
    await user.type(input, "new@example.org");
    await user.click(within(region).getByRole("button", { name: "Send confirmation link" }));
    await confirmSudo(user);
    const status = await within(region).findByText(/We sent a confirmation link to/);
    expect(status).toHaveTextContent(
      "We sent a confirmation link to new@example.org. Open it within 24 hours to finish the change.",
    );
    expect(bodies).toEqual([{ email: "new@example.org" }, { email: "new@example.org" }]);
    expect(input).toHaveValue("");
    // The address shown stays the current one until the link is opened.
    expect(within(region).getByText("admin@example.com")).toBeInTheDocument();
    expect(serializedQueryCache(queryClient)).not.toContain(PASSWORD);
  });

  it("checks the address before sending", async () => {
    signIn();
    let calls = 0;
    server.use(
      onPost("/api/client/account/email", () => {
        calls += 1;
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("New email address");
    const send = within(region).getByRole("button", { name: "Send confirmation link" });
    await user.click(send);
    expect(within(region).getByText("Enter the new email address.")).toBeInTheDocument();
    expect(input).toHaveFocus();
    await user.type(input, "no-at-sign");
    await user.click(send);
    expect(
      within(region).getByText("Enter a valid email address, for example name@example.com."),
    ).toBeInTheDocument();
    await user.clear(input);
    await user.type(input, "ADMIN@example.com");
    await user.click(send);
    expect(
      within(region).getByText("This is already the email address of your account."),
    ).toBeInTheDocument();
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(calls).toBe(0);
  });

  it.each([
    ["conflict", "This email address cannot be used. Choose another one."],
    [
      "email_change_limited",
      "You can request at most 3 email changes in 24 hours. Try again in 60 minutes.",
    ],
    [
      "mail_not_configured",
      "Mail is not set up yet. An admin can enter an SMTP server in the mail settings.",
    ],
    ["validation_failed", "The panel does not accept this email address. Check it and try again."],
  ] as const)("shows %s for an email change", async (code, text) => {
    signIn();
    serveSudo();
    server.use(
      onPost("/api/client/account/email", () => problem(code, { retryAfterSeconds: 3_600 })),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    await user.type(await within(region).findByLabelText("New email address"), "x@example.org");
    await user.click(within(region).getByRole("button", { name: "Send confirmation link" }));
    expect(await within(region).findByText(text)).toBeInTheDocument();
  });

  it("does nothing when the sudo dialog is cancelled", async () => {
    signIn();
    serveSudoDialog();
    let calls = 0;
    server.use(
      onPost("/api/client/account/email", () => {
        calls += 1;
        return problem("sudo_required");
      }),
    );
    const { user } = renderApp("/account");
    const region = await profileRegion();
    await user.type(await within(region).findByLabelText("New email address"), "x@example.org");
    await user.click(within(region).getByRole("button", { name: "Send confirmation link" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls).toBe(1);
    expect(within(region).queryByRole("alert")).not.toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-43
  it("uses the formal German copy and keeps long text in the card", async () => {
    signIn();
    renderApp("/account", { locale: "de" });
    const region = await screen.findByRole("region", { name: "Profil" });
    expect(await within(region).findByLabelText("Neue E-Mail-Adresse")).toHaveAccessibleDescription(
      /Die Adresse ändert sich erst, wenn Sie den Link öffnen/,
    );
    expect(within(region).getByRole("button", { name: "Bestätigungslink senden" })).toHaveClass(
      "self-start",
    );
    expect(screen.getByRole("region", { name: "Konto löschen" }).textContent ?? "").not.toMatch(
      /\b(du|dein|deine)\b/i,
    );
  });
});

describe("account deletion (D26, D88)", () => {
  async function openDeletion(user: ReturnType<typeof renderApp>["user"]) {
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    return screen.findByRole("alertdialog", { name: "Delete your account permanently?" });
  }

  it("asks for sudo first, then for the password and the username, and signs out", async () => {
    signIn(makeUser({ root_admin: false }));
    serveSudoDialog();
    const bodies: unknown[] = [];
    let logouts = 0;
    server.use(
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => {
        logouts += 1;
        return problem("unauthorized");
      }),
    );
    const { user, router, queryClient } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    await confirmSudo(user);
    const dialog = await screen.findByRole("alertdialog", {
      name: "Delete your account permanently?",
    });
    expect(dialog).toHaveAccessibleDescription(/This cannot be undone/);
    const password = within(dialog).getByLabelText("Password");
    await waitFor(() => expect(password).toHaveFocus());

    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    expect(password).toHaveAccessibleDescription("Enter your password.");
    expect(password).toHaveFocus();
    await user.type(password, PASSWORD);
    const confirmation = within(dialog).getByLabelText("Type your username admin to confirm");
    await user.type(confirmation, "Admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    expect(confirmation).toHaveAccessibleDescription(
      "Type your username exactly as shown to confirm.",
    );
    expect(bodies).toEqual([]);

    await user.clear(confirmation);
    await user.type(confirmation, "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(await screen.findByRole("heading", { level: 1, name: "Account deleted" })).toBeVisible();
    expect(bodies).toEqual([{ password: PASSWORD }]);
    expect(logouts).toBe(1);
    expect(queryClient.getQueryCache().getAll()).toEqual([]);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      PASSWORD,
    );
  });

  it("deletes an account without a password on the sudo confirmation alone (D88)", async () => {
    signIn(makeUser({ root_admin: false }));
    serveSudo();
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () => json(makeAccount({ has_password: false }))),
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })),
    );
    const { user, router } = renderApp("/account");
    const dialog = await openDeletion(user);
    expect(within(dialog).queryByLabelText("Password")).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(bodies).toEqual([{}]);
  });

  it("keeps the dialog open with a wrong password and does not sign out (401 answer)", async () => {
    signIn();
    serveSudo();
    server.use(onDelete("/api/client/account", () => problem("invalid_credentials")));
    const { user, router } = renderApp("/account");
    const dialog = await openDeletion(user);
    const password = within(dialog).getByLabelText("Password");
    await user.type(password, "wrong password");
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() =>
      expect(password).toHaveAccessibleDescription("The password is not correct."),
    );
    expect(password).toHaveAttribute("aria-invalid", "true");
    expect(router.state.location.pathname).toBe("/account");
  });

  it.each([
    [
      "account_owns_servers",
      "You still own servers. Delete them first, or ask an administrator to give them to another user.",
    ],
    [
      "last_root_admin",
      "You are the only root administrator. Make another user a root administrator first, so that the panel can still be managed.",
    ],
    ["rate_limited", "Too many requests. Try again in 60 seconds."],
  ] as const)("explains %s in the dialog", async (code, text) => {
    signIn();
    serveSudo();
    server.use(onDelete("/api/client/account", () => problem(code, { retryAfterSeconds: 60 })));
    const { user, router } = renderApp("/account");
    const dialog = await openDeletion(user);
    await user.type(within(dialog).getByLabelText("Password"), PASSWORD);
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(text);
    expect(router.state.location.pathname).toBe("/account");
  });

  it("hands the focus from Cancel to the password once the methods are loaded", async () => {
    signIn();
    serveSudoDialog();
    let release = () => {};
    const loaded = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      onGet("/api/client/account/identities", async () => {
        await loaded;
        return json({ data: [] });
      }),
    );
    const { user } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await waitFor(() => expect(within(sudo).getByRole("button", { name: "Cancel" })).toHaveFocus());
    release();
    const password = await within(sudo).findByLabelText("Password", {
      selector: "input[type=password]",
    });
    expect(password).toHaveFocus();
  });

  it("opens nothing when the sudo confirmation is cancelled", async () => {
    signIn();
    serveSudoDialog();
    const { user } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.click(within(sudo).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("closes with Cancel and returns focus to the trigger", async () => {
    signIn();
    serveSudo();
    const { user } = renderApp("/account");
    const dialog = await openDeletion(user);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Delete account…" })).toHaveFocus(),
    );
  });

  it("confirms the deletion with a passkey instead of the password (D26)", async () => {
    signIn(makeUser({ root_admin: false }));
    serveSudo();
    const { get } = stubCredentials();
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account/mfa", () =>
        json(makeMfaStatus({ factors: ["passkey"], passkeys: 1 })),
      ),
      onPost("/api/client/auth/sudo/passkey/options", () => json(SUDO_CHALLENGE)),
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })),
    );
    const { user, router } = renderApp("/account");
    const dialog = await openDeletion(user);
    await user.click(await within(dialog).findByRole("radio", { name: "Passkey" }));
    expect(
      within(dialog).queryByLabelText("Password", { selector: "input[type=password]" }),
    ).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(get).toHaveBeenCalledOnce();
    expect(bodies).toHaveLength(1);
    const body = bodies[0] as {
      challenge_id: string;
      credential: { id: string };
      password?: string;
    };
    expect(body.challenge_id).toBe(SUDO_CHALLENGE.challenge_id);
    expect(body.credential.id).toBe(FAKE_CREDENTIAL_ID);
    expect(body.password).toBeUndefined();
  });

  it("keeps the dialog open when the passkey is cancelled", async () => {
    signIn();
    serveSudo();
    stubCredentials({ fail: new DOMException("cancelled", "NotAllowedError") });
    let deletes = 0;
    server.use(
      onGet("/api/client/account/mfa", () =>
        json(makeMfaStatus({ factors: ["passkey"], passkeys: 1 })),
      ),
      onPost("/api/client/auth/sudo/passkey/options", () => json(SUDO_CHALLENGE)),
      onDelete("/api/client/account", () => {
        deletes += 1;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/account");
    const dialog = await openDeletion(user);
    await user.click(await within(dialog).findByRole("radio", { name: "Passkey" }));
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "No passkey was used. The dialog was closed or timed out.",
    );
    expect(deletes).toBe(0);
  });

  it("deletes a passkey-only account: sudo with the passkey, then the username alone (D88)", async () => {
    signIn(makeUser({ root_admin: false }));
    serveAuthState(makeAuthState());
    stubCredentials();
    const sudoBodies: { method: string }[] = [];
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () =>
        json(makeAccount({ has_password: false, email_verified: false })),
      ),
      onGet("/api/client/account/mfa", () =>
        json(makeMfaStatus({ factors: ["passkey"], passkeys: 1, email_verified: false })),
      ),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo/passkey/options", () => json(SUDO_CHALLENGE)),
      onPost("/api/client/auth/sudo", async ({ request }) => {
        sudoBodies.push(await request.json());
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })),
    );
    const { user, router } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    // The passkey is the only method: no password is offered anywhere.
    expect(within(sudo).queryByLabelText("Password")).not.toBeInTheDocument();
    await user.click(await within(sudo).findByRole("button", { name: "Use passkey" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Delete your account permanently?",
    });
    expect(within(dialog).queryByRole("radio")).not.toBeInTheDocument();
    expect(within(dialog).queryByLabelText("Password")).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(sudoBodies.map((body) => body.method)).toEqual(["passkey"]);
    expect(bodies).toEqual([{}]);
  });

  it("deletes an IdP-only account after the re-authentication at the provider (D64, D88)", async () => {
    signIn(makeUser({ root_admin: false }));
    serveAuthState(makeAuthState());
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () =>
        json(makeAccount({ has_password: false, email_verified: false })),
      ),
      onGet("/api/client/account/mfa", () => json(makeMfaStatus({ email_verified: false }))),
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
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })),
    );
    const { user, router } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    const trigger = await within(region).findByRole("button", { name: "Delete account…" });
    await user.click(trigger);
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    expect(
      await within(sudo).findByRole("link", { name: "Continue with Firmen-Login" }),
    ).toHaveAttribute("href", "/api/client/auth/sudo/oauth/idp_01jd0000000000000000000001/start");
    expect(sudo).toHaveTextContent(
      /Go back to the page where you started and start the change again/,
    );
    await user.click(within(sudo).getByRole("button", { name: "Cancel" }));
    // Back from the provider: the session is in sudo, the dialog opens at once.
    serveSudo();
    await user.click(trigger);
    const dialog = await screen.findByRole("alertdialog", {
      name: "Delete your account permanently?",
    });
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(bodies).toEqual([{}]);
  });
});

describe("sudo with password login turned off (D92)", () => {
  function serveRefusingSudo(mfa = makeMfaStatus({ factors: ["totp"] })) {
    serveAuthState(makeAuthState());
    const bodies: { method: string }[] = [];
    server.use(
      onGet("/api/client/account/mfa", () => json(mfa)),
      onGet("/api/client/account/identities", () => json({ data: [] })),
      onPost("/api/client/auth/sudo", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        if (body.method === "password") return problem("mfa_required");
        serveSudo();
        return json({ sudo_until: new Date(Date.now() + 900_000).toISOString() });
      }),
    );
    return bodies;
  }

  it("keeps the refusal in the dialog, then confirms with TOTP and deletes with the password", async () => {
    signIn(makeUser({ root_admin: false }));
    const sudoBodies = serveRefusingSudo();
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () => json(makeAccount({ email_verified: false }))),
      onDelete("/api/client/account", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
      onPost("/api/client/auth/logout", () => new Response(null, { status: 204 })),
    );
    const { user, router } = renderApp("/account");
    const region = await screen.findByRole("region", { name: "Delete account" });
    await user.click(await within(region).findByRole("button", { name: "Delete account…" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(sudo).findByLabelText("Password", { selector: "input[type=password]" }),
      PASSWORD,
    );
    await user.click(within(sudo).getByRole("button", { name: "Confirm" }));
    expect(await within(sudo).findByRole("alert")).toHaveTextContent(
      "Confirming with the password is turned off on this panel. Choose another method above.",
    );
    // The global mfa_required handler does not take the user to the sign-in step.
    expect(router.state.location.pathname).toBe("/account");
    expect(screen.getByRole("dialog", { name: "Confirm it is you" })).toBeInTheDocument();

    await user.click(within(sudo).getByLabelText("Code from your authenticator app"));
    await user.type(within(sudo).getByLabelText("6-digit code"), "123456");
    await user.click(within(sudo).getByRole("button", { name: "Confirm" }));
    const dialog = await screen.findByRole("alertdialog", {
      name: "Delete your account permanently?",
    });
    await user.type(within(dialog).getByLabelText("Password"), PASSWORD);
    await user.type(within(dialog).getByLabelText(/Type your username/), "admin");
    await user.click(within(dialog).getByRole("button", { name: "Delete account permanently" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/account/deleted"));
    expect(sudoBodies.map((body) => body.method)).toEqual(["password", "totp"]);
    expect(bodies).toEqual([{ password: PASSWORD }]);
  });

  it("tells an account without another method how to get one", async () => {
    signIn();
    serveRefusingSudo(makeMfaStatus({ email_verified: false }));
    server.use(
      onGet("/api/client/account", () => json(makeAccount({ email_verified: false }))),
      onPatch("/api/client/account", () => problem("sudo_required")),
    );
    const { user, router } = renderApp("/account");
    const region = await profileRegion();
    const input = await within(region).findByLabelText("Username");
    await user.clear(input);
    await user.type(input, "renamed");
    await user.click(within(region).getByRole("button", { name: "Change username" }));
    const sudo = await screen.findByRole("dialog", { name: "Confirm it is you" });
    await user.type(
      await within(sudo).findByLabelText("Password", { selector: "input[type=password]" }),
      PASSWORD,
    );
    await user.click(within(sudo).getByRole("button", { name: "Confirm" }));
    expect(await within(sudo).findByRole("alert")).toHaveTextContent(
      /Set up a second factor or a passkey, or link a sign-in provider, under Account → Security/,
    );
    expect(router.state.location.pathname).toBe("/account");
  });
});
