// SPEC-0012 AC-08 (TASK-0118 AC-1, AC-2, negative case 1): the setup wizard.
// Without a setup session only the code form (D19); the handover token is
// read only from the fragment and posted before any other request, a
// `?token=` is refused (D35, D45(7)); the steps complete or skip once
// (D49(3)); the recovery words and the master key stay on the terminal and
// nothing secret reaches storage or the query cache (D33, T-B07, S-13).

import { onlineManager } from "@tanstack/react-query";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { handoverTarget, normalizeSetupCode, setupCodeValid } from "@/features/setup/setup-model";
import type { SetupState } from "@/lib/api";
import { LOCALES } from "@/lib/i18n";
import { makeImportPreview } from "@/mocks/fixtures";
import { json, onGet, onPost, onPut, problem, type RequestBody } from "@/mocks/http";
import {
  makeAnonymousSetupState,
  makeEggIndexSource,
  makeIndexEgg,
  makeSetupState,
} from "@/mocks/update-fixtures";
import { renderApp, serializedQueryCache } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { deferred } from "@/test/deferred";
import { server as network } from "@/test/msw";

const TOKEN = "handover-token-0123456789abcdefABCDEF";
const CODE = "ABCD-EFGH-2345";

type StepBody = RequestBody<"/api/setup/steps/{step}", "put">;

/** Every request path of the test in order (to prove what went first). */
function recordRequests(): string[] {
  const seen: string[] = [];
  network.events.on("request:start", ({ request }) => {
    const url = new URL(request.url);
    seen.push(`${request.method} ${url.pathname}${url.search}`);
  });
  return seen;
}

function storageText(): string {
  return JSON.stringify({ ...window.localStorage, ...window.sessionStorage });
}

describe("setup model", () => {
  // AC: SPEC-0012 AC-08
  it("accepts the code with spaces, hyphens and lowercase letters only at 12 base32 characters", () => {
    expect(setupCodeValid("abcd efgh 2345")).toBe(true);
    expect(normalizeSetupCode("abcd-efgh-2345")).toBe("ABCDEFGH2345");
    expect(setupCodeValid("ABCD-EFGH-2341")).toBe(false);
    expect(setupCodeValid("ABCDEFGH234")).toBe(false);
  });

  // AC: SPEC-0012 AC-08
  it("follows only an https handover URL on /setup of the entered domain with the token in the fragment", () => {
    const host = "panel.example.com";
    expect(handoverTarget(`https://panel.example.com/setup#token=${TOKEN}`, host)?.origin).toBe(
      "https://panel.example.com",
    );
    expect(handoverTarget(`http://panel.example.com/setup#token=${TOKEN}`, host)).toBeUndefined();
    expect(handoverTarget(`https://panel.example.com/setup?token=${TOKEN}`, host)).toBeUndefined();
    expect(handoverTarget(`https://panel.example.com/evil#token=${TOKEN}`, host)).toBeUndefined();
    expect(
      handoverTarget(`https://u:p@panel.example.com/setup#token=${TOKEN}`, host),
    ).toBeUndefined();
    // Another host or port than the domain just entered is not followed.
    expect(handoverTarget(`https://evil.example.com/setup#token=${TOKEN}`, host)).toBeUndefined();
    expect(
      handoverTarget(`https://panel.example.com:8443/setup#token=${TOKEN}`, host),
    ).toBeUndefined();
    expect(handoverTarget(`https://panel.example.com/setup#token=${TOKEN}`, "")).toBeUndefined();
    expect(handoverTarget("javascript:alert(1)", host)).toBeUndefined();
    expect(handoverTarget(null, host)).toBeUndefined();
  });
});

