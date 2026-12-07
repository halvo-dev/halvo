// RFC 6238 TOTP codes for the SPEC-0009 flows (TASK-0089, D2).
//
// The harness computes the codes from the secret the panel shows once at
// enrollment; there is no clock injection and no sleep. HMAC-SHA1, 6 digits,
// 30 s steps. The panel accepts steps now ± 1 and refuses every step at or
// below the last one it accepted (S-10), so the harness tracks the last step
// it used per enrolled secret: the confirm uses the current step s, the login
// right after it step s + 1 (TASK-0089 "Do not"), and a code that would need
// a step beyond now + 1 is refused here instead of being waited for.

import { createHmac } from "node:crypto";

export const TOTP_PERIOD_S = 30;
export const TOTP_DIGITS = 6;

const BASE32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

/** RFC 4648 base32 without padding (the TotpSetup.secret format), upper case only. */
export function base32Decode(text: string): Buffer {
  if (!/^[A-Z2-7]+$/.test(text)) {
    throw new Error("a TOTP secret is base32 (A-Z, 2-7) without padding");
  }
  let bits = 0;
  let value = 0;
  const out: number[] = [];
  for (const c of text) {
    value = (value << 5) | BASE32.indexOf(c);
    bits += 5;
    if (bits >= 8) {
      out.push((value >>> (bits - 8)) & 0xff);
      bits -= 8;
    }
  }
  return Buffer.from(out);
}

/** The time step of `atMs` (Unix milliseconds). */
export const stepAt = (atMs: number): number => Math.floor(atMs / 1000 / TOTP_PERIOD_S);

/** RFC 4226 HOTP of `counter` with `digits` digits (RFC 6238 uses the time step as counter). */
export function hotp(key: Buffer, counter: number, digits = TOTP_DIGITS): string {
  if (!Number.isSafeInteger(counter) || counter < 0) {
    throw new Error("the HOTP counter is a non-negative integer");
  }
  const msg = Buffer.alloc(8);
  msg.writeBigUInt64BE(BigInt(counter));
  const mac = createHmac("sha1", key).update(msg).digest();
  const offset = (mac[mac.length - 1] as number) & 0x0f;
  const binary = mac.readUInt32BE(offset) & 0x7fffffff;
  return String(binary % 10 ** digits).padStart(digits, "0");
}

/** The 6-digit code of a base32 secret at time step `step`. */
export const totpAt = (secret: string, step: number): string => hotp(base32Decode(secret), step);

/**
 * The secret of an `otpauth://totp/…` URI and its parameters; refuses
 * anything but SHA1, 6 digits and 30 s (D2).
 */
export function parseOtpauth(uri: string): { secret: string; issuer: string | null } {
  const u = new URL(uri);
  if (u.protocol !== "otpauth:" || u.host !== "totp") {
    throw new Error("not an otpauth://totp/ URI");
  }
  const p = u.searchParams;
  const secret = p.get("secret") ?? "";
  if ((p.get("algorithm") ?? "SHA1") !== "SHA1") throw new Error("TOTP algorithm is not SHA1");
  if ((p.get("digits") ?? "6") !== "6") throw new Error("TOTP digits are not 6");
  if ((p.get("period") ?? "30") !== "30") throw new Error("TOTP period is not 30");
  base32Decode(secret);
  return { secret, issuer: p.get("issuer") };
}

/**
 * The codes of one enrolled secret. `next()` returns the code of the
 * smallest step that is after the last one used and not before now (≤ now +
 * 1, which the panel still accepts), and records it.
 */
export class TotpDevice {
  #last: number | null = null;
  readonly secret: string;
  readonly #now: () => number;

  constructor(secret: string, now: () => number = Date.now) {
    base32Decode(secret);
    this.secret = secret;
    this.#now = now;
  }

  /** The last step a code was produced for, or null. */
  get lastStep(): number | null {
    return this.#last;
  }

  next(): { code: string; step: number } {
    const current = stepAt(this.#now());
    // Never the window's lower edge: a request crossing a step boundary
    // would arrive as now − 2 and be refused.
    const step = this.#last === null ? current : Math.max(current, this.#last + 1);
    if (step > current + 1) {
      throw new Error(
        `TOTP step ${step} is beyond now + 1 (${current + 1}): a flow used more than two codes ` +
          "within one 30 s step; it must use a password or a recovery code instead of waiting",
      );
    }
    this.#last = step;
    return { code: totpAt(this.secret, step), step };
  }
}
