// SPEC-0009 AC-15 (TASK-0154), D15, D48, D59, T-B07: the captcha on login,
// password reset and account setup. The Web Worker is replaced by the same
// solver running in the test (jsdom has no workers); the e2e suite runs the
// real worker.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createSolver } from "@/features/auth/captcha/pow";
import type { RecaptchaApi, RecaptchaOptions } from "@/features/auth/captcha/recaptcha";
import {
  TURNSTILE_SCRIPT_URL,
  type TurnstileApi,
  type TurnstileOptions,
} from "@/features/auth/captcha/turnstile";
import type { Schemas } from "@/lib/api";
import { createCaptchaMock } from "@/mocks/captcha";
import { makeUser } from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { renderApp } from "@/test/app";
import { server } from "@/test/msw";

/** `fail`: the worker cannot run (an unsupported browser). */
const solver = vi.hoisted(() => ({ fail: false }));

vi.mock("@/features/auth/captcha/pow-solver", () => ({
  solvePow: async ({
    challenge,
    difficulty,
    onProgress,
  }: {
    challenge: Uint8Array;
    difficulty: number;
    onProgress: (tried: number) => void;
  }) => {
    if (solver.fail) throw new Error("no worker");
    const search = createSolver(challenge, difficulty);
    for (;;) {
      const nonce = search.step(256);
      if (nonce !== undefined) return nonce;
      onProgress(search.tried);
      await Promise.resolve();
    }
  },
}));

const reloadPage = vi.hoisted(() => vi.fn());

vi.mock("@/features/auth/captcha/reload-page", () => ({ reloadPage }));

const PASSWORD = "correct horse battery staple";

/** The mock panel's captcha (real v1 challenges, real proof check) with a low difficulty. */
function serveCaptcha(kind: "pow" | "turnstile" | "recaptcha" = "pow") {
  const mock = createCaptchaMock({
    kind: () => kind,
    difficulty: () => 10,
    siteKey: () => "site-key-for-tests",
    limitFirst: () => false,
  });
  const issued: string[] = [];
  server.use(
    onGet("/api/client/auth/captcha", ({ request }) => {
      const purpose = new URL(request.url).searchParams.get("purpose");
      if (purpose !== "login" && purpose !== "reset" && purpose !== "setup") {
        return problem("validation_failed");
      }
      issued.push(purpose);
      return json(mock.answer(purpose));
    }),
  );
  return { mock, issued };
}

function turnstileScripts() {
  return [...document.querySelectorAll("script")].filter((script) =>
    script.src.includes("challenges.cloudflare.com"),
  );
}

function googleScripts() {
  return [...document.querySelectorAll("script")].filter(
    (script) => new URL(script.src).hostname === "www.google.com",
  );
}

afterEach(() => {
  solver.fail = false;
  // A script that still loads would keep the next test from adding its own.
  for (const script of [...turnstileScripts(), ...googleScripts()]) {
    act(() => script.dispatchEvent(new Event("error")));
    script.remove();
  }
});

describe("captcha off (D59)", () => {
  // AC: SPEC-0009 AC-15
  it("shows no check, sends no captcha and loads nothing from a third party", async () => {
    const bodies: Schemas["LoginRequest"][] = [];
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        bodies.push(await request.json());
        return problem("invalid_credentials");
      }),
    );
    const { user } = renderApp("/login");
    await user.type(await screen.findByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await screen.findByText("The username, email address or password is not correct.");
    expect(bodies).toEqual([{ identifier: "admin", password: PASSWORD }]);
    expect(screen.queryByRole("group", { name: "Security check" })).not.toBeInTheDocument();
    expect(turnstileScripts()).toEqual([]);
  });
});

