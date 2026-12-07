import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { tokenFromHash } from "@/features/auth/url-token";
import { onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache } from "@/test/app";
import { spyOnConsole } from "@/test/console-spy";
import { server } from "@/test/msw";

const TOKEN = "Zt9cQe0f3lO4vJm2Wb8y6KxN1aR5sD7hP0uG3iE2nLk";
const PASSWORD = "a much longer new passphrase";

/** Captures the bodies of one POST route that answers `status` with no body. */
function capture(
  path: "/api/client/auth/password-reset" | "/api/client/auth/password-reset/confirm",
  status = path === "/api/client/auth/password-reset" ? 202 : 204,
) {
  const bodies: unknown[] = [];
  server.use(
    onPost(path, async ({ request }) => {
      bodies.push(await request.json());
      return new Response(null, { status });
    }),
  );
  return bodies;
}

describe("tokenFromHash (T-B07)", () => {
  it("reads the token from the fragment only", () => {
    expect(tokenFromHash("#token=abc")).toBe("abc");
    expect(tokenFromHash("token=abc")).toBe("abc");
  });

  it("rejects a missing, empty, too long or mangled token", () => {
    expect(tokenFromHash("")).toBeUndefined();
    expect(tokenFromHash("#token=")).toBeUndefined();
    expect(tokenFromHash(`#token=${"a".repeat(129)}`)).toBeUndefined();
    expect(tokenFromHash(`#token=${"a".repeat(128)}`)).toBe("a".repeat(128));
    expect(tokenFromHash("#token=ab%20cd")).toBeUndefined();
    expect(tokenFromHash("#token=ab%00cd")).toBeUndefined();
  });
});

describe("sign-in page links (P-AUTH-02)", () => {
  it("links to the password reset and to a new setup link", async () => {
    const { user, router } = renderApp("/login");
    await user.click(await screen.findByRole("link", { name: "Forgot your password?" }));
    await screen.findByRole("heading", { level: 1, name: "Reset your password" });
    expect(router.state.location.pathname).toBe("/password-reset");
    await user.click(screen.getByRole("link", { name: "Back to sign-in" }));
    await user.click(
      await screen.findByRole("link", { name: "Setup link expired? Request a new one" }),
    );
    expect(router.state.location.pathname).toBe("/account-setup");
  });
});

describe("password reset request (D16)", () => {
  it("shows the same confirmation for every address and moves focus to it", async () => {
    const bodies = capture("/api/client/auth/password-reset");
    const { user } = renderApp("/password-reset");
    await user.type(await screen.findByLabelText("Email address"), "  someone@example.com ");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    const heading = await screen.findByRole("heading", { name: "Check your inbox" });
    await waitFor(() => expect(heading).toHaveFocus());
    const first = screen.getByRole("status").textContent;
    expect(first).toContain("If an account uses this address");
    expect(bodies).toEqual([{ email: "someone@example.com" }]);

    // Another address: the identical text, nothing tells whether an account exists.
    await user.click(screen.getByRole("button", { name: "Use a different address" }));
    const field = screen.getByLabelText("Email address");
    await waitFor(() => expect(field).toHaveFocus());
    await user.type(field, "nobody@example.org");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    await screen.findByRole("heading", { name: "Check your inbox" });
    expect(screen.getByRole("status").textContent).toBe(first);
    expect(bodies).toHaveLength(2);
    expect(screen.getByRole("link", { name: "Request a new setup link" })).toHaveAttribute(
      "href",
      "/account-setup",
    );
  });

  it("checks the address before sending", async () => {
    const bodies = capture("/api/client/auth/password-reset");
    const { user } = renderApp("/password-reset");
    await user.type(await screen.findByLabelText("Email address"), "not-an-address");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    const field = screen.getByLabelText("Email address");
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(field).toHaveAccessibleDescription("Enter the email address of your account.");
    expect(field).toHaveFocus();
    expect(bodies).toEqual([]);
  });

  it("shows the wait of a rate limit and keeps the form", async () => {
    server.use(
      onPost("/api/client/auth/password-reset", () =>
        problem("rate_limited", { retryAfterSeconds: 1800 }),
      ),
    );
    const { user } = renderApp("/password-reset");
    await user.type(await screen.findByLabelText("Email address"), "admin@example.com");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Too many requests for links. Try again in 30 minutes.",
    );
    expect(screen.getByRole("button", { name: "Send reset link" })).toBeInTheDocument();
  });

  it("says so when the request fails", async () => {
    server.use(onPost("/api/client/auth/password-reset", () => problem("internal")));
    const { user } = renderApp("/password-reset");
    await user.type(await screen.findByLabelText("Email address"), "admin@example.com");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "An unexpected error occurred on the panel.",
    );
  });
});

