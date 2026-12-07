// Cloudflare Turnstile (SPEC-0009 D15, D59): opt-in. The script is added to the
// page only after the panel answered `kind: turnstile`; while the captcha is
// off or `pow`, nothing on the page contacts Cloudflare. The widget renders
// into an element the app owns (explicit rendering), never through markup the
// app injects.

import { trustedScriptURL } from "@/lib/trusted-types";

export const TURNSTILE_SCRIPT_URL =
  "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit";

export interface TurnstileOptions {
  sitekey: string;
  /**
   * The operation the token is for (`login`, `reset`, `setup`): siteverify
   * echoes it and the panel refuses a token of another operation
   * (TASK-0152 rv0152 F1).
   */
  action: string;
  callback: (token: string) => void;
  "expired-callback": () => void;
  "error-callback": () => void;
  language?: string;
  theme?: "auto" | "light" | "dark";
  /** `normal` is 300 px wide; `compact` (150 px) fits a 320 px screen. */
  size?: "normal" | "compact";
}

export interface TurnstileApi {
  render: (container: HTMLElement, options: TurnstileOptions) => string | undefined;
  reset: (widgetId: string) => void;
  remove: (widgetId: string) => void;
}

declare global {
  interface Window {
    turnstile?: TurnstileApi;
  }
}

let loading: Promise<TurnstileApi> | undefined;

/** A script that neither loads nor fails in this time counts as failed (a hanging network). */
export const TURNSTILE_LOAD_TIMEOUT_MS = 20_000;

/** Loads the Turnstile script once per page; rejects if it cannot load (network, CSP, timeout). */
export function loadTurnstile(): Promise<TurnstileApi> {
  if (window.turnstile !== undefined) return Promise.resolve(window.turnstile);
  if (loading !== undefined) return loading;
  const pending = new Promise<TurnstileApi>((resolve, reject) => {
    const script = document.createElement("script");
    // A plain string here is refused by the Trusted Types CSP (audit WEB-07).
    script.src = trustedScriptURL(TURNSTILE_SCRIPT_URL);
    script.async = true;
    script.dataset.captcha = "turnstile";
    const fail = (message: string) => {
      clearTimeout(timer);
      script.remove();
      reject(new Error(message));
    };
    const timer = setTimeout(
      () => fail("Turnstile did not load in time"),
      TURNSTILE_LOAD_TIMEOUT_MS,
    );
    script.onload = () => {
      clearTimeout(timer);
      if (window.turnstile !== undefined) resolve(window.turnstile);
      else fail("Turnstile did not start");
    };
    script.onerror = () => fail("Turnstile could not be loaded");
    document.head.append(script);
  });
  loading = pending;
  // A failed load may be retried (Try again).
  pending.catch(() => {
    if (loading === pending) loading = undefined;
  });
  return pending;
}
