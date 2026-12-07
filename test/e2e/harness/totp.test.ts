// Unit tests of the harness TOTP codes (harness/totp.ts; node --test, no stack).

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { base32Decode, hotp, parseOtpauth, stepAt, TotpDevice, totpAt } from "./totp.ts";

/** RFC 6238 appendix B: the SHA-1 seed "12345678901234567890". */
const SEED = Buffer.from("12345678901234567890", "ascii");
const SEED_B32 = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";

describe("RFC 6238 (D2)", () => {
  it("decodes base32 without padding", () => {
    assert.deepEqual(base32Decode(SEED_B32), SEED);
    assert.throws(() => base32Decode("gezd"), /base32/);
    assert.throws(() => base32Decode("GEZD===="), /base32/);
  });

  for (const [seconds, eight] of [
    [59, "94287082"],
    [1111111109, "07081804"],
    [1111111111, "14050471"],
    [1234567890, "89005924"],
    [2000000000, "69279037"],
    [20000000000, "65353130"],
  ] as const) {
    it(`matches the appendix B vector at T = ${seconds}`, () => {
      const step = stepAt(seconds * 1000);
      assert.equal(hotp(SEED, step, 8), eight);
      // Six digits are the same binary modulo 10^6.
      assert.equal(totpAt(SEED_B32, step), eight.slice(2));
    });
  }

  it("parses the otpauth URI and refuses other parameters", () => {
    const ok = `otpauth://totp/Halvo:e2e?secret=${SEED_B32}&issuer=Halvo&algorithm=SHA1&digits=6&period=30`;
    assert.deepEqual(parseOtpauth(ok), { secret: SEED_B32, issuer: "Halvo" });
    assert.throws(() => parseOtpauth(ok.replace("SHA1", "SHA256")), /SHA1/);
    assert.throws(() => parseOtpauth(ok.replace("digits=6", "digits=8")), /digits/);
    assert.throws(() => parseOtpauth(ok.replace("period=30", "period=60")), /period/);
    assert.throws(() => parseOtpauth(ok.replace("otpauth://totp", "otpauth://hotp")), /totp/);
  });
});

describe("TotpDevice (S-10, TASK-0089: no sleeps)", () => {
  it("uses now, then now + 1, and refuses a third code within the same step", () => {
    let now = 1_700_000_005_000; // 5 s into a step
    const device = new TotpDevice(SEED_B32, () => now);
    const s = stepAt(now);
    assert.deepEqual(device.next(), { code: totpAt(SEED_B32, s), step: s });
    assert.deepEqual(device.next(), { code: totpAt(SEED_B32, s + 1), step: s + 1 });
    assert.throws(() => device.next(), /beyond now \+ 1/);
    // One step later the next code is s + 2 (still ≤ now + 1).
    now += 30_000;
    assert.equal(device.next().step, s + 2);
  });

  it("never reuses a step and uses the current one after a long pause", () => {
    let now = 1_700_000_000_000;
    const device = new TotpDevice(SEED_B32, () => now);
    const first = device.next().step;
    now += 10 * 30_000;
    const later = device.next().step;
    assert.equal(later, stepAt(now));
    assert.ok(later > first);
  });
});
