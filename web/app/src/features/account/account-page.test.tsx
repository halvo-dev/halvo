import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { makeMfaStatus } from "@/test/auth";
import { server } from "@/test/msw";

const CURRENT = "correct horse battery staple";
const NEXT = "a much longer new passphrase";

async function fill(
  user: ReturnType<typeof renderApp>["user"],
  current: string,
  next: string,
  confirm = next,
) {
  await user.type(await screen.findByLabelText("Current password"), current);
  await user.type(screen.getByLabelText("New password"), next);
  await user.type(screen.getByLabelText("Repeat the new password"), confirm);
  await user.click(screen.getByRole("button", { name: "Change password" }));
}

describe("account page (AC-41, § 7.9)", () => {
  // AC: SPEC-0003 AC-41
  it("changes the password and says which sessions were ended", async () => {
    signIn();
    const bodies: unknown[] = [];
    server.use(
      onPost("/api/client/account/password", async ({ request }) => {
        bodies.push(await request.json());
        return new Response(null, { status: 204 });
      }),
    );
    const { user, queryClient } = renderApp("/account");
    await fill(user, CURRENT, NEXT);
    expect(await screen.findByText("Your password was changed")).toBeInTheDocument();
    expect(
      screen.getByText(/open SFTP connections, file transfers and consoles were ended/),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ current_password: CURRENT, new_password: NEXT }]);
    expect(screen.getByLabelText("Current password")).toHaveValue("");
    const cache = serializedQueryCache(queryClient);
    expect(cache).not.toContain(CURRENT);
    expect(cache).not.toContain(NEXT);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      NEXT,
    );
  });

  // AC: SPEC-0003 AC-41
  it("checks length and confirmation before sending", async () => {
    signIn();
    let calls = 0;
    server.use(
      onPost("/api/client/account/password", () => {
        calls += 1;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/account");
    await fill(user, CURRENT, "short");
    expect(screen.getByLabelText("New password")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("Use 15 to 256 characters.")).toBeInTheDocument();
    await user.clear(screen.getByLabelText("New password"));
    await user.type(screen.getByLabelText("New password"), NEXT);
    await user.click(screen.getByRole("button", { name: "Change password" }));
    expect(screen.getByText("The passwords do not match.")).toBeInTheDocument();
    expect(calls).toBe(0);
  });

  it.each([
    ["invalid_credentials", "The current password is not correct."],
    ["conflict", "Someone else changed this in the meantime. Reload and try again."],
    ["not_implemented", "This is not available on this panel yet."],
  ] as const)("shows %s", async (code, text) => {
    signIn();
    server.use(onPost("/api/client/account/password", () => problem(code)));
    const { user, router } = renderApp("/account");
    await fill(user, CURRENT, NEXT);
    expect(await screen.findByText(text)).toBeInTheDocument();
    // A wrong current password is an answer, not a lost session: no redirect to /login.
    expect(router.state.location.pathname).toBe("/account");
  });

  // AC: SPEC-0003 AC-41
  it("goes to the login page when the session is gone (401 unauthorized, D43)", async () => {
    signIn();
    server.use(onPost("/api/client/account/password", () => problem("unauthorized")));
    const { user, router } = renderApp("/account");
    await fill(user, CURRENT, NEXT);
    await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
  });

  // AC: SPEC-0003 AC-41
  it("shows rate limiting with the wait", async () => {
    signIn();
    server.use(
      onPost("/api/client/account/password", () =>
        problem("rate_limited", { retryAfterSeconds: 90 }),
      ),
    );
    const { user } = renderApp("/account");
    await fill(user, CURRENT, NEXT);
    expect(
      await screen.findByText("Too many attempts. Try again in 90 seconds."),
    ).toBeInTheDocument();
  });

  // AC: SPEC-0003 AC-41
  it("is reachable from the user menu", async () => {
    signIn();
    server.use(onPost("/api/client/account/password", () => new Response(null, { status: 204 })));
    const { user, router } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitem", { name: "Account and password" }));
    await screen.findByRole("heading", { level: 1, name: "Account" });
    expect(router.state.location.pathname).toBe("/account");
  });

  // AC: SPEC-0003 AC-41
  it("sets a first password without the current one and asks for it afterwards (D88)", async () => {
    signIn();
    let hasPassword = false;
    const bodies: unknown[] = [];
    server.use(
      onGet("/api/client/account", () => json(makeAccount({ has_password: hasPassword }))),
      onPost("/api/client/account/password", async ({ request }) => {
        bodies.push(await request.json());
        hasPassword = true;
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp("/account");
    await user.type(await screen.findByLabelText("New password"), NEXT);
    expect(screen.queryByLabelText("Current password")).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Repeat the new password"), NEXT);
    await user.click(screen.getByRole("button", { name: "Change password" }));
    expect(await screen.findByText("Your password was changed")).toBeInTheDocument();
    expect(bodies).toEqual([{ new_password: NEXT }]);
    // has_password is now true: the next change needs the current password.
    expect(await screen.findByLabelText("Current password")).toBeInTheDocument();
  });
});

describe("account identity header (TASK-0288, P-11)", () => {
  it("shows initials, the role, the second-factor state and the member-since date", async () => {
    signIn();
    server.use(
      onGet("/api/client/account", () =>
        json(makeAccount({ username: "anna.berg", created_at: "2026-03-14T10:00:00Z" })),
      ),
      onGet("/api/client/account/mfa", () => json(makeMfaStatus())),
    );
    renderApp("/account");
    const identity = await screen.findByRole("region", { name: "Your account" });
    expect(await within(identity).findByText("anna.berg")).toBeInTheDocument();
    expect(within(identity).getByText("AB")).toHaveAttribute("aria-hidden", "true");
    expect(within(identity).getByText("Root admin")).toBeInTheDocument();
    expect(await within(identity).findByText("No second factor")).toBeInTheDocument();
    expect(within(identity).getByRole("link", { name: "Set one up" })).toHaveAttribute(
      "href",
      "/account/security",
    );
    expect(within(identity).getByText("March 14, 2026")).toHaveAttribute(
      "datetime",
      "2026-03-14T10:00:00Z",
    );
    // Task: TASK-0305 AC-01
    // No section nav for four sections: they sit in two columns from 1280 px.
    expect(screen.queryByRole("navigation", { name: "On this page" })).toBeNull();
    const columns = document.querySelector("[data-account-columns]") as HTMLElement;
    expect(columns.querySelector("#account-password")).not.toBeNull();
    expect(columns.querySelector("#account-delete")).not.toBeNull();
  });

  it("says when a second factor is on", async () => {
    signIn();
    server.use(onGet("/api/client/account/mfa", () => json(makeMfaStatus({ factors: ["totp"] }))));
    renderApp("/account");
    const identity = await screen.findByRole("region", { name: "Your account" });
    expect(await within(identity).findByText("Second factor on")).toBeInTheDocument();
  });
});
