// The captcha of one form (SPEC-0009 D15, D48, D59): login, password reset or
// account setup. It asks the panel which captcha is on (`GET
// /api/client/auth/captcha?purpose=…`), then
// - `off`: nothing to show or send;
// - `pow`: solves the challenge in a Web Worker right away, while the visitor
//   types, and keeps the solution until the form is sent or it expires;
// - `turnstile`: loads Cloudflare's script (only now) and renders the widget;
// - `recaptcha`: loads Google's script (only now) and renders the invisible
//   widget (D101), which checks the visitor when the form is sent.
// A solution is single use (D48), so after every attempt the form calls
// `renew()`. An expired solution is replaced when the form is sent (retry on
// expiry). Expiry is measured from the panel's clock (the `Date` header of the
// challenge response), never from the browser's, and is checked again
// against a wall-clock deadline before every send (timers of hidden tabs are
// throttled and stop during sleep). The challenge's purpose is opaque to the
// client (D94): its bytes are hashed as received. When a captcha is required
// and cannot be solved, nothing is sent (D94); the check shows why, with a retry.

import { base64UrlEncode, expectedProgress, parseChallenge } from "@/features/auth/captcha/pow";
import type { PowSolveOptions } from "@/features/auth/captcha/pow-solver";
import type { RecaptchaApi } from "@/features/auth/captcha/recaptcha";
import type { TurnstileApi } from "@/features/auth/captcha/turnstile";
import type { Schemas } from "@/lib/api";
import { ApiError } from "@/lib/api";
import type { Locale } from "@/lib/i18n";

export type CaptchaPurpose = "login" | "reset" | "setup";
export type CaptchaSolution = Schemas["CaptchaSolution"];
export type CaptchaChallenge = Schemas["CaptchaChallenge"];
export type CaptchaKind = "pow" | "turnstile" | "recaptcha";

/** D15: a challenge lives 5 minutes; used when the answer has no usable `Date` header. */
export const POW_LIFETIME_MS = 5 * 60_000;
/** A solution this close to its expiry is not sent; a fresh one is solved instead. */
export const EXPIRY_MARGIN_MS = 20_000;
/** After this long, a running proof of work says that slower devices take longer. */
export const SLOW_AFTER_MS = 3_000;

export type CaptchaFailure = "unavailable" | "rate_limited" | "unsupported";

export type CaptchaView =
  | { status: "loading" }
  | { status: "off" }
  | { status: "solving"; kind: "pow"; progress: number; slow: boolean }
  | { status: "solving"; kind: "turnstile" }
  /**
   * `ready` waits for the send, `running` is the check of a send, `challenge`
   * a check that takes long: Google shows the visitor a challenge, and does
   * not tell when they close it.
   */
  | { status: "solving"; kind: "recaptcha"; phase: "loading" | "ready" | "running" | "challenge" }
  /** `waited`: a send waited for this result (only then is "passed" announced). */
  | { status: "solved"; kind: CaptchaKind; waited: boolean }
  | { status: "expired"; kind: CaptchaKind }
  | {
      status: "failed";
      kind: CaptchaKind | undefined;
      reason: CaptchaFailure;
      retryAfterSeconds?: number;
      /** True until the panel's Retry-After has passed (Try again would only be refused). */
      retryBlocked?: boolean;
    };

/**
 * What `take()` hands the form: a solution; `none` (send without: the captcha
 * is off, or the panel never said which one is on); `pending` (the widget
 * waits for the visitor); `blocked` (a captcha is required but could
 * not be solved: do not send, D94).
 */
export type CaptchaTake =
  | { kind: "solution"; solution: CaptchaSolution }
  | { kind: "none" }
  | { kind: "pending" }
  | { kind: "blocked" };

export interface CaptchaDeps {
  fetchChallenge: (
    purpose: CaptchaPurpose,
    signal: AbortSignal,
  ) => Promise<{ challenge: CaptchaChallenge; serverNow: number | undefined }>;
  solvePow: (options: PowSolveOptions) => Promise<Uint8Array>;
  loadTurnstile: () => Promise<TurnstileApi>;
  loadRecaptcha: (language: Locale) => Promise<RecaptchaApi>;
  /** The page language for the widgets. */
  language: () => Locale;
  /** Whether the page is dark; Google's badge does not follow it by itself. */
  dark: () => boolean;
}

