// TASK-0176 (SPEC-0009 D46, D80): `/account/email/confirm#token=<token>`.
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache, signIn } from "@/test/app";
import { server } from "@/test/msw";

const TOKEN = "Zm9vYmFyLWVtYWlsLWNoYW5nZS10b2tlbi0wMTIzNDU2Nzg5";

function serveConfirm(answer: () => Response) {
  const bodies: unknown[] = [];
  server.use(
    onPost("/api/client/account/email/confirm", async ({ request }) => {
      bodies.push(await request.json());
      return answer();
    }),
  );
  return bodies;
}

describe("email change confirmation (D46, D80)", () => {
  it("reads the token from the fragment only, strips it and confirms on request", async () => {
    const bodies = serveConfirm(() => new Response(null, { status: 204 }));
    const { user, router, queryClient } = renderApp(`/account/email/confirm#token=${TOKEN}`);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Confirm your new email address" }),
    ).toBeInTheDocument();
    // Removed from the address bar before anything is sent.
    await waitFor(() => expect(router.history.location.href).not.toContain(TOKEN));
    expect(bodies).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Confirm email address" }));
    const outcome = await screen.findByRole("heading", { name: "Your email address was changed" });
    expect(outcome).toHaveFocus();
    expect(
      screen.getByText(
        "Every session of your account was signed out. Sign in again with the new address.",
      ),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ token: TOKEN }]);
    expect(router.history.location.href).not.toContain(TOKEN);
    expect(serializedQueryCache(queryClient)).not.toContain(TOKEN);
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      TOKEN,
    );
    expect(screen.getByRole("link", { name: "Sign in" })).toHaveAttribute("href", "/login");
  });

  it("clears a signed-in browser's cache, because every session ended", async () => {
    signIn();
    serveConfirm(() => new Response(null, { status: 204 }));
    const { user, queryClient } = renderApp(`/account/email/confirm#token=${TOKEN}`);
    queryClient.setQueryData(["account"], { username: "admin" });
    await user.click(await screen.findByRole("button", { name: "Confirm email address" }));
    await screen.findByRole("heading", { name: "Your email address was changed" });
    expect(queryClient.getQueryCache().getAll()).toEqual([]);
  });

  it.each([["token_invalid"], ["conflict"], ["validation_failed"]] as const)(
    "shows the same text for %s and does not go to the login page",
    async (code) => {
      signIn();
      serveConfirm(() => problem(code));
      const { user, router } = renderApp(`/account/email/confirm#token=${TOKEN}`);
      await user.click(await screen.findByRole("button", { name: "Confirm email address" }));
      const heading = await screen.findByRole("heading", {
        name: "This confirmation link does not work",
      });
      expect(heading).toHaveFocus();
      expect(
        screen.getByText(/A confirmation link works once and for 24 hours/),
      ).toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: "Confirm email address" }),
      ).not.toBeInTheDocument();
      // A 401 token_invalid is the link's answer, not a lost session.
      expect(router.state.location.pathname).toBe("/account/email/confirm");
    },
  );

  it.each([
    ["no fragment", "/account/email/confirm"],
    ["a query token", `/account/email/confirm?token=${TOKEN}`],
    ["an empty token", "/account/email/confirm#token="],
    ["a too long token", `/account/email/confirm#token=${"a".repeat(129)}`],
  ])("refuses %s without a request", async (_, path) => {
    const bodies = serveConfirm(() => new Response(null, { status: 204 }));
    const { router } = renderApp(path);
    expect(
      await screen.findByRole("heading", { name: "This confirmation link does not work" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Confirm email address" })).not.toBeInTheDocument();
    await waitFor(() => expect(router.history.location.href).not.toContain("token"));
    expect(bodies).toEqual([]);
  });

  it("shows the IP limit with the wait and lets the user try again", async () => {
    let limited = true;
    const bodies = serveConfirm(() =>
      limited
        ? problem("rate_limited", { retryAfterSeconds: 1_800 })
        : new Response(null, { status: 204 }),
    );
    const { user } = renderApp(`/account/email/confirm#token=${TOKEN}`);
    await user.click(await screen.findByRole("button", { name: "Confirm email address" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Too many attempts from your network. Try again in 30 minutes.",
    );
    limited = false;
    await user.click(screen.getByRole("button", { name: "Confirm email address" }));
    expect(
      await screen.findByRole("heading", { name: "Your email address was changed" }),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ token: TOKEN }, { token: TOKEN }]);
  });

  it("shows a network failure and keeps the button", async () => {
    server.use(onPost("/api/client/account/email/confirm", () => Response.error()));
    const { user } = renderApp(`/account/email/confirm#token=${TOKEN}`);
    await user.click(await screen.findByRole("button", { name: "Confirm email address" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The address could not be confirmed. Check your connection and try again.",
    );
    expect(screen.getByRole("button", { name: "Confirm email address" })).toBeInTheDocument();
  });

  it("uses the formal German copy", async () => {
    serveConfirm(() => problem("token_invalid"));
    const { user } = renderApp(`/account/email/confirm#token=${TOKEN}`, { locale: "de" });
    expect(
      await screen.findByText(/Danach werden alle Sitzungen Ihres Kontos abgemeldet/),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "E-Mail-Adresse bestätigen" }));
    expect(
      await screen.findByRole("heading", { name: "Dieser Bestätigungslink funktioniert nicht" }),
    ).toBeInTheDocument();
    expect(screen.getByText(/Fordern Sie die Änderung in Ihrem Konto erneut an/)).toBeVisible();
  });
});

describe("account deleted page", () => {
  it("says the account is gone and links to the sign-in", async () => {
    renderApp("/account/deleted");
    expect(
      await screen.findByRole("heading", { level: 1, name: "Account deleted" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to sign-in" })).toHaveAttribute("href", "/login");
  });
});