describe("password reset confirm (D16, T-B07)", () => {
  it("sends the link token once, removes it from the URL and never stores it", async () => {
    const consoleSpy = spyOnConsole();
    try {
      const bodies = capture("/api/client/auth/password-reset/confirm");
      const { user, router, queryClient } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
      const field = await screen.findByLabelText("New password");
      await waitFor(() => expect(router.state.location.href).toBe("/password-reset/confirm"));
      queryClient.setQueryData(["session"], { user: { username: "stale" } });
      await user.type(field, PASSWORD);
      await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
      await user.click(screen.getByRole("button", { name: "Save new password" }));

      const heading = await screen.findByRole("heading", { name: "Your password was reset" });
      await waitFor(() => expect(heading).toHaveFocus());
      expect(screen.getByText(/All sessions of the account were signed out/)).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Sign in" })).toHaveAttribute("href", "/login");
      expect(bodies).toEqual([{ token: TOKEN, password: PASSWORD }]);
      // The sessions were ended: nothing of the old session stays cached.
      expect(queryClient.getQueryData(["session"])).toBeUndefined();

      const cache = serializedQueryCache(queryClient);
      expect(cache).not.toContain(TOKEN);
      expect(cache).not.toContain(PASSWORD);
      const storage = JSON.stringify({ ...window.sessionStorage, ...window.localStorage });
      expect(storage).not.toContain(TOKEN);
      expect(storage).not.toContain(PASSWORD);
      expect(router.history.location.href).not.toContain(TOKEN);
      expect(consoleSpy.text()).not.toContain(TOKEN);
      expect(consoleSpy.text()).not.toContain(PASSWORD);
    } finally {
      consoleSpy.restore();
    }
  });

  it("refuses a token in the query, never sends it and removes it from the URL", async () => {
    const bodies = capture("/api/client/auth/password-reset/confirm");
    const { router } = renderApp(`/password-reset/confirm?token=${TOKEN}`);
    expect(
      await screen.findByRole("heading", { name: "This reset link does not work" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
    await waitFor(() => expect(router.state.location.searchStr).toBe(""));
    expect(router.history.location.href).not.toContain(TOKEN);
    expect(bodies).toEqual([]);
  });

  it("checks length and confirmation before sending", async () => {
    const bodies = capture("/api/client/auth/password-reset/confirm");
    const { user } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
    await user.type(await screen.findByLabelText("New password"), "short");
    await user.type(screen.getByLabelText("Repeat the new password"), "short");
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    expect(screen.getByLabelText("New password")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("New password")).toHaveFocus();

    await user.clear(screen.getByLabelText("New password"));
    await user.type(screen.getByLabelText("New password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    const confirm = screen.getByLabelText("Repeat the new password");
    expect(confirm).toHaveAccessibleDescription("The passwords do not match.");
    expect(confirm).toHaveFocus();
    expect(bodies).toEqual([]);
  });

  it("shows the panel's password rejection on the field", async () => {
    server.use(
      onPost("/api/client/auth/password-reset/confirm", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/password", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
    await user.type(await screen.findByLabelText("New password"), PASSWORD);
    await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    await waitFor(() =>
      expect(screen.getByLabelText("New password")).toHaveAttribute("aria-invalid", "true"),
    );
    expect(
      screen.getByText("The panel does not accept this password. Choose another one."),
    ).toBeInTheDocument();
  });

  it("explains a used or expired link and offers a new one", async () => {
    server.use(onPost("/api/client/auth/password-reset/confirm", () => problem("token_invalid")));
    const { user } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
    await user.type(await screen.findByLabelText("New password"), PASSWORD);
    await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    const heading = await screen.findByRole("heading", { name: "This reset link does not work" });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Request a new link" })).toHaveAttribute(
      "href",
      "/password-reset",
    );
  });

  it("treats a validation error on the token as a broken link", async () => {
    server.use(
      onPost("/api/client/auth/password-reset/confirm", () =>
        problem("validation_failed", {
          errors: [{ pointer: "/token", code: "validation_failed" }],
        }),
      ),
    );
    const { user } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
    await user.type(await screen.findByLabelText("New password"), PASSWORD);
    await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    const heading = await screen.findByRole("heading", { name: "This reset link does not work" });
    await waitFor(() => expect(heading).toHaveFocus());
  });

  it("shows the wait of a rate limit and keeps the form", async () => {
    server.use(
      onPost("/api/client/auth/password-reset/confirm", () =>
        problem("rate_limited", { retryAfterSeconds: 120 }),
      ),
    );
    const { user } = renderApp(`/password-reset/confirm#token=${TOKEN}`);
    await user.type(await screen.findByLabelText("New password"), PASSWORD);
    await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Save new password" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Too many attempts. Try again in 2 minutes.",
    );
    expect(screen.getByLabelText("New password")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save new password" })).toBeInTheDocument();
  });

  it("does not offer the form without a token", async () => {
    renderApp("/password-reset/confirm");
    expect(
      await screen.findByRole("heading", { name: "This reset link does not work" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
  });

  it("renders in German", async () => {
    renderApp(`/password-reset/confirm#token=${TOKEN}`, { locale: "de" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Neues Passwort wählen" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Neues Passwort speichern" })).toBeInTheDocument();
  });
});