/** The progress shown changes in steps of 1 %, so the view does not re-render per batch. */
const PROGRESS_STEP = 0.01;
/** The width of Turnstile's normal widget; narrower forms get the compact one (WCAG 1.4.10). */
const TURNSTILE_NORMAL_WIDTH = 300;

function busy(view: CaptchaView): boolean {
  if (view.status !== "solving") return view.status === "loading";
  if (view.kind === "recaptcha") return view.phase !== "ready";
  return view.kind === "pow";
}

export class CaptchaSession {
  private view: CaptchaView = { status: "loading" };
  private listeners = new Set<() => void>();
  private settledWaiters: (() => void)[] = [];
  private generation = 0;
  private controller: AbortController | undefined;
  private expiryTimer: ReturnType<typeof setTimeout> | undefined;
  private slowTimer: ReturnType<typeof setTimeout> | undefined;
  private retryTimer: ReturnType<typeof setTimeout> | undefined;
  /** Wall-clock end of the current proof's usable lifetime (`Date.now()` scale). */
  private deadline: number | undefined;
  private turnstileLoading = false;
  private solution: CaptchaSolution | undefined;
  /** The element of the reCAPTCHA widget; kept while a new challenge is fetched. */
  private recaptchaContainer: HTMLElement | undefined;
  private recaptcha: { siteKey: string; api: RecaptchaApi; widgetId?: number } | undefined;
  private turnstile:
    | { siteKey: string; api?: TurnstileApi; widgetId?: string; container?: HTMLElement }
    | undefined;

  constructor(
    private readonly purpose: CaptchaPurpose,
    private readonly deps: CaptchaDeps,
  ) {}

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getView = (): CaptchaView => this.view;

  private setView(view: CaptchaView) {
    this.view = view;
    for (const listener of this.listeners) listener();
    this.releaseWaiters();
  }

  /** Busy: the panel has not answered, a proof of work runs, or the Turnstile script loads. */
  private busy(): boolean {
    return busy(this.view) || this.turnstileLoading;
  }

  private releaseWaiters() {
    if (this.busy()) return;
    const waiters = this.settledWaiters;
    this.settledWaiters = [];
    for (const resolve of waiters) resolve();
  }

  /** Resolves once nothing is busy (a rendered Turnstile widget waiting for the visitor counts as settled). */
  private settled(): Promise<void> {
    if (!this.busy()) return Promise.resolve();
    return new Promise((resolve) => this.settledWaiters.push(resolve));
  }

  /** Fetches a fresh challenge and starts solving it (also: Try again). */
  start(): void {
    this.cancel();
    this.removeWidget();
    const generation = ++this.generation;
    const controller = new AbortController();
    this.controller = controller;
    this.setView({ status: "loading" });
    void this.run(generation, controller.signal);
  }

  private current(generation: number): boolean {
    return generation === this.generation;
  }

  private async run(generation: number, signal: AbortSignal): Promise<void> {
    let answer: Awaited<ReturnType<CaptchaDeps["fetchChallenge"]>>;
    try {
      answer = await this.deps.fetchChallenge(this.purpose, signal);
    } catch (error) {
      if (!this.current(generation)) return;
      const limited = error instanceof ApiError && error.code === "rate_limited";
      const wait = limited ? error.retryAfterSeconds : undefined;
      this.setView({
        status: "failed",
        kind: undefined,
        reason: limited ? "rate_limited" : "unavailable",
        ...(wait !== undefined ? { retryAfterSeconds: wait, retryBlocked: wait > 0 } : {}),
      });
      if (wait !== undefined && wait > 0) {
        this.retryTimer = setTimeout(() => {
          if (!this.current(generation) || this.view.status !== "failed") return;
          this.setView({ ...this.view, retryBlocked: false });
        }, wait * 1000);
      }
      return;
    }
    if (!this.current(generation)) return;
    const { challenge } = answer;
    if (challenge.kind === "off") {
      this.setView({ status: "off" });
    } else if (challenge.kind === "pow") {
      await this.runPow(generation, signal, challenge, answer.serverNow);
    } else if (challenge.kind === "turnstile") {
      await this.runTurnstile(generation, challenge);
    } else {
      await this.runRecaptcha(generation, challenge);
    }
  }

