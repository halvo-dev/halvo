import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { LoginForm } from "@/features/auth/login-form";
import type { Schemas } from "@/lib/api";
import { makeUser } from "@/mocks/fixtures";
import { json, onPost, problem } from "@/mocks/http";
import { server } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

async function submit(identifier: string, password: string) {
  const user = userEvent.setup();
  await user.type(screen.getByLabelText("Username or email address"), identifier);
  await user.type(screen.getByLabelText("Password"), password);
  await user.click(screen.getByRole("button", { name: "Sign in" }));
}

describe("LoginForm (AC-45)", () => {
  // AC: SPEC-0001 AC-45
  it("labels both fields", () => {
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);
    expect(screen.getByLabelText("Username or email address")).toHaveAttribute(
      "autocomplete",
      "username",
    );
    expect(screen.getByLabelText("Password")).toHaveAttribute("type", "password");
  });

  // AC: SPEC-0001 AC-45
  it("shows linked errors for empty fields and focuses the first invalid field", async () => {
    const user = userEvent.setup();
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);

    await user.click(screen.getByRole("button", { name: "Sign in" }));

    const identifier = screen.getByLabelText("Username or email address");
    expect(identifier).toHaveAttribute("aria-invalid", "true");
    expect(identifier).toHaveAccessibleDescription("Enter your username or email address.");
    expect(screen.getByLabelText("Password")).toHaveAccessibleDescription("Enter your password.");
    expect(identifier).toHaveFocus();
  });

  // AC: SPEC-0001 AC-45
  it("posts identifier and password and reports success", async () => {
    const onSignedIn = vi.fn();
    let received: Schemas["LoginRequest"] | undefined;
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        received = await request.json();
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    renderWithProviders(<LoginForm onSignedIn={onSignedIn} />);

    await submit("Admin@Example.com", "correct horse battery staple");

    await vi.waitFor(() => expect(onSignedIn).toHaveBeenCalledWith("done"));
    expect(received).toEqual({
      identifier: "Admin@Example.com",
      password: "correct horse battery staple",
    });
  });

  // AC: SPEC-0001 AC-45
  it("sends remember only when the box is checked (SPEC-0009 D10)", async () => {
    let received: Schemas["LoginRequest"] | undefined;
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        received = await request.json();
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    const user = userEvent.setup();
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);
    await user.click(screen.getByLabelText("Stay signed in on this device for up to 30 days"));
    await submit("admin", "correct horse battery staple");
    await vi.waitFor(() => expect(received?.remember).toBe(true));
  });

  // AC: SPEC-0001 AC-45
  it("shows invalid_credentials and rate_limited as distinct messages", async () => {
    server.use(onPost("/api/client/auth/login", () => problem("invalid_credentials")));
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);
    await submit("admin", "wrong password!!");

    const invalid = await screen.findByRole("alert");
    expect(invalid).toHaveTextContent("The username, email address or password is not correct.");
    expect(invalid).toHaveAttribute("data-failure", "invalid_credentials");

    server.use(
      onPost("/api/client/auth/login", () => problem("rate_limited", { retryAfterSeconds: 90 })),
    );
    await userEvent.setup().click(screen.getByRole("button", { name: "Sign in" }));

    const limited = await screen.findByText(/Too many sign-in attempts/);
    expect(limited).toHaveTextContent("Too many sign-in attempts. Try again in 90 seconds.");
    expect(screen.queryByText(/is not correct/)).not.toBeInTheDocument();
  });

  // AC: SPEC-0001 AC-45
  it("rounds long waits up to minutes", async () => {
    server.use(
      onPost("/api/client/auth/login", () => problem("rate_limited", { retryAfterSeconds: 601 })),
    );
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);
    await submit("admin", "whatever password");
    expect(await screen.findByRole("alert")).toHaveTextContent("Try again in 11 minutes.");
  });

  it.each([
    ["mfa_pending", "mfa"],
    ["mfa_required", "mfa"],
    ["mfa_setup_required", "setup"],
  ] as const)("continues %s at the %s step, never as a silent success", async (state, step) => {
    const onSignedIn = vi.fn();
    server.use(onPost("/api/client/auth/login", () => json({ state, factors: ["totp" as const] })));
    renderWithProviders(<LoginForm onSignedIn={onSignedIn} />);
    await submit("admin", "correct horse battery staple");
    await vi.waitFor(() => expect(onSignedIn).toHaveBeenCalledWith(step));
  });

  // AC: SPEC-0001 AC-45
  it("shows a suspended account as its own message", async () => {
    server.use(onPost("/api/client/auth/login", () => problem("account_suspended")));
    renderWithProviders(<LoginForm onSignedIn={() => {}} />);
    await submit("admin", "correct horse battery staple");
    expect(await screen.findByRole("alert")).toHaveTextContent("This account cannot be used");
  });

  // AC: SPEC-0001 AC-45
  it("shows German text in the German locale", async () => {
    server.use(onPost("/api/client/auth/login", () => problem("invalid_credentials")));
    const user = userEvent.setup();
    renderWithProviders(<LoginForm onSignedIn={() => {}} />, { locale: "de" });

    await user.click(screen.getByRole("button", { name: "Anmelden" }));
    expect(screen.getByLabelText("Benutzername oder E-Mail-Adresse")).toHaveAccessibleDescription(
      "Geben Sie Ihren Benutzernamen oder Ihre E-Mail-Adresse ein.",
    );
  });
});

// Task: TASK-0436 AC-02
it("exposes sending as busy and clears it after a failed login", async () => {
  let release = () => {};
  const response = new Promise<void>((resolve) => {
    release = resolve;
  });
  server.use(
    onPost("/api/client/auth/login", async () => {
      await response;
      return problem("invalid_credentials");
    }),
  );
  renderWithProviders(<LoginForm onSignedIn={() => {}} />);
  await submit("admin", "fixture password");
  const button = screen.getByRole("button", { name: "Signing in…" });
  try {
    // Not natively disabled: it would lose the focus (TASK-0758).
    expect(button).toBeEnabled();
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAttribute("aria-busy", "true");
  } finally {
    release();
  }
  await screen.findByRole("alert");
  expect(button).toHaveAccessibleName("Sign in");
  expect(button).toHaveAttribute("aria-busy", "false");
});
