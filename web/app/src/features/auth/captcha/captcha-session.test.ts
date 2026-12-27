import { type Problem, problems } from "@halvo/api-client";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  type CaptchaChallenge,
  type CaptchaDeps,
  CaptchaSession,
  type CaptchaView,
  EXPIRY_MARGIN_MS,
  SLOW_AFTER_MS,
} from "@/features/auth/captcha/captcha-session";
import { base64UrlEncode, CHALLENGE_BYTES, createSolver } from "@/features/auth/captcha/pow";
import type { RecaptchaApi, RecaptchaOptions } from "@/features/auth/captcha/recaptcha";
import type { TurnstileApi, TurnstileOptions } from "@/features/auth/captcha/turnstile";
import { ApiError } from "@/lib/api";

const SERVER_NOW = Date.parse("2026-11-25T10:00:00Z");

function encodedChallenge(difficulty = 8): string {
  const raw = new Uint8Array(CHALLENGE_BYTES + 32);
  for (let i = 0; i < 12; i++) raw[i] = "halvo-pow-v1".charCodeAt(i);
  raw[12] = 0;
  raw[13] = difficulty;
  new DataView(raw.buffer).setBigUint64(14, BigInt(SERVER_NOW / 1000 + 300), false);
  for (let i = 22; i < raw.length; i++) raw[i] = i;
  return base64UrlEncode(raw);
}

function powChallenge(overrides: Partial<CaptchaChallenge> = {}): CaptchaChallenge {
  return {
    kind: "pow",
    challenge: encodedChallenge(),
    difficulty: 8,
    expires_at: new Date(SERVER_NOW + 300_000).toISOString(),
    site_key: null,
    ...overrides,
  };
}

const OFF: CaptchaChallenge = {
  kind: "off",
  challenge: null,
  difficulty: null,
  expires_at: null,
  site_key: null,
};

/** Solves synchronously with the real solver (the worker's job), with one progress report. */
const syncSolve: CaptchaDeps["solvePow"] = async ({
  challenge,
  difficulty,
  onProgress,
  signal,
}) => {
  const solver = createSolver(challenge, difficulty);
  for (;;) {
    if (signal.aborted) throw signal.reason;
    const nonce = solver.step(64);
    if (nonce !== undefined) return nonce;
    onProgress(solver.tried);
    await Promise.resolve();
  }
};

function deps(overrides: Partial<CaptchaDeps> = {}): CaptchaDeps {
  return {
    fetchChallenge: vi.fn(async () => ({ challenge: powChallenge(), serverNow: SERVER_NOW })),
    solvePow: vi.fn(syncSolve),
    loadTurnstile: vi.fn(async () => {
      throw new Error("must not load");
    }),
    loadRecaptcha: vi.fn(async () => {
      throw new Error("must not load");
    }),
    language: () => "de",
    dark: () => false,
    ...overrides,
  };
}

function statuses(session: CaptchaSession): CaptchaView["status"][] {
  const seen: CaptchaView["status"][] = [session.getView().status];
  session.subscribe(() => {
    const status = session.getView().status;
    if (seen.at(-1) !== status) seen.push(status);
  });
  return seen;
}

async function until(session: CaptchaSession, status: CaptchaView["status"]) {
  await vi.waitFor(() => expect(session.getView().status).toBe(status));
}

/** Like `until`, but only through microtasks: vi.waitFor would move fake timers on. */
async function settle(session: CaptchaSession, status: CaptchaView["status"]) {
  for (let i = 0; i < 10_000 && session.getView().status !== status; i++) await Promise.resolve();
  expect(session.getView().status).toBe(status);
}

afterEach(() => {
  vi.useRealTimers();
});