  private lifetime(challenge: CaptchaChallenge, serverNow: number | undefined): number {
    const expires = challenge.expires_at === null ? Number.NaN : Date.parse(challenge.expires_at);
    const left =
      serverNow !== undefined && !Number.isNaN(expires) ? expires - serverNow : POW_LIFETIME_MS;
    // Never longer than the contract's lifetime, whatever the clocks say.
    return Math.min(left, POW_LIFETIME_MS) - EXPIRY_MARGIN_MS;
  }

  private async runPow(
    generation: number,
    signal: AbortSignal,
    challenge: CaptchaChallenge,
    serverNow: number | undefined,
  ): Promise<void> {
    const encoded = challenge.challenge;
    const parsed = encoded === null ? undefined : parseChallenge(encoded);
    if (encoded === null || parsed === undefined) {
      this.setView({ status: "failed", kind: "pow", reason: "unsupported" });
      return;
    }
    const difficulty = Math.max(parsed.difficulty, challenge.difficulty ?? 0);
    const lifetime = Math.max(0, this.lifetime(challenge, serverNow));
    this.deadline = Date.now() + lifetime;
    this.expiryTimer = setTimeout(() => {
      if (this.current(generation)) this.expire();
    }, lifetime);
    let shown = 0;
    let slow = false;
    this.slowTimer = setTimeout(() => {
      if (!this.current(generation) || this.view.status !== "solving") return;
      slow = true;
      if (this.view.kind === "pow") this.setView({ ...this.view, slow: true });
    }, SLOW_AFTER_MS);
    this.setView({ status: "solving", kind: "pow", progress: 0, slow: false });
    try {
      const nonce = await this.deps.solvePow({
        challenge: parsed.bytes,
        difficulty,
        signal,
        onProgress: (tried) => {
          if (!this.current(generation)) return;
          const progress = Math.min(0.99, expectedProgress(tried, difficulty));
          if (progress - shown < PROGRESS_STEP) return;
          shown = progress;
          this.setView({ status: "solving", kind: "pow", progress, slow });
        },
      });
      if (!this.current(generation) || this.view.status === "expired") return;
      this.solution = { kind: "pow", challenge: encoded, nonce: base64UrlEncode(nonce) };
      this.setView({ status: "solved", kind: "pow", waited: this.settledWaiters.length > 0 });
    } catch {
      if (!this.current(generation) || signal.aborted) return;
      this.setView({ status: "failed", kind: "pow", reason: "unsupported" });
    }
  }

  private async runTurnstile(generation: number, challenge: CaptchaChallenge): Promise<void> {
    const siteKey = challenge.site_key;
    if (siteKey === null || siteKey === "") {
      this.setView({ status: "failed", kind: "turnstile", reason: "unavailable" });
      return;
    }
    const container = this.turnstile?.container;
    this.turnstile = { siteKey, ...(container !== undefined ? { container } : {}) };
    this.turnstileLoading = true;
    this.setView({ status: "solving", kind: "turnstile" });
    try {
      const api = await this.deps.loadTurnstile();
      if (!this.current(generation) || this.turnstile === undefined) return;
      this.turnstileLoading = false;
      this.turnstile.api = api;
      this.renderWidget(generation);
      this.releaseWaiters();
    } catch {
      if (!this.current(generation)) return;
      this.turnstileLoading = false;
      this.setView({ status: "failed", kind: "turnstile", reason: "unavailable" });
    }
  }

