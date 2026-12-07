// The built-in proof of work from the runner's side (SPEC-0009 D15, D48, D94),
// for the captcha steps that send a request without the browser's form: the
// password reset request and the account-setup resend.
//
// The panel's challenge is base64url(challenge ‖ HMAC-SHA256) with
//   challenge = "halvo-pow-v1" ‖ purpose (1 byte) ‖ difficulty (1 byte) ‖
//               expires_at (8 bytes, big-endian) ‖ random (16 bytes)
// (38 bytes). A proof is an 8-byte nonce with SHA-256(challenge ‖ nonce)
// having at least `difficulty` leading zero bits. Like the browser, the
// harness hashes the 38 bytes as received and never reads the purpose byte
// (D94): the panel alone binds and checks it.

import { createHash } from "node:crypto";
import type { Page } from "@playwright/test";
import { call } from "./network.ts";

export type CaptchaPurpose = "login" | "reset" | "setup";

export interface PowSolution {
  kind: "pow";
  challenge: string;
  nonce: string;
}

const CHALLENGE_BYTES = 38;
const MAC_BYTES = 32;
const NONCE_BYTES = 8;

/** The number of leading zero bits of `digest`. */
export function leadingZeroBits(digest: Uint8Array): number {
  let bits = 0;
  for (const byte of digest) {
    if (byte === 0) {
      bits += 8;
      continue;
    }
    return bits + Math.clz32(byte) - 24;
  }
  return bits;
}

/**
 * Finds the first nonce (counting up from 0) for `challenge` (the panel's
 * base64url string) at `difficulty` bits. Throws after `maxTries`, which at
 * the run's 16 bits is never reached in practice (expected 2^16 tries).
 */
export function solvePow(challenge: string, difficulty: number, maxTries = 1 << 26): PowSolution {
  const raw = Buffer.from(challenge, "base64url");
  if (raw.length !== CHALLENGE_BYTES + MAC_BYTES) {
    throw new Error(`pow challenge has ${raw.length} bytes, want ${CHALLENGE_BYTES + MAC_BYTES}`);
  }
  const input = Buffer.alloc(CHALLENGE_BYTES + NONCE_BYTES);
  raw.copy(input, 0, 0, CHALLENGE_BYTES);
  for (let n = 0; n < maxTries; n++) {
    input.writeBigUInt64BE(BigInt(n), CHALLENGE_BYTES);
    const digest = createHash("sha256").update(input).digest();
    if (leadingZeroBits(digest) >= difficulty) {
      return {
        kind: "pow",
        challenge,
        nonce: input.subarray(CHALLENGE_BYTES).toString("base64url"),
      };
    }
  }
  throw new Error(`no proof of work within ${maxTries} tries at ${difficulty} bits`);
}

/** Fetches a challenge of `purpose` in `page`'s context and solves it. */
export async function powFor(
  page: Page,
  panelURL: string,
  purpose: CaptchaPurpose,
): Promise<PowSolution> {
  const res = await call<{ kind: string; challenge: string | null; difficulty: number | null }>(
    page,
    panelURL,
    "GET",
    `/api/client/auth/captcha?purpose=${purpose}`,
  );
  const body = res.body;
  if (res.status !== 200 || body?.kind !== "pow" || !body.challenge || !body.difficulty) {
    throw new Error(`captcha challenge (${purpose}): ${res.status} ${res.problem.code ?? ""}`);
  }
  return solvePow(body.challenge, body.difficulty);
}
