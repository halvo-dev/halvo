// Audit WEB-07 (TASK-0230): the panel's CSP enforces Trusted Types with the
// one policy "halvo". It creates script URLs only, for the panel's own origin
// and the exact Turnstile and reCAPTCHA scripts; it never creates HTML or script text.
import { afterEach, describe, expect, it, vi } from "vitest";
import { recaptchaScriptUrl } from "@/features/auth/captcha/recaptcha";
import { TURNSTILE_SCRIPT_URL } from "@/features/auth/captcha/turnstile";

interface Rules {
  createHTML?: unknown;
  createScript?: unknown;
  createScriptURL?: (input: string) => string;
}

/** A browser with Trusted Types: values are wrapped so a plain string is told apart. */
function installTrustedTypes() {
  const policies: { name: string; rules: Rules }[] = [];
  vi.stubGlobal("trustedTypes", {
    createPolicy(name: string, rules: Rules) {
      if (policies.some((policy) => policy.name === name)) {
        throw new TypeError(`policy ${name} exists`);
      }
      policies.push({ name, rules });
      return {
        createScriptURL: (input: string) => ({ trusted: rules.createScriptURL?.(input) }),
      };
    },
  });
  return policies;
}

async function load() {
  vi.resetModules();
  return import("@/lib/trusted-types");
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("trusted script URLs (audit WEB-07)", () => {
  it("creates the one policy halvo once, with script URLs only", async () => {
    const policies = installTrustedTypes();
    const { trustedScriptURL } = await load();
    trustedScriptURL("/assets/pow.worker-abc.js");
    trustedScriptURL(TURNSTILE_SCRIPT_URL);
    expect(policies).toHaveLength(1);
    expect(policies[0]?.name).toBe("halvo");
    expect(Object.keys(policies[0]?.rules ?? {})).toEqual(["createScriptURL"]);
  });

  it("allows the panel's own origin and the exact Turnstile script", async () => {
    installTrustedTypes();
    const { trustedScriptURL } = await load();
    const own = new URL("/assets/pow.worker-abc.js", window.location.href);
    expect(trustedScriptURL(own)).toEqual({ trusted: own.href });
    expect(trustedScriptURL("/assets/a.js")).toEqual({ trusted: `${own.origin}/assets/a.js` });
    expect(trustedScriptURL(TURNSTILE_SCRIPT_URL)).toEqual({ trusted: TURNSTILE_SCRIPT_URL });
  });

  // Task: TASK-0601 AC-02
  it.each(["en", "de"] as const)("allows the reCAPTCHA script in %s", async (locale) => {
    installTrustedTypes();
    const { trustedScriptURL } = await load();
    const url = recaptchaScriptUrl(locale);
    expect(trustedScriptURL(url)).toEqual({ trusted: url });
  });

  it("refuses every other script URL", async () => {
    installTrustedTypes();
    const { trustedScriptURL } = await load();
    for (const url of [
      "https://challenges.cloudflare.com/turnstile/v0/api.js",
      "https://challenges.cloudflare.com/other.js?render=explicit",
      "https://www.google.com/recaptcha/api.js",
      "https://www.google.com/recaptcha/api.js?render=explicit&hl=de&onload=alert",
      "https://www.google.com/recaptcha/enterprise.js?render=explicit&hl=de",
      "https://www.gstatic.com/recaptcha/releases/x/recaptcha__de.js",
      "https://evil.example/assets/a.js",
      "//evil.example/a.js",
      "data:text/javascript,alert(1)",
      "blob:https://evil.example/1",
      "javascript:alert(1)",
    ]) {
      expect(() => trustedScriptURL(url), url).toThrow(TypeError);
    }
  });

  it("passes the URL through where the browser has no Trusted Types", async () => {
    vi.stubGlobal("trustedTypes", undefined);
    const { trustedScriptURL } = await load();
    expect(trustedScriptURL(TURNSTILE_SCRIPT_URL)).toBe(TURNSTILE_SCRIPT_URL);
    expect(() => trustedScriptURL("https://evil.example/a.js")).toThrow(TypeError);
  });
});