describe("proof of work on the login (D48)", () => {
  // AC: SPEC-0009 AC-15
  it("solves while the visitor types, sends the proof, and solves a fresh one after a failure", async () => {
    const { mock, issued } = serveCaptcha();
    const proofs: Schemas["CaptchaSolution"][] = [];
    let attempts = 0;
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        const body = await request.json();
        if (body.captcha !== undefined) proofs.push(body.captcha);
        if (!mock.verify("login", body.captcha)) return problem("captcha_failed");
        attempts += 1;
        if (attempts === 1) return problem("invalid_credentials");
        return json({ state: "authenticated" as const, user: makeUser() });
      }),
    );
    const { user, router } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    expect(await within(check).findByText("Security check passed.")).toBeVisible();
    // The routine pass on page load is not announced; only what needs attention is.
    expect(within(check).getByRole("status")).toBeEmptyDOMElement();
    expect(turnstileScripts()).toEqual([]);

    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), "wrong password");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await screen.findByText("The username, email address or password is not correct.");
    // The proof was spent: a new challenge is solved for the next attempt.
    await waitFor(() => expect(issued).toEqual(["login", "login"]));
    await within(check).findByText("Security check passed.");

    await user.clear(screen.getByLabelText("Password"));
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/servers"));
    expect(proofs).toHaveLength(2);
    expect(proofs[0]?.challenge).not.toBe(proofs[1]?.challenge);
    for (const proof of proofs) {
      expect(proof).toEqual({
        kind: "pow",
        challenge: expect.stringMatching(/^[A-Za-z0-9_-]{94}$/),
        nonce: expect.stringMatching(/^[A-Za-z0-9_-]{11}$/),
      });
    }
    // T-B07: nothing of the captcha is kept in browser storage.
    expect(JSON.stringify({ ...window.sessionStorage, ...window.localStorage })).not.toContain(
      proofs[0]?.nonce,
    );
  });

  // AC: SPEC-0009 AC-15
  it("shows a refused captcha and is ready again for the next attempt", async () => {
    const { issued } = serveCaptcha();
    server.use(onPost("/api/client/auth/login", () => problem("captcha_failed")));
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    await within(check).findByText("Security check passed.");
    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText("The security check failed. Please try again.")).toBeVisible();
    await waitFor(() => expect(issued).toHaveLength(2));
  });

  // AC: SPEC-0009 AC-15
  it("offers Try again when no challenge could be fetched", async () => {
    let calls = 0;
    const { mock } = serveCaptcha();
    server.use(
      onGet("/api/client/auth/captcha", () => {
        calls += 1;
        if (calls === 1) return problem("rate_limited", { retryAfterSeconds: 1 });
        return json(mock.answer("login"));
      }),
    );
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    const text = "Too many security checks were requested. Try again in 1 second.";
    await waitFor(() =>
      expect(check.querySelector("[data-captcha-status]")).toHaveTextContent(text),
    );
    expect(within(check).getByRole("status")).toHaveTextContent(text);
    const retry = within(check).getByRole("button", { name: "Try the security check again" });
    // Until the Retry-After has passed, Try again would only be refused.
    expect(retry).toHaveAttribute("aria-disabled", "true");
    await user.click(retry);
    expect(calls).toBe(1);
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
    await user.click(retry);
    expect(await within(check).findByText("Security check passed.")).toBeVisible();
  });

  // AC: SPEC-0009 AC-15
  it("sends nothing when the required proof cannot be solved, and offers Try again (D94)", async () => {
    serveCaptcha();
    solver.fail = true;
    let posted = 0;
    server.use(
      onPost("/api/client/auth/login", () => {
        posted += 1;
        return problem("captcha_failed");
      }),
    );
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    await within(check).findByText(
      "This browser could not run the security check. Try again, or use a current browser.",
      { selector: "[data-captcha-status] *" },
    );
    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(
      await screen.findByText(
        "Not signed in: the security check did not work. Try it again below.",
      ),
    ).toBeVisible();
    expect(posted).toBe(0);
    const retry = within(check).getByRole("button", { name: "Try the security check again" });
    expect(retry).toHaveFocus();
    solver.fail = false;
    await user.click(retry);
    expect(await within(check).findByText("Security check passed.")).toBeVisible();
  });
});

