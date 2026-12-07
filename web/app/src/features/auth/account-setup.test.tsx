import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { onPost, problem } from "@/mocks/http";
import { renderApp, serializedQueryCache } from "@/test/app";
import { spyOnConsole } from "@/test/console-spy";
import { server } from "@/test/msw";

const TOKEN = "q3Lr8VwX0bN6mZc1Hk5Tj9Fd2Gs7Ya4Pe0Ru6Io8Uy1";
const PASSWORD = "four random words make a passphrase";

function captureSetup() {
  const bodies: unknown[] = [];
  server.use(
    onPost("/api/client/auth/account-setup", async ({ request }) => {
      bodies.push(await request.json());
      return new Response(null, { status: 204 });
    }),
  );
  return bodies;
}

function captureResend() {
  const bodies: unknown[] = [];
  server.use(
    onPost("/api/client/auth/account-setup/resend", async ({ request }) => {
      bodies.push(await request.json());
      return new Response(null, { status: 202 });
    }),
  );
  return bodies;
}

async function choosePassword(user: ReturnType<typeof renderApp>["user"]) {
  await user.type(await screen.findByLabelText("New password"), PASSWORD);
  await user.type(screen.getByLabelText("Repeat the new password"), PASSWORD);
  await user.click(screen.getByRole("button", { name: "Set up account" }));
}

describe("account setup (D15, T-B07)", () => {
  it("sets the password with the link token and never keeps the token", async () => {
    const consoleSpy = spyOnConsole();
    try {
      const bodies = captureSetup();
      const { user, router, queryClient } = renderApp(`/account-setup#token=${TOKEN}`);
      expect(
        await screen.findByRole("heading", { level: 1, name: "Set up your account" }),
      ).toBeInTheDocument();
      await waitFor(() => expect(router.state.location.href).toBe("/account-setup"));
      await choosePassword(user);
      const heading = await screen.findByRole("heading", { name: "Your account is set up" });
      await waitFor(() => expect(heading).toHaveFocus());
      expect(screen.getByRole("link", { name: "Sign in" })).toHaveAttribute("href", "/login");
      expect(bodies).toEqual([{ token: TOKEN, password: PASSWORD }]);
      const cache = serializedQueryCache(queryClient);
      expect(cache).not.toContain(TOKEN);
      expect(cache).not.toContain(PASSWORD);
      expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
        TOKEN,
      );
      expect(router.history.location.href).not.toContain(TOKEN);
      expect(consoleSpy.text()).not.toContain(TOKEN);
      expect(consoleSpy.text()).not.toContain(PASSWORD);
    } finally {
      consoleSpy.restore();
    }
  });

  it("refuses a token in the query and asks for a new link instead", async () => {
    const bodies = captureSetup();
    const { router } = renderApp(`/account-setup?token=${TOKEN}`);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Request a new setup link" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
    await waitFor(() => expect(router.state.location.searchStr).toBe(""));
    expect(router.history.location.href).not.toContain(TOKEN);
    expect(bodies).toEqual([]);
  });

  it("offers a new link when the token is used or expired", async () => {
    server.use(onPost("/api/client/auth/account-setup", () => problem("token_invalid")));
    const resent = captureResend();
    const { user } = renderApp(`/account-setup#token=${TOKEN}`);
    await choosePassword(user);
    const heading = await screen.findByRole("heading", { name: "This setup link does not work" });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(
      screen.getByRole("heading", { level: 1, name: "Request a new setup link" }),
    ).toBeInTheDocument();
    await user.type(screen.getByLabelText("Email address"), "new.player@example.com");
    await user.click(screen.getByRole("button", { name: "Send setup link" }));
    expect(await screen.findByRole("heading", { name: "Check your inbox" })).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      "If an account with this address still waits to be set up",
    );
    expect(resent).toEqual([{ email: "new.player@example.com" }]);
  });

  it("asks for the address without a token (D47 resend)", async () => {
    const resent = captureResend();
    const { user } = renderApp("/account-setup");
    expect(
      await screen.findByRole("heading", { level: 1, name: "Request a new setup link" }),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Email address"), "unknown@example.org");
    await user.keyboard("{Enter}");
    await screen.findByRole("heading", { name: "Check your inbox" });
    expect(resent).toEqual([{ email: "unknown@example.org" }]);
    expect(
      screen.getByRole("link", { name: "Account already set up? Reset the password" }),
    ).toHaveAttribute("href", "/password-reset");
  });

  it("shows a rate limit of the resend", async () => {
    server.use(
      onPost("/api/client/auth/account-setup/resend", () =>
        problem("rate_limited", { retryAfterSeconds: 45 }),
      ),
    );
    const { user } = renderApp("/account-setup");
    await user.type(await screen.findByLabelText("Email address"), "new.player@example.com");
    await user.click(screen.getByRole("button", { name: "Send setup link" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Too many requests for links. Try again in 45 seconds.",
    );
  });

  it("renders in German", async () => {
    renderApp("/account-setup", { locale: "de" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Neuen Einrichtungslink anfordern" }),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("E-Mail-Adresse")).toBeInTheDocument();
  });
});
