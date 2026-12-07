import { describe, expect, it } from "vitest";
import {
  base64UrlDecode,
  base64UrlEncode,
  CHALLENGE_BYTES,
  createSolver,
  expectedProgress,
  leadingZeroBits,
  parseChallenge,
  proofValid,
  sha256Short,
} from "@/features/auth/captcha/pow";

/** A D48 v1 challenge: prefix ‖ purpose ‖ difficulty ‖ expires_at ‖ random, then a 32-byte MAC. */
function makeChallenge({
  purpose = 0,
  difficulty = 18,
  expiresAt = 1_795_000_000,
  prefix = "halvo-pow-v1",
}: {
  purpose?: number;
  difficulty?: number;
  expiresAt?: number;
  prefix?: string;
} = {}): { bytes: Uint8Array; encoded: string } {
  const raw = new Uint8Array(CHALLENGE_BYTES + 32);
  const view = new DataView(raw.buffer);
  for (let i = 0; i < prefix.length; i++) raw[i] = prefix.charCodeAt(i);
  view.setUint8(12, purpose);
  view.setUint8(13, difficulty);
  view.setBigUint64(14, BigInt(expiresAt), false);
  for (let i = 22; i < raw.length; i++) raw[i] = (i * 37) & 0xff;
  return { bytes: raw.slice(0, CHALLENGE_BYTES), encoded: base64UrlEncode(raw) };
}

async function webCryptoSha256(message: Uint8Array<ArrayBuffer>): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", message));
}

describe("sha256Short", () => {
  it("matches the FIPS 180-2 vector for 'abc' and the empty message", () => {
    const hex = (bytes: Uint8Array) =>
      [...bytes].map((byte) => byte.toString(16).padStart(2, "0")).join("");
    expect(hex(sha256Short(new TextEncoder().encode("abc")))).toBe(
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
    );
    expect(hex(sha256Short(new Uint8Array()))).toBe(
      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    );
  });

  it("matches WebCrypto for every length up to one block", async () => {
    for (let length = 0; length <= 55; length++) {
      const message = Uint8Array.from({ length }, (_, i) => (i * 131 + length) & 0xff);
      expect(sha256Short(message)).toEqual(await webCryptoSha256(message));
    }
  });
});

describe("leadingZeroBits", () => {
  it("counts whole and partial bytes", () => {
    expect(leadingZeroBits(Uint8Array.from([0x80]))).toBe(0);
    expect(leadingZeroBits(Uint8Array.from([0x01]))).toBe(7);
    expect(leadingZeroBits(Uint8Array.from([0x00, 0x00, 0x3f]))).toBe(18);
    expect(leadingZeroBits(Uint8Array.from([0x00, 0x00]))).toBe(16);
  });
});

describe("parseChallenge (D48 v1)", () => {
  it("reads difficulty and expiry and keeps the 38 challenge bytes as received", () => {
    const { bytes, encoded } = makeChallenge({
      purpose: 1,
      difficulty: 20,
      expiresAt: 1_800_000_000,
    });
    expect(encoded).toMatch(/^[A-Za-z0-9_-]{94}$/);
    const parsed = parseChallenge(encoded);
    expect(parsed).toEqual({ bytes, difficulty: 20, expiresAt: 1_800_000_000 });
  });

  it("treats the purpose byte as opaque (D94): any value parses and is hashed unchanged", () => {
    for (const purpose of [0, 1, 2, 3, 0x6c, 0xff]) {
      const { bytes, encoded } = makeChallenge({ purpose });
      const parsed = parseChallenge(encoded);
      expect(parsed?.bytes).toEqual(bytes);
      expect(parsed?.bytes[12]).toBe(purpose);
    }
  });

  it("refuses another version, length, difficulty or encoding", () => {
    expect(parseChallenge(makeChallenge({ prefix: "halvo-pow-v2" }).encoded)).toBeUndefined();
    expect(parseChallenge(makeChallenge({ difficulty: 0 }).encoded)).toBeUndefined();
    expect(parseChallenge(makeChallenge().encoded.slice(0, 90))).toBeUndefined();
    expect(parseChallenge(`${makeChallenge().encoded.slice(0, 93)}+`)).toBeUndefined();
    expect(parseChallenge("")).toBeUndefined();
  });

  it("round-trips base64url without padding", () => {
    const bytes = Uint8Array.from({ length: 8 }, (_, i) => 250 + i);
    const text = base64UrlEncode(bytes);
    expect(text).toMatch(/^[A-Za-z0-9_-]{11}$/);
    expect(base64UrlDecode(text)).toEqual(bytes);
  });
});

describe("createSolver", () => {
  it("finds an 8-byte nonce whose SHA-256(challenge ‖ nonce) has the leading zero bits", async () => {
    const { bytes } = makeChallenge({ difficulty: 12 });
    const solver = createSolver(bytes, 12);
    let nonce: Uint8Array | undefined;
    while (nonce === undefined) nonce = solver.step(1024);
    expect(nonce).toHaveLength(8);
    expect(proofValid(bytes, nonce, 12)).toBe(true);
    // The same check through WebCrypto, so the fast path cannot fool itself.
    const message = new Uint8Array(46);
    message.set(bytes);
    message.set(nonce, 38);
    expect(leadingZeroBits(await webCryptoSha256(message))).toBeGreaterThanOrEqual(12);
    expect(base64UrlEncode(nonce)).toMatch(/^[A-Za-z0-9_-]{11}$/);
  });

  it("agrees with the plain hash for every nonce it tries, including above 2^32", () => {
    const { bytes } = makeChallenge();
    const solver = createSolver(bytes, 4);
    // Every nonce the fast path accepts is valid, and the first valid one is found.
    let firstValid = -1;
    for (let n = 0; n < 256 && firstValid < 0; n++) {
      if (proofValid(bytes, solver.nonceAt(n), 4)) firstValid = n;
    }
    const found = solver.step(256);
    expect(found).toEqual(solver.nonceAt(firstValid));
    const high = solver.nonceAt(2 ** 32 + 5);
    expect([...high]).toEqual([0, 0, 0, 1, 0, 0, 0, 5]);
  });

  it("refuses a challenge of the wrong size or difficulty", () => {
    expect(() => createSolver(new Uint8Array(37), 18)).toThrow(RangeError);
    expect(() => createSolver(makeChallenge().bytes, 0)).toThrow(RangeError);
  });
});

describe("expectedProgress", () => {
  it("rises from 0 towards 1 around 2^difficulty tries", () => {
    expect(expectedProgress(0, 18)).toBe(0);
    expect(expectedProgress(2 ** 18, 18)).toBeCloseTo(0.632, 3);
    expect(expectedProgress(2 ** 22, 18)).toBeGreaterThan(0.99);
  });
});