  private renderWidget(generation: number) {
    const widget = this.turnstile;
    if (widget?.api === undefined || widget.container === undefined) return;
    if (widget.widgetId !== undefined) return;
    try {
      const widgetId = widget.api.render(widget.container, {
        sitekey: widget.siteKey,
        // The panel binds a Turnstile token to its operation (rv0152 F1).
        action: this.purpose,
        language: this.deps.language(),
        theme: "auto",
        size: widget.container.clientWidth >= TURNSTILE_NORMAL_WIDTH ? "normal" : "compact",
        callback: (token) => {
          if (!this.current(generation)) return;
          this.solution = { kind: "turnstile", token };
          this.setView({ status: "solved", kind: "turnstile", waited: false });
        },
        "expired-callback": () => {
          if (!this.current(generation)) return;
          // Turnstile refreshes the token itself; until then nothing is sent.
          this.solution = undefined;
          this.setView({ status: "expired", kind: "turnstile" });
        },
        "error-callback": () => {
          if (!this.current(generation)) return;
          this.solution = undefined;
          this.setView({ status: "failed", kind: "turnstile", reason: "unavailable" });
        },
      });
      if (widgetId !== undefined) widget.widgetId = widgetId;
    } catch {
      if (!this.current(generation)) return;
      this.setView({ status: "failed", kind: "turnstile", reason: "unavailable" });
    }
  }

  /** The element the Turnstile widget renders into (React ref callback). */
  attachTurnstile = (container: HTMLElement | null): void => {
    if (container === null) {
      this.removeWidget();
      if (this.turnstile !== undefined) delete this.turnstile.container;
      return;
    }
    if (this.turnstile === undefined) {
      // Kept until the panel's answer arrives.
      this.turnstile = { siteKey: "", container };
      return;
    }
    this.turnstile.container = container;
    this.renderWidget(this.generation);
  };

  private async runRecaptcha(generation: number, challenge: CaptchaChallenge): Promise<void> {
    const siteKey = challenge.site_key;
    if (siteKey === null || siteKey === "") {
      this.setView({ status: "failed", kind: "recaptcha", reason: "unavailable" });
      return;
    }
    this.setView({ status: "solving", kind: "recaptcha", phase: "loading" });
    try {
      const api = await this.deps.loadRecaptcha(this.deps.language());
      if (!this.current(generation)) return;
      this.recaptcha = { siteKey, api };
      this.renderRecaptcha();
    } catch {
      this.recaptchaFailed(generation);
    }
  }

  private recaptchaFailed(generation: number) {
    if (!this.current(generation)) return;
    this.solution = undefined;
    clearTimeout(this.slowTimer);
    this.setView({ status: "failed", kind: "recaptcha", reason: "unavailable" });
  }

  private renderRecaptcha() {
    const widget = this.recaptcha;
    const container = this.recaptchaContainer;
    if (widget === undefined || container === undefined || widget.widgetId !== undefined) return;
    const generation = this.generation;
    // Google renders into an element once; every widget gets a new one.
    const element = document.createElement("div");
    container.replaceChildren(element);
    try {
      widget.widgetId = widget.api.render(element, {
        sitekey: widget.siteKey,
        size: "invisible",
        badge: "inline",
        theme: this.deps.dark() ? "dark" : "light",
        callback: (token) => {
          if (!this.current(generation)) return;
          clearTimeout(this.slowTimer);
          this.solution = { kind: "recaptcha", token };
          const waited = this.settledWaiters.length > 0;
          this.setView({ status: "solved", kind: "recaptcha", waited });
        },
        "expired-callback": () => {
          if (!this.current(generation)) return;
          // The next send runs the check again.
          this.solution = undefined;
          this.setView({ status: "solving", kind: "recaptcha", phase: "ready" });
        },
        "error-callback": () => this.recaptchaFailed(generation),
      });
      this.setView({ status: "solving", kind: "recaptcha", phase: "ready" });
    } catch {
      this.recaptchaFailed(generation);
    }
  }

  /** The check of one send; `settled()` waits for its token, its failure or Try again. */
  private executeRecaptcha() {
    const widget = this.recaptcha;
    if (widget?.widgetId === undefined) return;
    const generation = this.generation;
    this.setView({ status: "solving", kind: "recaptcha", phase: "running" });
    this.slowTimer = setTimeout(() => {
      if (!this.current(generation) || !busy(this.view)) return;
      this.setView({ status: "solving", kind: "recaptcha", phase: "challenge" });
    }, SLOW_AFTER_MS);
    try {
      widget.api.execute(widget.widgetId);
    } catch {
      this.recaptchaFailed(generation);
    }
  }

