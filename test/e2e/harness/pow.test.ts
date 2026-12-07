// Unit tests of the runner's proof-of-work solver (harness/pow.ts; node
// --test, no stack). The panel-side format vectors are TASK-0152's.

import assert from "node:assert/strict";
import { createHash, randomBytes } from "node:crypto";
import { describe, it } from "node:test";
import { leadingZeroBits, solvePow } from "./pow.ts";

function challengeOf(purpose: number, difficulty: number): string {
  const c = Buffer.alloc(38);
  c.write("halvo-pow-v1", 0, "latin1");
  c[12] = purpose;
  c[13] = difficulty;
  c.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 1000) + 300), 14);
  randomBytes(16).copy(c, 22);
  return Buffer.concat([c, randomBytes(32)]).toString("base64url");
}

describe("pow (SPEC-0009 D48)", () => {
  it("counts leading zero bits", () => {
    assert.equal(leadingZeroBits(Uint8Array.of(0x80)), 0);
    assert.equal(leadingZeroBits(Uint8Array.of(0x00, 0x01)), 15);
    assert.equal(leadingZeroBits(Uint8Array.of(0x00, 0x00)), 16);
  });

  it("solves over the 38 challenge bytes and an 8-byte nonce, not the MAC", () => {
    const challenge = challengeOf(2, 12);
    assert.match(challenge, /^[A-Za-z0-9_-]{94}$/);
    const sol = solvePow(challenge, 12);
    assert.equal(sol.kind, "pow");
    assert.equal(sol.challenge, challenge);
    assert.match(sol.nonce, /^[A-Za-z0-9_-]{11}$/);
    const raw = Buffer.from(challenge, "base64url");
    const digest = createHash("sha256")
      .update(Buffer.concat([raw.subarray(0, 38), Buffer.from(sol.nonce, "base64url")]))
      .digest();
    assert.ok(leadingZeroBits(digest) >= 12);
  });

  it("refuses a challenge of another length and gives up after maxTries", () => {
    assert.throws(() => solvePow(Buffer.alloc(69).toString("base64url"), 8), /69 bytes/);
    assert.throws(() => solvePow(challengeOf(1, 24), 24, 4), /no proof of work/);
  });
});