describe("proof of work on reset and setup (D15)", () => {
  // AC: SPEC-0009 AC-15
  it("sends a reset captcha with the reset request", async () => {
    const { mock, issued } = serveCaptcha();
    const results: boolean[] = [];
    server.use(
      onPost("/api/client/auth/password-reset", async ({ request }) => {
        results.push(mock.verify("reset", (await request.json()).captcha));
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp("/password-reset");
    const check = await screen.findByRole("group", { name: "Security check" });
    await within(check).findByText("Security check passed.");
    await user.type(screen.getByLabelText("Email address"), "admin@example.com");
    await user.click(screen.getByRole("button", { name: "Send reset link" }));
    await screen.findByRole("heading", { name: "Check your inbox" });
    expect(results).toEqual([true]);
    expect(issued).toEqual(["reset"]);
    // A second address needs a fresh challenge.
    await user.click(screen.getByRole("button", { name: "Use a different address" }));
    await waitFor(() => expect(issued).toEqual(["reset", "reset"]));
  });

  // AC: SPEC-0009 AC-15
  it("sends a setup captcha with the setup-link request", async () => {
    const { mock } = serveCaptcha();
    const results: boolean[] = [];
    server.use(
      onPost("/api/client/auth/account-setup/resend", async ({ request }) => {
        const body = await request.json();
        // A setup proof is no reset proof (cross-purpose replay, D48).
        results.push(mock.verify("setup", body.captcha));
        return new Response(null, { status: 202 });
      }),
    );
    const { user } = renderApp("/account-setup");
    const check = await screen.findByRole("group", { name: "Security check" });
    await within(check).findByText("Security check passed.");
    await user.type(screen.getByLabelText("Email address"), "new@example.com");
    await user.click(screen.getByRole("button", { name: "Send setup link" }));
    await screen.findByRole("heading", { name: "Check your inbox" });
    expect(results).toEqual([true]);
  });
});

describe("Turnstile (D59)", () => {
  // AC: SPEC-0009 AC-15
  it("loads Cloudflare's script only when enabled and shows the notice with the privacy link", async () => {
    serveCaptcha("turnstile");
    renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    expect(await within(check).findByText(/provided by Cloudflare Turnstile/)).toBeVisible();
    expect(
      within(check).getByRole("link", { name: "Cloudflare's privacy policy" }),
    ).toHaveAttribute("href", "https://www.cloudflare.com/privacypolicy/");
    await waitFor(() =>
      expect(turnstileScripts().map((script) => script.src)).toEqual([TURNSTILE_SCRIPT_URL]),
    );
  });

  // AC: SPEC-0009 AC-15
  it("sends nothing until the widget gave a token, then sends the token", async () => {
    serveCaptcha("turnstile");
    const widgets: TurnstileOptions[] = [];
    const fake: TurnstileApi = {
      render: (_container, options) => {
        widgets.push(options);
        return `w${widgets.length}`;
      },
      reset: () => {},
      remove: () => {},
    };
    vi.stubGlobal("turnstile", fake);
    const bodies: Schemas["LoginRequest"][] = [];
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        bodies.push(await request.json());
        return problem("invalid_credentials");
      }),
    );
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    await waitFor(() => expect(widgets).toHaveLength(1));
    expect(widgets[0]?.sitekey).toBe("site-key-for-tests");
    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText("Complete the security check first.")).toBeVisible();
    expect(check).toHaveFocus();
    expect(bodies).toEqual([]);

    act(() => widgets[0]?.callback("cf-token-1"));
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.captcha).toEqual({ kind: "turnstile", token: "cf-token-1" });
  });

  // AC: SPEC-0009 AC-15
  it("shows the German notice in the formal form", async () => {
    serveCaptcha("turnstile");
    renderApp("/login", { locale: "de" });
    const check = await screen.findByRole("group", { name: "Sicherheitsprüfung" });
    expect(await within(check).findByText(/Cloudflare Turnstile/)).toBeVisible();
    expect(check.textContent ?? "").not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
});

