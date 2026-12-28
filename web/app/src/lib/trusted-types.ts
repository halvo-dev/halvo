// Trusted Types (05 § Security, audit WEB-07): the panel's CSP sends
// `require-trusted-types-for 'script'; trusted-types halvo`, so the browser
// refuses plain strings at every DOM XSS sink and only this module's policy
// may create the values. It creates script URLs and nothing else: the app
// writes no HTML and no script text (React escapes text; the console writes
// terminal data). A second policy named "halvo" is refused by the browser.
// Only while the captcha is reCAPTCHA the CSP also names `default` (below) and
// `goog#html`, which Google's own script creates.

import { LOCALES } from "@/lib/i18n";

/** A script URL value of the Trusted Types API, typed as what the DOM setters accept. */
export type TrustedScriptURLValue = string;

interface TrustedTypesPolicy {
  createScriptURL(input: string): unknown;
}

interface TrustedTypesFactory {
  createPolicy(
    name: string,
    rules: { createScriptURL: (input: string) => string | null },
  ): TrustedTypesPolicy;
}

const trustedTypesFactory = () =>
  (globalThis as { trustedTypes?: TrustedTypesFactory }).trustedTypes;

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
    const factory = trustedTypesFactory();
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
 * The one script Google's loader (api.js) adds, as a plain string: a release of
 * reCAPTCHA on Google's host for static files.
 */
const RECAPTCHA_RELEASE =
  /^https:\/\/www\.gstatic\.com\/recaptcha\/releases\/[\w-]{1,64}\/recaptcha__[a-z_]{2,16}\.js$/;

let recaptchaPolicy = false;
let recaptchaLoads = false;

/**
 * Lets Google's loader add its script (SPEC-0009 D101) until the returned
 * function is called. The browser asks the policy `default` about every plain
 * string at a sink. It is created here and nowhere else, so a page that never
 * loads reCAPTCHA has none; the browser cannot remove it again, so before and
 * after the load it refuses everything, like a page without it. Throws where
 * the CSP does not name it: reCAPTCHA cannot start there.
 */
export function allowRecaptchaScript(): () => void {
  if (!recaptchaPolicy) {
    trustedTypesFactory()?.createPolicy("default", {
      createScriptURL: (input) => (recaptchaLoads && RECAPTCHA_RELEASE.test(input) ? input : null),
    });
    recaptchaPolicy = true;
  }
  recaptchaLoads = true;
  return () => {
    recaptchaLoads = false;
  };
}

/**
 * `new Worker(url, options)` with the URL through the policy. Bind it to the
 * name `Worker` in the module that starts the worker: Vite bundles a worker
 * only from the literal `new Worker(new URL("…", import.meta.url))`.
 */
export const TrustedWorker = function TrustedWorker(url: string | URL, options?: WorkerOptions) {
  return new globalThis.Worker(trustedScriptURL(url), options);
} as unknown as typeof globalThis.Worker;
