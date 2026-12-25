import { screen, waitFor, within } from "@testing-library/react";
import { HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { makeServer, makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

describe("401 handling and the return path (AC-45)", () => {
  // AC: SPEC-0001 AC-45
  it("redirects to /login?next=<route> without a session and returns there after login", async () => {
    let signedIn = false;
    server.use(
      onGet("/api/client/auth/session", () =>
        signedIn
          ? json({
              user: makeUser(),
              expires_at: "2026-12-07T10:00:00Z",
              idle_expires_at: "2026-11-24T10:00:00Z",
            })
          : problem("unauthorized"),
      ),
      onPost("/api/client/auth/login", () => {
        signedIn = true;
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
      onGet("/api/client/servers/{server_id}", ({ params }) =>
        json(makeServer({ id: params.server_id, name: "Lobby" })),
      ),
      onPost("/api/client/servers/{server_id}/console-token", () => problem("node_offline")),
    );
    const { router, user } = renderApp("/servers/srv_01jd0000000000000000000001?tab=1");

    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(router.state.location.pathname).toBe("/login");
    expect(router.state.location.search).toEqual({
      next: "/servers/srv_01jd0000000000000000000001?tab=1",
    });

    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), "correct horse battery staple");
    await user.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByRole("heading", { level: 1, name: "Lobby" })).toBeInTheDocument();
    expect(router.state.location.href).toBe("/servers/srv_01jd0000000000000000000001?tab=1");
  });

  // AC: SPEC-0001 AC-45
  it("a 401 from any later call clears the query cache and goes to /login with the route", async () => {
    signIn();
    let expired = false;
    server.use(
      onGet("/api/client/servers", () =>
        expired ? problem("unauthorized") : json({ data: [makeServer()], next_cursor: null }),
      ),
      onGet("/api/client/servers/{server_id}", () => problem("unauthorized")),
    );
    const { router, queryClient, user } = renderApp("/servers");

    await user.click(await screen.findByRole("link", { name: "Lobby" }));
    expired = true;

    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(router.state.location.search).toEqual({
      next: "/servers/srv_01jd0000000000000000000001",
    });
    // Nothing of the old session stays in the cache (no user, no servers).
    await waitFor(() =>
      expect(
        queryClient
          .getQueryCache()
          .getAll()
          // The login page's public provider list (SPEC-0009 D13) is no session data.
          .filter(
            (query) => query.state.data !== undefined && query.queryKey[0] !== "oauth-providers",
          ),
      ).toEqual([]),
    );
  });

  // AC: SPEC-0001 AC-45
  it("ignores an open-redirect `next` after login", async () => {
    let signedIn = false;
    server.use(
      onGet("/api/client/auth/session", () =>
        signedIn
          ? json({
              user: makeUser(),
              expires_at: "2026-12-07T10:00:00Z",
              idle_expires_at: "2026-11-24T10:00:00Z",
            })
          : problem("unauthorized"),
      ),
      onPost("/api/client/auth/login", () => {
        signedIn = true;
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
    );
    const { router, user } = renderApp("/login?next=%2F%2Fevil.example%2Fsteal");

    await user.type(await screen.findByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), "correct horse battery staple");
    await user.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByRole("heading", { level: 1, name: "Servers" })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/servers");
  });

  // AC: SPEC-0001 AC-45
  it("a wrong password (401 invalid_credentials) does not count as a lost session", async () => {
    server.use(onPost("/api/client/auth/login", () => problem("invalid_credentials")));
    const { router, user } = renderApp("/login?next=%2Fadmin%2Fnodes");

    await user.type(await screen.findByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), "not the password");
    await user.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("is not correct");
    expect(router.state.location.search).toEqual({ next: "/admin/nodes" });
  });

  // AC: SPEC-0001 AC-45
  it("sign out posts logout, clears the cache and shows the login page", async () => {
    signIn();
    let loggedOut = false;
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", () => {
        loggedOut = true;
        return new Response(null, { status: 204 });
      }),
    );
    const { router, queryClient, user } = renderApp("/servers");

    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));

    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(loggedOut).toBe(true);
    expect(router.state.location.pathname).toBe("/login");
    expect(queryClient.getQueryData(["session"])).toBeUndefined();
  });

  it.each([
    ["a network error", () => HttpResponse.error()],
    ["a 500", () => problem("internal")],
    ["a 403 cross_origin_rejected", () => problem("cross_origin_rejected")],
  ])("stays signed in and offers a retry when logout fails with %s (B1)", async (_, failure) => {
    signIn();
    let attempts = 0;
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", () => {
        attempts += 1;
        return attempts === 1 ? failure() : new Response(null, { status: 204 });
      }),
    );
    const { router, queryClient, user } = renderApp("/servers");

    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Sign-out failed");
    expect(alert).toHaveTextContent("You are still signed in.");
    // Not presented as signed out: same page, session still cached.
    expect(router.state.location.pathname).toBe("/servers");
    expect(screen.getByRole("heading", { level: 1, name: "Servers" })).toBeInTheDocument();
    expect(queryClient.getQueryData(["session"])).toBeDefined();

    await user.click(within(alert).getByRole("button", { name: "Try signing out again" }));
    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(attempts).toBe(2);
    expect(queryClient.getQueryData(["session"])).toBeUndefined();
  });

  // AC: SPEC-0001 AC-45
  it("treats a 401 on logout as already signed out", async () => {
    signIn();
    server.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", () => problem("unauthorized")),
    );
    const { router, user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await screen.findByRole("heading", { level: 1, name: "Sign in to Halvo" });
    expect(router.state.location.pathname).toBe("/login");
  });
});
