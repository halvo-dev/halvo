// Trusted Types (05 § Security, audit WEB-07): the panel's CSP sends
// `require-trusted-types-for 'script'; trusted-types halvo`, so the browser
// refuses plain strings at every DOM XSS sink and only this module's policy
// may create the values. It creates script URLs and nothing else: the app
// writes no HTML and no script text (React escapes text; the console writes
// terminal data). A second policy named "halvo" is refused by the browser.

import { LOCALES } from "@/lib/i18n";

/** A script URL value of the Trusted Types API, typed as what the DOM setters accept. */
export type TrustedScriptURLValue = string;

interface TrustedTypesPolicy {
  createScriptURL(input: string): unknown;
}

interface TrustedTypesFactory {
  createPolicy(
    name: string,
    rules: { createScriptURL: (input: string) => string },
  ): TrustedTypesPolicy;
}

export const TRUSTED_TYPES_POLICY = "halvo";

/**
 * The third-party scripts the app adds, with exactly the URLs of
 * features/auth/captcha: Turnstile (SPEC-0009 D15) and reCAPTCHA (D101), the
 * latter in each language of the app.
 */
const THIRD_PARTY_SCRIPTS: ReadonlySet<string> = new Set([
  "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit",
  ...Object.keys(LOCALES).map(
    (locale) => `https://www.google.com/recaptcha/api.js?render=explicit&hl=${locale}`,
  ),
]);

/**
 * The script URLs the app loads: its own origin (the bundle, the proof-of-work
 * worker), which script-src 'self' allows anyway, and the listed third-party
 * scripts. data:, blob:, javascript: and every other origin are refused.
 */
function checkScriptURL(input: string): string {
  const url = new URL(input, window.location.href);
  if (THIRD_PARTY_SCRIPTS.has(url.href)) return url.href;
  if (
    (url.protocol === "https:" || url.protocol === "http:") &&
    url.origin === window.location.origin
  ) {
    return url.href;
  }
  throw new TypeError(`Trusted Types: the script URL ${url.origin} is not allowed.`);
}

let policy: TrustedTypesPolicy | null | undefined;

function getPolicy(): TrustedTypesPolicy | null {
  if (policy === undefined) {
    const factory = (globalThis as { trustedTypes?: TrustedTypesFactory }).trustedTypes;
    policy =
      factory === undefined
        ? null
        : factory.createPolicy(TRUSTED_TYPES_POLICY, { createScriptURL: checkScriptURL });
  }
  return policy;
}

/**
 * `url` as a value for `script.src` or `new Worker(…)`; throws for a URL the
 * policy refuses, also in browsers without Trusted Types.
 */
export function trustedScriptURL(url: string | URL): TrustedScriptURLValue {
  const input = url.toString();
  const active = getPolicy();
  if (active === null) return checkScriptURL(input);
  return active.createScriptURL(input) as TrustedScriptURLValue;
}

/**
 * `new Worker(url, options)` with the URL through the policy. Bind it to the
 * name `Worker` in the module that starts the worker: Vite bundles a worker
 * only from the literal `new Worker(new URL("…", import.meta.url))`.
 */
export const TrustedWorker = function TrustedWorker(url: string | URL, options?: WorkerOptions) {
  return new globalThis.Worker(trustedScriptURL(url), options);
} as unknown as typeof globalThis.Worker;