describe("CaptchaSession: off (D59)", () => {
  it("sends nothing and never loads a third party's script", async () => {
    const d = deps({
      fetchChallenge: vi.fn(async () => ({ challenge: OFF, serverNow: SERVER_NOW })),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "off");
    expect(await session.take()).toEqual({ kind: "none" });
    expect(d.loadTurnstile).not.toHaveBeenCalled();
    expect(d.loadRecaptcha).not.toHaveBeenCalled();
    expect(d.solvePow).not.toHaveBeenCalled();
    expect(d.fetchChallenge).toHaveBeenCalledWith("login", expect.any(AbortSignal));
  });
});

describe("CaptchaSession: proof of work (D48)", () => {
  it("goes loading → solving → solved and hands out the solution once", async () => {
    const d = deps();
    const session = new CaptchaSession("reset", d);
    const seen = statuses(session);
    session.start();
    await until(session, "solved");
    expect(seen).toEqual(["loading", "solving", "solved"]);
    const taken = await session.take();
    expect(taken.kind).toBe("solution");
    if (taken.kind !== "solution") return;
    expect(taken.solution.kind).toBe("pow");
    expect(taken.solution.challenge).toBe(encodedChallenge());
    expect(taken.solution.nonce).toMatch(/^[A-Za-z0-9_-]{11}$/);
    // Single use: a second send without renew() gets a fresh proof, never the spent one.
    const again = await session.take();
    expect(again.kind).toBe("solution");
    expect(d.fetchChallenge).toHaveBeenCalledTimes(2);
    session.renew();
    await until(session, "solved");
    expect(d.fetchChallenge).toHaveBeenCalledTimes(3);
  });

  it("waits for a running search when the form is sent early", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const d = deps({
      solvePow: vi.fn(async (options) => {
        await gate;
        return syncSolve(options);
      }),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "solving");
    const taking = session.take();
    release();
    expect((await taking).kind).toBe("solution");
  });

  it("re-checks the expiry before a send, by the wall clock (throttled or paused timers)", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(SERVER_NOW);
    const d = deps();
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "solved");
    // The tab slept: the expiry timer has not fired, but the deadline has passed.
    vi.setSystemTime(SERVER_NOW + 300_000);
    expect(session.getView().status).toBe("solved");
    const taken = await session.take();
    expect(taken.kind).toBe("solution");
    expect(d.fetchChallenge).toHaveBeenCalledTimes(2);
    session.dispose();
  });

  it("marks a result a send waited for, so only then is it announced", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const session = new CaptchaSession(
      "login",
      deps({
        solvePow: vi.fn(async (options) => {
          await gate;
          return syncSolve(options);
        }),
      }),
    );
    const views: CaptchaView[] = [];
    session.subscribe(() => views.push(session.getView()));
    session.start();
    await until(session, "solving");
    const taking = session.take();
    release();
    await taking;
    expect(views).toContainEqual({ status: "solved", kind: "pow", waited: true });

    const plain = new CaptchaSession("login", deps());
    plain.start();
    await until(plain, "solved");
    expect(plain.getView()).toEqual({ status: "solved", kind: "pow", waited: false });
  });

  it("does not send when a required captcha cannot be solved (D94)", async () => {
    const solvePow = vi.fn(async () => Promise.reject(new Error("no worker")));
    const d = deps({ solvePow });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "failed");
    expect(await session.take()).toEqual({ kind: "blocked" });
    // One fresh attempt was made before giving up.
    expect(d.fetchChallenge).toHaveBeenCalledTimes(2);
    expect(session.getView()).toMatchObject({ status: "failed", kind: "pow" });
  });

  it("says slower devices take longer after a few seconds of solving", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const session = new CaptchaSession(
      "login",
      deps({ solvePow: vi.fn(() => new Promise<Uint8Array>(() => {})) }),
    );
    session.start();
    await settle(session, "solving");
    expect(session.getView()).toMatchObject({ slow: false });
    vi.advanceTimersByTime(SLOW_AFTER_MS);
    expect(session.getView()).toMatchObject({ status: "solving", slow: true });
    session.dispose();
  });

  it("solves at least the panel's difficulty", async () => {
    const d = deps({
      fetchChallenge: vi.fn(async () => ({
        challenge: powChallenge({ challenge: encodedChallenge(6), difficulty: 9 }),
        serverNow: SERVER_NOW,
      })),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "solved");
    expect(d.solvePow).toHaveBeenCalledWith(expect.objectContaining({ difficulty: 9 }));
  });

  it("expires by the panel's clock and solves a fresh challenge when the form is sent", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    // The browser clock is a day off; only the Date header counts.
    const d = deps({
      fetchChallenge: vi.fn(async () => ({
        challenge: powChallenge({ expires_at: new Date(SERVER_NOW + 60_000).toISOString() }),
        serverNow: SERVER_NOW,
      })),
    });
    const session = new CaptchaSession("setup", d);
    session.start();
    await settle(session, "solved");
    vi.advanceTimersByTime(60_000 - EXPIRY_MARGIN_MS - 1);
    expect(session.getView().status).toBe("solved");
    vi.advanceTimersByTime(1);
    expect(session.getView()).toEqual({ status: "expired", kind: "pow" });
    const taken = await session.take();
    expect(taken.kind).toBe("solution");
    expect(d.fetchChallenge).toHaveBeenCalledTimes(2);
  });

  it("falls back to the 5-minute lifetime without a Date header", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const d = deps({
      fetchChallenge: vi.fn(async () => ({ challenge: powChallenge(), serverNow: undefined })),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await settle(session, "solved");
    vi.advanceTimersByTime(300_000 - EXPIRY_MARGIN_MS - 1);
    expect(session.getView().status).toBe("solved");
    vi.advanceTimersByTime(1);
    expect(session.getView().status).toBe("expired");
  });

  it("fails on a rate limit with the wait, and Try again recovers", async () => {
    const fetchChallenge = vi
      .fn<CaptchaDeps["fetchChallenge"]>()
      .mockRejectedValueOnce(
        new ApiError(429, { ...problems.rate_limited, code: "rate_limited" } as Problem, 45),
      )
      .mockResolvedValue({ challenge: powChallenge(), serverNow: SERVER_NOW });
    const session = new CaptchaSession("login", deps({ fetchChallenge }));
    session.start();
    await until(session, "failed");
    expect(session.getView()).toEqual({
      status: "failed",
      kind: undefined,
      reason: "rate_limited",
      retryAfterSeconds: 45,
      retryBlocked: true,
    });
    // Before the wait has passed, Try again sends nothing (it would only be refused).
    session.retry();
    expect(fetchChallenge).toHaveBeenCalledTimes(1);
    session.start();
    await until(session, "solved");
  });

  it("sends without a captcha when the panel cannot say which one is on", async () => {
    const fetchChallenge = vi
      .fn<CaptchaDeps["fetchChallenge"]>()
      .mockRejectedValue(new TypeError("Failed to fetch"));
    const session = new CaptchaSession("login", deps({ fetchChallenge }));
    session.start();
    await until(session, "failed");
    // One more try at send time, then the panel decides (captcha_failed if one was needed).
    expect(await session.take()).toEqual({ kind: "none" });
    expect(fetchChallenge).toHaveBeenCalledTimes(2);
  });

  it("fails as unsupported on a challenge it cannot read or a worker failure", async () => {
    const unreadable = new CaptchaSession(
      "login",
      deps({
        fetchChallenge: vi.fn(async () => ({
          challenge: powChallenge({ challenge: "A".repeat(94) }),
          serverNow: SERVER_NOW,
        })),
      }),
    );
    unreadable.start();
    await until(unreadable, "failed");
    expect(unreadable.getView()).toMatchObject({ kind: "pow", reason: "unsupported" });

    const broken = new CaptchaSession(
      "login",
      deps({ solvePow: vi.fn(async () => Promise.reject(new Error("no worker"))) }),
    );
    broken.start();
    await until(broken, "failed");
    expect(broken.getView()).toMatchObject({ kind: "pow", reason: "unsupported" });
  });

  it("stops the search when disposed", async () => {
    let seenSignal: AbortSignal | undefined;
    const d = deps({
      solvePow: vi.fn(({ signal }) => {
        seenSignal = signal;
        return new Promise<Uint8Array>(() => {});
      }),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "solving");
    session.dispose();
    expect(seenSignal?.aborted).toBe(true);
  });
});

