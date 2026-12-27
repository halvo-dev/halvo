// SPEC-0009 D15, D48, D59 (TASK-0154): the captcha of the mock panel. The kind
// and the difficulty come from the mock settings store (`auth.captcha`,
// `auth.captcha.pow_difficulty`, `auth.turnstile.site_key`), so changing the
// admin setting changes the login page. `pow` issues real v1 challenges
// (prefix ‖ purpose ‖ difficulty ‖ expires_at ‖ random, then a random stand-in
// for the MAC) and checks proofs like the panel: the issued challenge, its
// purpose, its expiry, single use and the leading zero bits. Turnstile and
// reCAPTCHA tokens are accepted as they come: nothing here asks a third party.
import type { HttpHandler } from "msw";
import {
  base64UrlDecode,
  base64UrlEncode,
  CHALLENGE_BYTES,
  POW_PREFIX,
  proofValid,
} from "@/features/auth/captcha/pow";
import type { Schemas } from "@/lib/api";
import { json, onGet, problem } from "@/mocks/http";

type Purpose = "login" | "reset" | "setup";
const PURPOSE_BYTE: Record<Purpose, number> = { login: 0, reset: 1, setup: 2 };
const LIFETIME_MS = 5 * 60_000;

export interface CaptchaMockContext {
  kind: () => "off" | "pow" | "turnstile" | "recaptcha";
  difficulty: () => number;
  siteKey: () => string;
  /** `captcha-limited`: the first challenge request is rate-limited. */
  limitFirst: () => boolean;
}

interface Issued {
  purpose: Purpose;
  difficulty: number;
  expiresAt: number;
  redeemed: boolean;
}

export function createCaptchaMock(ctx: CaptchaMockContext): {
  handlers: HttpHandler[];
  /** The body of `GET /api/client/auth/captcha` for the current setting (a new challenge for pow). */
  answer: (purpose: Purpose) => Schemas["CaptchaChallenge"];
  /** Whether the request's captcha passes (always true while the captcha is off). */
  verify: (purpose: Purpose, solution: Schemas["CaptchaSolution"] | undefined) => boolean;
} {
  const issued = new Map<string, Issued>();
  let limited = false;

  function issue(purpose: Purpose): Schemas["CaptchaChallenge"] {
    const difficulty = ctx.difficulty();
    const expiresAt = Date.now() + LIFETIME_MS;
    const raw = new Uint8Array(CHALLENGE_BYTES + 32);
    const view = new DataView(raw.buffer);
    for (let i = 0; i < POW_PREFIX.length; i++) raw[i] = POW_PREFIX.charCodeAt(i);
    view.setUint8(12, PURPOSE_BYTE[purpose]);
    view.setUint8(13, difficulty);
    view.setBigUint64(14, BigInt(Math.floor(expiresAt / 1000)), false);
    crypto.getRandomValues(raw.subarray(22));
    const challenge = base64UrlEncode(raw);
    issued.set(challenge, { purpose, difficulty, expiresAt, redeemed: false });
    return {
      kind: "pow",
      challenge,
      difficulty,
      expires_at: new Date(expiresAt).toISOString(),
      site_key: null,
    };
  }

  function answer(purpose: Purpose): Schemas["CaptchaChallenge"] {
    const kind = ctx.kind();
    if (kind === "pow") return issue(purpose);
    return {
      kind,
      challenge: null,
      difficulty: null,
      expires_at: null,
      site_key: kind === "off" ? null : ctx.siteKey(),
    };
  }

  return {
    answer,
    handlers: [
      onGet("/api/client/auth/captcha", ({ request }) => {
        const purpose = new URL(request.url).searchParams.get("purpose");
        if (purpose !== "login" && purpose !== "reset" && purpose !== "setup") {
          return problem("validation_failed");
        }
        if (ctx.limitFirst() && !limited) {
          limited = true;
          return problem("rate_limited", { retryAfterSeconds: 2 });
        }
        const body = answer(purpose);
        const response = json(body);
        // The panel's clock: the page measures the challenge lifetime from it.
        response.headers.set("Date", new Date().toUTCString());
        return response;
      }),
    ],
    verify(purpose, solution) {
      const kind = ctx.kind();
      if (kind === "off") return true;
      if (solution === undefined || solution.kind !== kind) return false;
      if (kind !== "pow") return typeof solution.token === "string" && solution.token !== "";
      const record = solution.challenge === undefined ? undefined : issued.get(solution.challenge);
      const raw =
        solution.challenge === undefined ? undefined : base64UrlDecode(solution.challenge);
      const nonce = solution.nonce === undefined ? undefined : base64UrlDecode(solution.nonce);
      if (record === undefined || raw === undefined || nonce === undefined) return false;
      if (record.redeemed || record.purpose !== purpose || record.expiresAt <= Date.now()) {
        return false;
      }
      // Redeemed even when the proof is wrong: one attempt per challenge.
      record.redeemed = true;
      return proofValid(raw.slice(0, CHALLENGE_BYTES), nonce, record.difficulty);
    },
  };
}
