// Google reCAPTCHA v2 invisible (SPEC-0009 D101): opt-in. The script is added
// to the page only after the panel answered `kind: recaptcha`; with every other
// kind nothing on the page contacts Google. The widget renders into an element
// the app owns. Google's script loads a second one and writes HTML: where the
// CSP does not allow that, nothing is loaded and the check says so.

import type { Locale } from "@/lib/i18n";
import { allowRecaptchaScript, trustedScriptURL } from "@/lib/trusted-types";

export function recaptchaScriptUrl(language: Locale): string {
  return `https://www.google.com/recaptcha/api.js?render=explicit&hl=${language}`;
}

export interface RecaptchaOptions {
  sitekey: string;
  size: "invisible";
  /** `inline`: Google's badge stands in the form, not over the page's corner. */
  badge: "inline";
  theme: "light" | "dark";
  callback: (token: string) => void;
  "expired-callback": () => void;
  "error-callback": () => void;
}

export interface RecaptchaApi {
  /** Calls back once the second script has started. */
  ready: (callback: () => void) => void;
  render: (container: HTMLElement, options: RecaptchaOptions) => number;
  /** Runs the check; Google opens a challenge when it wants one. */
  execute: (widgetId: number) => unknown;
  reset: (widgetId: number) => void;
}

declare global {
  interface Window {
    grecaptcha?: RecaptchaApi;
  }
}

/** A script that neither starts nor fails in this time counts as failed. */
export const RECAPTCHA_LOAD_TIMEOUT_MS = 20_000;

let loading: Promise<RecaptchaApi> | undefined;

/** Loads Google's script once per page; rejects if it cannot start (network, CSP, timeout). */
export function loadRecaptcha(language: Locale): Promise<RecaptchaApi> {
  if (loading !== undefined) return loading;
  const pending = new Promise<RecaptchaApi>((resolve, reject) => {
    const endScripts = allowRecaptchaScript();
    const script = document.createElement("script");
    const fail = (message: string) => {
      clearTimeout(timer);
      endScripts();
      script.remove();
      reject(new Error(message));
    };
    const timer = setTimeout(
      () => fail("reCAPTCHA did not start in time"),
      RECAPTCHA_LOAD_TIMEOUT_MS,
    );
    script.src = trustedScriptURL(recaptchaScriptUrl(language));
    script.async = true;
    script.dataset.captcha = "recaptcha";
    script.onload = () => {
      const api = window.grecaptcha;
      if (api === undefined) {
        fail("reCAPTCHA did not start");
        return;
      }
      api.ready(() => {
        clearTimeout(timer);
        endScripts();
        resolve(window.grecaptcha ?? api);
      });
    };
    script.onerror = () => fail("reCAPTCHA could not be loaded");
    document.head.append(script);
  });
  loading = pending;
  // A failed load may be retried (Try again).
  pending.catch(() => {
    if (loading === pending) loading = undefined;
  });
  return pending;
}