  /** The element the reCAPTCHA widget renders into (React ref callback). */
  attachRecaptcha = (container: HTMLElement | null): void => {
    this.recaptchaContainer = container ?? undefined;
    if (container === null && this.recaptcha !== undefined) delete this.recaptcha.widgetId;
    this.renderRecaptcha();
  };

  private removeWidget() {
    this.recaptcha = undefined;
    this.recaptchaContainer?.replaceChildren();
    const widget = this.turnstile;
    if (widget?.api !== undefined && widget.widgetId !== undefined) {
      try {
        widget.api.remove(widget.widgetId);
      } catch {
        // The widget is gone with its container.
      }
    }
    if (widget !== undefined) delete widget.widgetId;
  }

  /** The proof's lifetime is over (timer, or a deadline passed while timers were throttled). */
  private expire() {
    // A running search is useless now; the next send starts a fresh one.
    this.controller?.abort();
    this.solution = undefined;
    this.deadline = undefined;
    this.setView({ status: "expired", kind: "pow" });
  }

  private pastDeadline(): boolean {
    return this.deadline !== undefined && Date.now() >= this.deadline;
  }

  /**
   * The captcha for one send. A pow search still running is awaited; an
   * expired or failed check is repeated once first (and once more if the new
   * proof expired while the send waited). See CaptchaTake for the answers.
   */
  async take(): Promise<CaptchaTake> {
    if (this.view.status === "expired" && this.view.kind === "turnstile") {
      return { kind: "pending" };
    }
    const before = this.view;
    if (
      (before.status === "solved" || before.status === "solving") &&
      before.kind === "pow" &&
      this.pastDeadline()
    ) {
      this.expire();
    }
    // A spent solution (a second send without renew) is replaced like an expired one.
    const spent = this.view.status === "solved" && this.solution === undefined;
    if (this.view.status === "expired" || this.view.status === "failed" || spent) this.start();
    await this.settled();
    if (this.view.status === "expired") {
      this.start();
      await this.settled();
    }
    if (this.view.status === "solving" && this.view.kind === "recaptcha") {
      this.executeRecaptcha();
      await this.settled();
    }
    const view = this.getView();
    if (view.status === "off") return { kind: "none" };
    // Turnstile waits for the visitor, or a reCAPTCHA challenge was started again.
    if (view.status === "solving" && view.kind !== "pow") return { kind: "pending" };
    const solution = this.solution;
    if (view.status === "solved" && solution !== undefined && !this.pastDeadline()) {
      this.solution = undefined;
      return { kind: "solution", solution };
    }
    // The panel never said which captcha is on: it decides (captcha_failed if needed).
    if (view.status === "failed" && view.kind === undefined) return { kind: "none" };
    return { kind: "blocked" };
  }

  /** After a send: the solution is spent (D48 single use); prepare the next one. */
  renew(): void {
    if (this.view.status === "off") return;
    if (this.recaptcha?.widgetId !== undefined) {
      this.solution = undefined;
      try {
        this.recaptcha.api.reset(this.recaptcha.widgetId);
        this.setView({ status: "solving", kind: "recaptcha", phase: "ready" });
        return;
      } catch {
        // Fall back to a fresh start.
      }
    }
    if (this.turnstile?.widgetId !== undefined && this.turnstile.api !== undefined) {
      this.solution = undefined;
      try {
        this.turnstile.api.reset(this.turnstile.widgetId);
        this.setView({ status: "solving", kind: "turnstile" });
        return;
      } catch {
        // Fall back to a fresh start.
      }
    }
    this.start();
  }

  /** Try again after a failure: a new challenge, or a new widget. */
  retry(): void {
    if (this.view.status === "failed" && this.view.retryBlocked === true) return;
    this.start();
  }

  private cancel() {
    this.controller?.abort();
    this.controller = undefined;
    for (const timer of [this.expiryTimer, this.slowTimer, this.retryTimer]) {
      if (timer !== undefined) clearTimeout(timer);
    }
    this.expiryTimer = undefined;
    this.slowTimer = undefined;
    this.retryTimer = undefined;
    this.deadline = undefined;
    this.turnstileLoading = false;
    this.solution = undefined;
  }

  dispose(): void {
    this.generation++;
    this.cancel();
    this.removeWidget();
  }
}