describe("setup wizard", () => {
  // Task: TASK-0672 AC-01
  it("suggests the shown language as the default and stores the chosen one", async () => {
    const sent: StepBody[] = [];
    network.use(
      onGet("/api/setup/state", () => json(makeSetupState("language"))),
      onPut("/api/setup/steps/{step}", async ({ request }) => {
        sent.push(await request.json());
        return json(makeSetupState("instance"));
      }),
    );
    const { user } = renderApp("/setup", { locale: "de" });
    const language = await screen.findByRole("combobox", {
      name: "Standardsprache für alle Benutzer",
    });
    expect(language).toHaveDisplayValue("Deutsch");
    const options = within(language).getAllByRole("option") as HTMLOptionElement[];
    expect(options.map(({ value }) => value)).toEqual(Object.keys(LOCALES));
    expect(options.filter(({ text }) => / \(.+\)$/.test(text))).toHaveLength(options.length - 2);
    // The wizard follows the choice at once.
    await user.selectOptions(language, "en");
    expect(await screen.findByRole("button", { name: "Continue" })).toBeVisible();
    await user.selectOptions(language, "de");
    await user.click(screen.getByRole("button", { name: "Weiter" }));
    await waitFor(() => expect(sent).toEqual([{ action: "complete", language: "de" }]));
  });

  // AC: SPEC-0012 AC-08
  it("shows the code form without a setup session, with the certificate warning", async () => {
    network.use(onGet("/api/setup/state", () => json(makeAnonymousSetupState())));
    const { container } = renderApp("/setup");
    expect(await screen.findByLabelText("Setup code")).toBeVisible();
    expect(screen.getByText("Did your browser warn about the certificate?")).toBeVisible();
    // P-12 (TASK-0298): the fixed order of the steps, all open, the code current;
    // no progress is revealed without a session.
    const steps = screen.getByRole("navigation", { name: "Setup steps" });
    expect(within(steps).getAllByRole("listitem")).toHaveLength(11);
    expect(container.querySelector('[data-setup-step="code"]')).toHaveAttribute(
      "aria-current",
      "step",
    );
    expect(container.querySelectorAll('[data-setup-step-state="pending"]')).toHaveLength(9);
    expect(screen.getByText("Step 1 of 11")).toBeVisible();
    // No loading placeholder is left behind once the state has loaded.
    expect(container.querySelector("[data-slot=skeleton]")).toBeNull();
  });

  // AC: SPEC-0012 AC-08
  it("refuses a wrong code and starts the wizard with the right one, keeping the code nowhere", async () => {
    let session = false;
    let sent: unknown;
    network.use(
      onGet("/api/setup/state", () =>
        json(session ? makeSetupState("language") : makeAnonymousSetupState()),
      ),
      onPost("/api/setup/session", async ({ request }) => {
        const body = await request.json();
        sent = body;
        if (body.code !== "ABCDEFGH2345") return problem("setup_code_invalid");
        session = true;
        return json(makeSetupState("language"), 201);
      }),
    );
    const { user, queryClient } = renderApp("/setup");
    const input = await screen.findByLabelText("Setup code");
    await user.type(input, "short");
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    expect(input).toHaveAccessibleDescription(/Enter the 12 characters/);
    expect(input).toHaveFocus();
    await user.clear(input);
    await user.type(input, "ABCD-EFGH-2346");
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    expect(
      await screen.findByText(
        "The setup code is not correct. Check it in the terminal and try again.",
      ),
    ).toBeVisible();
    await user.clear(input);
    await user.type(input, CODE.toLowerCase());
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    expect(await screen.findByRole("navigation", { name: "Setup steps" })).toBeVisible();
    expect(sent).toEqual({ code: "ABCDEFGH2345" });
    expect(screen.getByRole("heading", { name: "Language", level: 2 })).toBeVisible();
    expect(serializedQueryCache(queryClient)).not.toContain("ABCDEFGH2345");
    expect(storageText()).not.toMatch(/ABCD/i);
  });

  // AC: SPEC-0012 AC-08
  it("says when the code is rate limited", async () => {
    network.use(
      onGet("/api/setup/state", () => json(makeAnonymousSetupState())),
      onPost("/api/setup/session", () => problem("rate_limited", { retryAfterSeconds: 600 })),
    );
    const { user } = renderApp("/setup");
    await user.type(await screen.findByLabelText("Setup code"), CODE);
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    expect(
      await screen.findByText("Too many wrong codes from this address. Try again in 10 minutes."),
    ).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("posts the handover token from the fragment before any other request and drops it from the address", async () => {
    const seen = recordRequests();
    let posted: unknown;
    // Finding 8: the address is already clean when the handover request leaves.
    let addressAtRequest: string | undefined;
    let app: ReturnType<typeof renderApp> | undefined;
    network.use(
      onPost("/api/setup/handover", async ({ request }) => {
        addressAtRequest = app?.router.state.location.href;
        posted = await request.json();
        return json(makeSetupState("admin"));
      }),
      onGet("/api/setup/state", () => json(makeSetupState("admin"))),
    );
    app = renderApp(`/setup#token=${TOKEN}`);
    const { router, queryClient } = app;
    expect(await screen.findByRole("heading", { name: "Admin account", level: 2 })).toBeVisible();
    expect(posted).toEqual({ token: TOKEN });
    const setupRequests = seen.filter((entry) => entry.includes("/api/"));
    expect(setupRequests[0]).toBe("POST /api/setup/handover");
    expect(router.state.location.hash).toBe("");
    expect(router.state.location.href).toBe("/setup");
    expect(addressAtRequest).toBe("/setup");
    expect(serializedQueryCache(queryClient)).not.toContain(TOKEN);
    expect(storageText()).not.toContain(TOKEN);
  });

  // AC: SPEC-0012 AC-08
  it("asks for the code again when the handover token expired", async () => {
    network.use(
      onPost("/api/setup/handover", () => problem("token_invalid")),
      onGet("/api/setup/state", () => json(makeAnonymousSetupState())),
    );
    renderApp(`/setup#token=${TOKEN}`);
    expect(await screen.findByText(/The link expired after 60 seconds/)).toBeVisible();
    expect(await screen.findByLabelText("Setup code")).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("refuses a token in the query: no handover request, the address is cleaned (D45(7))", async () => {
    const seen = recordRequests();
    network.use(onGet("/api/setup/state", () => json(makeAnonymousSetupState())));
    const { router, container } = renderApp(`/setup?token=${TOKEN}`);
    expect(await screen.findByText("This link cannot be used")).toBeVisible();
    expect(container.querySelector("[data-notice=query-token]")).not.toBeNull();
    expect(seen.some((entry) => entry.includes("/api/setup/handover"))).toBe(false);
    expect(seen.some((entry) => entry.includes(TOKEN))).toBe(false);
    expect(router.state.location.searchStr).toBe("");
  });

  // AC: SPEC-0012 AC-08
  it("confirms the recovery words only after the command ran; the words never cross", async () => {
    let tries = 0;
    let state: SetupState = makeSetupState("recovery");
    const bodies: StepBody[] = [];
    network.use(
      onGet("/api/setup/state", () => json(state)),
      onPut("/api/setup/steps/{step}", async ({ params, request }) => {
        const body = await request.json();
        bodies.push(body);
        expect(params.step).toBe("recovery");
        tries += 1;
        if (tries === 1) return problem("conflict");
        state = makeSetupState("master_key");
        return json(state);
      }),
    );
    const { user } = renderApp("/setup");
    expect(await screen.findByText("sudo halvo recovery init")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Confirm and continue" }));
    const box = screen.getByRole("checkbox", {
      name: "I have written down the recovery words and stored them safely.",
    });
    expect(box).toHaveFocus();
    expect(box).toHaveAccessibleDescription("Confirm this first.");
    expect(bodies).toEqual([]);
    await user.click(box);
    await user.click(screen.getByRole("button", { name: "Confirm and continue" }));
    expect(await screen.findByText(/Halvo has no recovery key yet/)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Confirm and continue" }));
    const heading = await screen.findByRole("heading", { name: "Master key backup", level: 2 });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(bodies).toEqual([{ action: "complete" }, { action: "complete" }]);
    expect(storageText()).toBe("{}");
  });

  // AC: SPEC-0012 AC-08
  it("creates the admin, then hands over to the normal sign-in (D45(8))", async () => {
    let state: SetupState = makeSetupState("admin");
    let sent: StepBody | undefined;
    serveAuthState({ state: "none" });
    network.use(
      onGet("/api/setup/state", () => json(state)),
      onPut("/api/setup/steps/{step}", async ({ request }) => {
        sent = await request.json();
        state = makeSetupState("mail");
        return json(state);
      }),
    );
    const { user, queryClient } = renderApp("/setup");
    await user.type(await screen.findByLabelText("Username"), "Root Admin");
    await user.type(screen.getByLabelText("Email address"), "admin@example.com");
    await user.type(screen.getByLabelText("New password"), "a long passphrase for root");
    await user.type(screen.getByLabelText("Repeat the new password"), "a long passphrase for root");
    await user.click(screen.getByRole("button", { name: "Create the admin account" }));
    expect(screen.getByLabelText("Username")).toHaveFocus();
    await user.clear(screen.getByLabelText("Username"));
    await user.type(screen.getByLabelText("Username"), "root");
    await user.click(screen.getByRole("button", { name: "Create the admin account" }));
    expect(await screen.findByRole("heading", { name: "Mail server", level: 2 })).toBeVisible();
    expect(sent).toEqual({
      action: "complete",
      username: "root",
      email: "admin@example.com",
      password: "a long passphrase for root",
    });
    const signIn = await screen.findByRole("link", { name: "Sign in" });
    expect(signIn).toHaveAttribute("href", "/login?next=%2Fsetup");
    expect(serializedQueryCache(queryClient)).not.toContain("a long passphrase");
  });

  // AC: SPEC-0012 AC-08
  it("re-reads the state after a step that was already done (D49(3))", async () => {
    let state: SetupState = makeSetupState("language");
    network.use(
      onGet("/api/setup/state", () => json(state)),
      onPut("/api/setup/steps/{step}", () => {
        state = makeSetupState("instance");
        return problem("setup_step_done");
      }),
    );
    const { user } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Continue" }));
    expect(await screen.findByText(/This step was already completed/)).toBeVisible();
    expect(
      await screen.findByRole("heading", { name: "Name and address", level: 2 }),
    ).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("finishes the setup and lists the skipped steps", async () => {
    const state = makeSetupState(null);
    const mail = state.steps.find((step) => step.step === "mail");
    if (mail !== undefined) mail.state = "skipped";
    let completed = false;
    network.use(
      onGet("/api/setup/state", () => (completed ? problem("setup_completed") : json(state))),
      onPost("/api/setup/complete", () => {
        completed = true;
        return new Response(null, { status: 204 });
      }),
      onGet("/api/client/auth/session", () => problem("unauthorized")),
    );
    const { user, router } = renderApp("/setup");
    const finish = await screen.findByRole("heading", { name: "Finish the setup", level: 2 });
    const card = finish.closest("section") as HTMLElement;
    expect(within(card).getByText("Mail server")).toBeVisible();
    await user.click(within(card).getByRole("button", { name: "Finish the setup" }));
    await waitFor(() => expect(completed).toBe(true));
    await waitFor(() => expect(router.state.location.pathname).not.toBe("/setup"));
  });

  // Task: TASK-0757 AC-01
  it("finishes on a second Enter while the state is still being read again after a refusal", async () => {
    let reads = 0;
    let attempts = 0;
    let answer = () => {};
    const held = new Promise<void>((resolve) => {
      answer = resolve;
    });
    let refused = () => {};
    const refusal = new Promise<void>((resolve) => {
      refused = resolve;
    });
    network.use(
      onGet("/api/setup/state", async () => {
        reads += 1;
        if (reads > 1) await held;
        return json(makeSetupState(reads > 1 ? "eggs" : null));
      }),
      onPost("/api/setup/complete", async () => {
        attempts += 1;
        if (attempts > 1) return new Response(null, { status: 204 });
        await refusal;
        return problem("conflict");
      }),
      onGet("/api/client/auth/session", () => problem("unauthorized")),
    );
    const { user, router } = renderApp("/setup");
    const button = await screen.findByRole("button", { name: "Finish the setup" });
    button.focus();
    await user.keyboard("{Enter}");
    // A disabled button would lose the focus in a browser, and Enter with it.
    const waiting = await screen.findByRole("button", { name: "Finishing…" });
    expect(waiting).toHaveAttribute("aria-disabled", "true");
    expect(waiting).toBeEnabled();
    await user.keyboard("{Enter}");
    expect(attempts).toBe(1);

    refused();
    expect(await screen.findByText(/A required step is not done yet/)).toBeVisible();
    await waitFor(() => expect(reads).toBe(2));
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(attempts).toBe(2));
    await waitFor(() => expect(router.state.location.pathname).not.toBe("/setup"));

    // The late answer does not bring the setup back.
    answer();
    await waitFor(() => expect(screen.queryByText("Eggs")).toBeNull());
    expect(router.state.location.pathname).not.toBe("/setup");
  });

  // Task: TASK-0758 AC-04
  it("keeps the reason of a refused finish on the missing step until that step is done", async () => {
    let state = makeSetupState(null);
    const read = deferred();
    network.use(
      onGet("/api/setup/state", async () => {
        if (state.current_step !== null) await read.promise;
        return json(state);
      }),
      onPost("/api/setup/complete", () => {
        state = makeSetupState("instance");
        return problem("conflict");
      }),
      onPut("/api/setup/steps/{step}", () => {
        state = makeSetupState(null);
        return json(state);
      }),
    );
    const { user } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Finish the setup" }));
    const text = "A required step is not done yet. The setup shows it again.";
    const reason = await screen.findByText(text);

    read.resolve();
    await waitFor(() => expect(screen.getByRole("heading", { level: 2 })).toHaveFocus());
    expect(screen.getByRole("heading", { level: 2 })).toHaveTextContent("Name and address");
    // The same element in one live region: a screen reader says it once.
    expect(screen.getByText(text)).toBe(reason);
    expect(reason).toBeVisible();
    expect(reason.closest("[aria-live]")).toHaveAttribute("aria-live", "polite");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("button", { name: "Finish the setup" })).toBeVisible();
    expect(screen.queryByText(text)).toBeNull();
  });

  // Task: TASK-0760 AC-03
  it("says above the code form that the setup session ended at the last step", async () => {
    let state = makeSetupState(null);
    network.use(
      onGet("/api/setup/state", () => json(state)),
      onPost("/api/setup/complete", () => {
        state = makeAnonymousSetupState();
        return problem("token_invalid");
      }),
      onPost("/api/setup/session", () => {
        state = makeSetupState(null);
        return json(state, 201);
      }),
    );
    const { user } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Finish the setup" }));
    const code = await screen.findByLabelText("Setup code");
    await waitFor(() => expect(code).toHaveFocus());
    const text = "The setup session ended. Enter the setup code again to continue.";
    const reason = screen.getByText(text);
    expect(reason).toBeVisible();
    expect(reason.closest("[aria-live]")).toHaveAttribute("aria-live", "polite");
    expect(screen.queryByRole("alert")).toBeNull();

    await user.type(code, CODE);
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    expect(await screen.findByRole("button", { name: "Finish the setup" })).toBeVisible();
    expect(screen.queryByText(text)).toBeNull();
  });

  // AC: SPEC-0012 AC-08
  it("says when the setup is already complete, and when it needs HTTPS or a code first", async () => {
    network.use(onGet("/api/setup/state", () => problem("setup_completed")));
    const first = renderApp("/setup");
    expect(await screen.findByText("The setup is complete")).toBeVisible();
    first.unmount();
    network.use(onGet("/api/setup/state", () => problem("forbidden")));
    const second = renderApp("/setup");
    expect(await screen.findByText("Open the setup over HTTPS")).toBeVisible();
    second.unmount();
    network.use(onGet("/api/setup/state", () => json(makeAnonymousSetupState(false))));
    renderApp("/setup");
    expect(await screen.findByText("sudo halvo setup code")).toBeVisible();
  });

  // AC: SPEC-0012 AC-08
  it("renders the long German texts with Sie", async () => {
    network.use(onGet("/api/setup/state", () => json(makeSetupState("master_key"))));
    const { container } = renderApp("/setup", { locale: "de" });
    await screen.findByText("sudo halvo master-key export --out /root/halvo-master.key");
    const text = container.textContent ?? "";
    expect(text).not.toMatch(/\b(du|dein|deine|dich|dir)\b/i);
  });
  // AC: SPEC-0012 AC-08
  it("moves focus to the first step after the code, and back to the code with the reason (findings 2, 3)", async () => {
    let session = false;
    network.use(
      onGet("/api/setup/state", () =>
        json(session ? makeSetupState("language") : makeAnonymousSetupState()),
      ),
      onPost("/api/setup/session", () => {
        session = true;
        return json(makeSetupState("language"), 201);
      }),
      onPut("/api/setup/steps/{step}", () => {
        session = false;
        return problem("token_invalid");
      }),
    );
    const { user } = renderApp("/setup");
    await user.type(await screen.findByLabelText("Setup code"), CODE);
    await user.click(screen.getByRole("button", { name: "Start the setup" }));
    const heading = await screen.findByRole("heading", { name: "Language", level: 2 });
    await waitFor(() => expect(heading).toHaveFocus());
    await user.click(screen.getByRole("button", { name: "Continue" }));
    const input = await screen.findByLabelText("Setup code");
    expect(
      screen.getByText("The setup session ended. Enter the setup code again to continue."),
    ).toBeVisible();
    await waitFor(() => expect(input).toHaveFocus());
  });

  // AC: SPEC-0012 AC-08
  it("never caches a handover URL that is not followed (finding 4)", async () => {
    let state: SetupState = makeSetupState("instance");
    network.use(
      onGet("/api/setup/state", () => json(state)),
      onPut("/api/setup/steps/{step}", () => {
        state = makeSetupState("admin");
        // Another host than the one entered: the wizard does not follow it.
        return json({ ...state, handover_url: `https://evil.example.com/setup#token=${TOKEN}` });
      }),
    );
    const { user, queryClient } = renderApp("/setup");
    await user.type(await screen.findByLabelText("Domain (optional)"), "panel.example.com");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Admin account", level: 2 })).toBeVisible();
    expect(serializedQueryCache(queryClient)).not.toContain(TOKEN);
  });

  // AC: SPEC-0012 AC-08
  it("keeps the handover reason after a reconnect (finding 5)", async () => {
    let handovers = 0;
    network.use(
      onPost("/api/setup/handover", () => {
        handovers += 1;
        return problem("token_invalid");
      }),
      onGet("/api/setup/state", () => json(makeAnonymousSetupState())),
    );
    renderApp(`/setup#token=${TOKEN}`);
    expect(await screen.findByText(/The link expired after 60 seconds/)).toBeVisible();
    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
    await screen.findByLabelText("Setup code");
    expect(screen.getByText(/The link expired after 60 seconds/)).toBeVisible();
    expect(handovers).toBe(1);
  });

  // AC: SPEC-0012 AC-08
  it("offers the import preview of the eggs step in a new tab and stays in the wizard (finding 6)", async () => {
    serveAuthState(makeAuthState());
    network.use(
      onGet("/api/setup/state", () => json(makeSetupState("eggs"))),
      onGet("/api/application/egg-index/sources", () => json({ data: [makeEggIndexSource()] })),
      onGet("/api/application/egg-index/eggs", () =>
        json({ data: [makeIndexEgg()], next_cursor: null }),
      ),
      onPost("/api/application/egg-index/eggs/{index_egg_id}/import", () =>
        json(makeImportPreview(), 201),
      ),
    );
    const { user, router } = renderApp("/setup");
    await user.click(await screen.findByRole("button", { name: "Import Paper" }));
    const link = await screen.findByRole("link", { name: /Review and confirm Paper/ });
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("href", `/admin/eggs/import?preview=${makeImportPreview().id}`);
    expect(router.state.location.pathname).toBe("/setup");
  });
});