describe("CaptchaSession: Turnstile (D15, D59)", () => {
  function fakeTurnstile() {
    const widgets: TurnstileOptions[] = [];
    const api: TurnstileApi = {
      render: vi.fn((_container: HTMLElement, options: TurnstileOptions) => {
        widgets.push(options);
        return `w${widgets.length}`;
      }),
      reset: vi.fn(),
      remove: vi.fn(),
    };
    return { api, widgets };
  }
  const turnstileChallenge: CaptchaChallenge = {
    ...OFF,
    kind: "turnstile",
    site_key: "site-key-1",
  };

  it("renders the widget into the form and sends its token", async () => {
    const { api, widgets } = fakeTurnstile();
    const d = deps({
      fetchChallenge: vi.fn(async () => ({ challenge: turnstileChallenge, serverNow: SERVER_NOW })),
      loadTurnstile: vi.fn(async () => api),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "solving");
    session.attachTurnstile(document.createElement("div"));
    await vi.waitFor(() => expect(widgets).toHaveLength(1));
    expect(widgets[0]).toMatchObject({
      sitekey: "site-key-1",
      action: "login",
      language: "de",
      size: "compact",
    });
    expect(await session.take()).toEqual({ kind: "pending" });

    widgets[0]?.callback("token-1");
    expect(session.getView()).toEqual({ status: "solved", kind: "turnstile", waited: false });
    expect(await session.take()).toEqual({
      kind: "solution",
      solution: { kind: "turnstile", token: "token-1" },
    });
    session.renew();
    expect(api.reset).toHaveBeenCalledWith("w1");
    expect(session.getView()).toEqual({ status: "solving", kind: "turnstile" });

    widgets[0]?.["expired-callback"]();
    expect(session.getView()).toEqual({ status: "expired", kind: "turnstile" });
    expect(await session.take()).toEqual({ kind: "pending" });
  });

  it.each(["login", "reset", "setup"] as const)(
    "renders the %s widget with its operation as the action (rv0152 F1)",
    async (purpose) => {
      const { api, widgets } = fakeTurnstile();
      const session = new CaptchaSession(
        purpose,
        deps({
          fetchChallenge: vi.fn(async () => ({
            challenge: turnstileChallenge,
            serverNow: SERVER_NOW,
          })),
          loadTurnstile: vi.fn(async () => api),
        }),
      );
      session.start();
      await until(session, "solving");
      session.attachTurnstile(document.createElement("div"));
      await vi.waitFor(() => expect(widgets).toHaveLength(1));
      expect(widgets[0]?.action).toBe(purpose);
      session.dispose();
    },
  );

  it("fails when the script cannot load, and Try again loads it again", async () => {
    const { api } = fakeTurnstile();
    const loadTurnstile = vi
      .fn<CaptchaDeps["loadTurnstile"]>()
      .mockRejectedValueOnce(new Error("blocked"))
      .mockResolvedValue(api);
    const session = new CaptchaSession(
      "reset",
      deps({
        fetchChallenge: vi.fn(async () => ({
          challenge: turnstileChallenge,
          serverNow: SERVER_NOW,
        })),
        loadTurnstile,
      }),
    );
    session.start();
    await until(session, "failed");
    expect(session.getView()).toMatchObject({ kind: "turnstile", reason: "unavailable" });
    // The panel requires Turnstile: a send while it cannot load sends nothing (D94).
    loadTurnstile.mockRejectedValueOnce(new Error("blocked again"));
    expect(await session.take()).toEqual({ kind: "blocked" });
    session.retry();
    session.attachTurnstile(document.createElement("div"));
    await vi.waitFor(() => expect(api.render).toHaveBeenCalledTimes(1));
  });
});

// Task: TASK-0601 AC-02
describe("CaptchaSession: reCAPTCHA (D101)", () => {
  const recaptchaChallenge: CaptchaChallenge = {
    ...OFF,
    kind: "recaptcha",
    site_key: "site-key-2",
  };

  function fakeRecaptcha() {
    const widgets: { element: HTMLElement; options: RecaptchaOptions }[] = [];
    const api = {
      ready: vi.fn((callback: () => void) => callback()),
      render: vi.fn((element: HTMLElement, options: RecaptchaOptions) => {
        widgets.push({ element, options });
        // Google numbers its widgets from 0.
        return widgets.length - 1;
      }),
      execute: vi.fn<RecaptchaApi["execute"]>(),
      reset: vi.fn<RecaptchaApi["reset"]>(),
    };
    return { api, widgets };
  }

  function recaptchaDeps(api: RecaptchaApi, overrides: Partial<CaptchaDeps> = {}) {
    return deps({
      fetchChallenge: vi.fn(async () => ({ challenge: recaptchaChallenge, serverNow: SERVER_NOW })),
      loadRecaptcha: vi.fn(async () => api),
      ...overrides,
    });
  }

  /** A session whose invisible widget waits for the send. */
  async function ready(overrides: Partial<CaptchaDeps> = {}) {
    const { api, widgets } = fakeRecaptcha();
    const d = recaptchaDeps(api, overrides);
    const session = new CaptchaSession("login", d);
    const container = document.createElement("div");
    session.start();
    session.attachRecaptcha(container);
    await settle(session, "solving");
    for (let i = 0; i < 50 && widgets.length === 0; i++) await Promise.resolve();
    expect(session.getView()).toEqual({ status: "solving", kind: "recaptcha", phase: "ready" });
    return { api, widgets, session, container, d };
  }

  it("renders the invisible widget and never loads Turnstile", async () => {
    const { widgets, container, d, api } = await ready({ dark: () => true });
    expect(d.loadTurnstile).not.toHaveBeenCalled();
    expect(d.loadRecaptcha).toHaveBeenCalledWith("de");
    expect(widgets[0]?.options).toMatchObject({
      sitekey: "site-key-2",
      size: "invisible",
      badge: "inline",
      theme: "dark",
    });
    expect(widgets[0]?.element.parentElement).toBe(container);
    // Nothing is checked before the visitor sends the form.
    expect(api.execute).not.toHaveBeenCalled();
  });

  it("runs the check when the form is sent and sends its token once", async () => {
    const { api, widgets, session } = await ready();
    const first = session.take();
    await vi.waitFor(() => expect(api.execute).toHaveBeenCalledWith(0));
    expect(session.getView()).toMatchObject({ phase: "running" });
    widgets[0]?.options.callback("token-1");
    expect(await first).toEqual({
      kind: "solution",
      solution: { kind: "recaptcha", token: "token-1" },
    });
    session.renew();
    expect(api.reset).toHaveBeenCalledWith(0);
    expect(session.getView()).toMatchObject({ phase: "ready" });
    const second = session.take();
    await vi.waitFor(() => expect(api.execute).toHaveBeenCalledTimes(2));
    widgets[0]?.options.callback("token-2");
    expect(await second).toMatchObject({ solution: { token: "token-2" } });
  });

  it("does not hang on a challenge the visitor closed: Try again frees the form", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const { api, session, widgets } = await ready();
    const taking = session.take();
    for (let i = 0; i < 50 && api.execute.mock.calls.length === 0; i++) await Promise.resolve();
    vi.advanceTimersByTime(SLOW_AFTER_MS);
    // Google does not report a closed challenge.
    expect(session.getView()).toEqual({ status: "solving", kind: "recaptcha", phase: "challenge" });
    session.retry();
    expect(await taking).toEqual({ kind: "pending" });
    // The old widget's late answer is not taken for the new one's.
    widgets[0]?.options.callback("late");
    expect(session.getView()).toMatchObject({ phase: "ready" });
    // A new widget in a new element: Google renders into an element once.
    expect(widgets).toHaveLength(2);
    expect(widgets[1]?.element).not.toBe(widgets[0]?.element);
  });

  it("goes back to waiting when an unused token expires", async () => {
    const { session, widgets } = await ready();
    widgets[0]?.options.callback("token-1");
    expect(session.getView()).toMatchObject({ status: "solved" });
    widgets[0]?.options["expired-callback"]();
    expect(session.getView()).toMatchObject({ status: "solving", phase: "ready" });
  });

  it("sends nothing when the script cannot load, and Try again loads it again", async () => {
    const { api, widgets } = fakeRecaptcha();
    const loadRecaptcha = vi
      .fn<CaptchaDeps["loadRecaptcha"]>()
      .mockRejectedValueOnce(new Error("blocked"))
      .mockRejectedValueOnce(new Error("blocked again"))
      .mockResolvedValue(api);
    const session = new CaptchaSession("reset", recaptchaDeps(api, { loadRecaptcha }));
    session.start();
    await until(session, "failed");
    expect(session.getView()).toMatchObject({ kind: "recaptcha", reason: "unavailable" });
    expect(await session.take()).toEqual({ kind: "blocked" });
    session.retry();
    session.attachRecaptcha(document.createElement("div"));
    await vi.waitFor(() => expect(widgets).toHaveLength(1));
  });

  it.each([
    ["Google reports an error", (options: RecaptchaOptions) => options["error-callback"]()],
    ["the check cannot start", undefined],
  ])("sends nothing when %s", async (_name, fail) => {
    const { api, widgets, session } = await ready();
    if (fail === undefined) {
      api.execute.mockImplementation(() => {
        throw new Error("no client");
      });
    }
    const taking = session.take();
    await vi.waitFor(() => expect(api.execute).toHaveBeenCalled());
    const options = widgets[0]?.options;
    if (fail !== undefined && options !== undefined) fail(options);
    expect(await taking).toEqual({ kind: "blocked" });
    expect(session.getView()).toMatchObject({ status: "failed", kind: "recaptcha" });
  });

  it("fails without a site key and asks Google for nothing", async () => {
    const { api } = fakeRecaptcha();
    const d = recaptchaDeps(api, {
      fetchChallenge: vi.fn(async () => ({
        challenge: { ...recaptchaChallenge, site_key: "" },
        serverNow: SERVER_NOW,
      })),
    });
    const session = new CaptchaSession("login", d);
    session.start();
    await until(session, "failed");
    expect(d.loadRecaptcha).not.toHaveBeenCalled();
  });
});