// A page that was open before an admin switched the check on has a CSP that blocks
// the script, so only a reload helps, not Try again. Task: TASK-0548 AC-01
describe("a script that the page may not load", () => {
  for (const [kind, scripts] of [
    ["turnstile", turnstileScripts],
    ["recaptcha", googleScripts],
  ] as const) {
    it(`offers to reload the page (${kind})`, async () => {
      reloadPage.mockClear();
      serveCaptcha(kind);
      const { user } = renderApp("/login");
      const check = await screen.findByRole("group", { name: "Security check" });
      await waitFor(() => expect(scripts()).toHaveLength(1));
      expect(within(check).queryByRole("button", { name: "Reload the page" })).toBeNull();
      act(() => scripts()[0]?.dispatchEvent(new Event("error")));
      await waitFor(() =>
        expect(within(check).getByRole("status")).toHaveTextContent(/Try again or reload the page/),
      );
      expect(
        within(check).getByRole("button", { name: "Try the security check again" }),
      ).toBeVisible();
      await user.click(within(check).getByRole("button", { name: "Reload the page" }));
      expect(reloadPage).toHaveBeenCalledTimes(1);
    });
  }

  it("does not offer it when the panel gave no challenge", async () => {
    server.use(onGet("/api/client/auth/captcha", () => problem("rate_limited")));
    renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    await within(check).findByRole("button", { name: "Try the security check again" });
    expect(within(check).queryByRole("button", { name: "Reload the page" })).toBeNull();
  });
});

// Task: TASK-0601 AC-02
describe("reCAPTCHA (D101)", () => {
  /** jsdom loads no scripts: this stands for the network's answer. */
  async function googleScript() {
    await waitFor(() => expect(googleScripts()).toHaveLength(1));
    return googleScripts()[0] as HTMLScriptElement;
  }

  it("says it could not be loaded, also to screen readers, and loads it again on Try again", async () => {
    serveCaptcha("recaptcha");
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    expect(await within(check).findByText(/provided by Google reCAPTCHA/)).toBeVisible();
    expect(within(check).getByRole("link", { name: "Google's privacy policy" })).toHaveAttribute(
      "href",
      "https://policies.google.com/privacy",
    );
    const script = await googleScript();
    expect(script.src).toBe("https://www.google.com/recaptcha/api.js?render=explicit&hl=en");
    expect(turnstileScripts()).toEqual([]);
    act(() => script.dispatchEvent(new Event("error")));
    await waitFor(() =>
      expect(within(check).getByRole("status")).toHaveTextContent(
        /The Google security check could not be loaded/,
      ),
    );
    await user.click(within(check).getByRole("button", { name: "Try the security check again" }));
    expect(await googleScript()).not.toBe(script);
    act(() => googleScripts()[0]?.dispatchEvent(new Event("error")));
  });

  it("runs when the form is sent and sends the token", async () => {
    serveCaptcha("recaptcha");
    const widgets: RecaptchaOptions[] = [];
    const fake: RecaptchaApi = {
      ready: (callback) => callback(),
      render: (_element, options) => widgets.push(options) - 1,
      execute: vi.fn(),
      reset: vi.fn(),
    };
    const bodies: Schemas["LoginRequest"][] = [];
    server.use(
      onPost("/api/client/auth/login", async ({ request }) => {
        bodies.push(await request.json());
        return problem("invalid_credentials");
      }),
    );
    const { user } = renderApp("/login");
    const check = await screen.findByRole("group", { name: "Security check" });
    const script = await googleScript();
    vi.stubGlobal("grecaptcha", fake);
    act(() => script.dispatchEvent(new Event("load")));
    expect(
      await within(check).findByText("The security check runs when you continue."),
    ).toBeVisible();
    // The routine state is not announced.
    expect(within(check).getByRole("status")).toBeEmptyDOMElement();
    await user.type(screen.getByLabelText("Username or email address"), "admin");
    await user.type(screen.getByLabelText("Password"), PASSWORD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(fake.execute).toHaveBeenCalledWith(0));
    expect(bodies).toEqual([]);
    act(() => widgets[0]?.callback("google-token-1"));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]?.captcha).toEqual({ kind: "recaptcha", token: "google-token-1" });
    await waitFor(() => expect(fake.reset).toHaveBeenCalledWith(0));
    vi.unstubAllGlobals();
  });
});
