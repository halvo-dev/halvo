// The built-in proof of work (SPEC-0009 D15, D48): the panel's challenge v1 is
// base64url(challenge ‖ HMAC-SHA256), where challenge =
//   "halvo-pow-v1" ‖ purpose (1 byte) ‖ difficulty (1 byte) ‖
//   expires_at (8 bytes, Unix seconds, big-endian) ‖ random (16 bytes)
// (38 bytes). A proof is an 8-byte nonce such that SHA-256(challenge ‖ nonce)
// has at least `difficulty` leading zero bits. The browser never checks the MAC
// (it has no key); it only needs the 38 challenge bytes. The purpose byte is
// opaque to the client (SPEC-0009 D94): the panel binds and verifies it, the
// browser hashes the bytes as received and never interprets them.
//
// SHA-256(challenge ‖ nonce) is 46 bytes, so it is a single padded 64-byte
// block: the solver runs one compression per nonce with a hand-written
// SHA-256 (no WebCrypto round trip per hash, which would cost far more than the
// hash itself). Pure and synchronous; the Web Worker (pow.worker.ts) runs it.

export const POW_PREFIX = "halvo-pow-v1";
export const CHALLENGE_BYTES = 38;
const MAC_BYTES = 32;
export const NONCE_BYTES = 8;
export interface PowChallenge {
  /** The 38 challenge bytes (without the MAC), exactly as received. */
  bytes: Uint8Array;
  difficulty: number;
  /** Unix seconds. */
  expiresAt: number;
}

const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);
const H = new Uint32Array([
  0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
]);

/** One SHA-256 compression of the 16-word block `w` (extended in place to 64 words) from the IV. */
function compress(w: Uint32Array, out: Uint32Array): void {
  for (let i = 16; i < 64; i++) {
    const x = w[i - 15] as number;
    const y = w[i - 2] as number;
    const s0 = ((x >>> 7) | (x << 25)) ^ ((x >>> 18) | (x << 14)) ^ (x >>> 3);
    const s1 = ((y >>> 17) | (y << 15)) ^ ((y >>> 19) | (y << 13)) ^ (y >>> 10);
    w[i] = ((w[i - 16] as number) + s0 + (w[i - 7] as number) + s1) | 0;
  }
  let a = H[0] as number;
  let b = H[1] as number;
  let c = H[2] as number;
  let d = H[3] as number;
  let e = H[4] as number;
  let f = H[5] as number;
  let g = H[6] as number;
  let h = H[7] as number;
  for (let i = 0; i < 64; i++) {
    const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
    const ch = (e & f) ^ (~e & g);
    const t1 = (h + S1 + ch + (K[i] as number) + (w[i] as number)) | 0;
    const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
    const maj = (a & b) ^ (a & c) ^ (b & c);
    const t2 = (S0 + maj) | 0;
    h = g;
    g = f;
    f = e;
    e = (d + t1) | 0;
    d = c;
    c = b;
    b = a;
    a = (t1 + t2) | 0;
  }
  out[0] = ((H[0] as number) + a) | 0;
  out[1] = ((H[1] as number) + b) | 0;
  out[2] = ((H[2] as number) + c) | 0;
  out[3] = ((H[3] as number) + d) | 0;
  out[4] = ((H[4] as number) + e) | 0;
  out[5] = ((H[5] as number) + f) | 0;
  out[6] = ((H[6] as number) + g) | 0;
  out[7] = ((H[7] as number) + h) | 0;
}

/**
 * SHA-256 of a message of at most 55 bytes (one padded block). Used for
 * SHA-256(challenge ‖ nonce) and in the tests against WebCrypto.
 */
export function sha256Short(message: Uint8Array): Uint8Array {
  if (message.length > 55) throw new RangeError("sha256Short takes at most 55 bytes");
  const block = new Uint8Array(64);
  block.set(message);
  block[message.length] = 0x80;
  const bits = message.length * 8;
  block[62] = (bits >>> 8) & 0xff;
  block[63] = bits & 0xff;
  const w = new Uint32Array(64);
  const view = new DataView(block.buffer);
  for (let i = 0; i < 16; i++) w[i] = view.getUint32(i * 4, false);
  const out = new Uint32Array(8);
  compress(w, out);
  const digest = new Uint8Array(32);
  const digestView = new DataView(digest.buffer);
  for (let i = 0; i < 8; i++) digestView.setUint32(i * 4, out[i] as number, false);
  return digest;
}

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

export function base64UrlDecode(text: string): Uint8Array | undefined {
  if (!/^[A-Za-z0-9_-]*$/.test(text) || text.length % 4 === 1) return undefined;
  const padded = text.replaceAll("-", "+").replaceAll("_", "/");
  const binary = atob(padded + "=".repeat((4 - (padded.length % 4)) % 4));
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

export function base64UrlEncode(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/u, "");
}

/**
 * Reads a v1 challenge as the panel sends it (`CaptchaChallenge.challenge`).
 * Another version or a wrong length is undefined: the browser then cannot
 * solve it and the check fails. The purpose byte is not read (D94).
 */
export function parseChallenge(encoded: string): PowChallenge | undefined {
  const raw = base64UrlDecode(encoded);
  if (raw === undefined || raw.length !== CHALLENGE_BYTES + MAC_BYTES) return undefined;
  const bytes = raw.slice(0, CHALLENGE_BYTES);
  for (let i = 0; i < POW_PREFIX.length; i++) {
    if (bytes[i] !== POW_PREFIX.charCodeAt(i)) return undefined;
  }
  const view = new DataView(bytes.buffer);
  const difficulty = view.getUint8(13);
  if (difficulty < 1 || difficulty > 32) return undefined;
  const expiresAt = Number(view.getBigUint64(14, false));
  return { bytes, difficulty, expiresAt };
}

export interface SolveProgress {
  /** Nonces tried so far. */
  tried: number;
}

/**
 * A resumable search: `step(batch)` tries up to `batch` nonces (counting up
 * from 0, big-endian) and returns the solving nonce, or undefined to be
 * called again. The caller decides the batch size (progress, cancellation).
 */
export function createSolver(challenge: Uint8Array, difficulty: number) {
  if (challenge.length !== CHALLENGE_BYTES) throw new RangeError("challenge must be 38 bytes");
  if (!Number.isInteger(difficulty) || difficulty < 1 || difficulty > 32) {
    throw new RangeError("difficulty must be 1 to 32");
  }
  // The padded block: challenge (38) ‖ nonce (8) ‖ 0x80 ‖ zeros ‖ length (368 bits).
  const block = new Uint8Array(64);
  block.set(challenge);
  block[CHALLENGE_BYTES + NONCE_BYTES] = 0x80;
  const bits = (CHALLENGE_BYTES + NONCE_BYTES) * 8;
  block[62] = (bits >>> 8) & 0xff;
  block[63] = bits & 0xff;
  const view = new DataView(block.buffer);
  const base = new Uint32Array(16);
  for (let i = 0; i < 16; i++) base[i] = view.getUint32(i * 4, false);
  const w = new Uint32Array(64);
  const out = new Uint32Array(8);
  // The nonce occupies bytes 38..45 of the block (the low half of word 9,
  // word 10 and the high half of word 11). A counter over 2^48 nonces is far
  // beyond any difficulty the contract allows (24 bits).
  const mask = difficulty === 32 ? 0xffffffff : ~(0xffffffff >>> difficulty);
  let counter = 0;
  const nonceBytes = (n: number): Uint8Array => {
    const nonce = new Uint8Array(NONCE_BYTES);
    const nonceView = new DataView(nonce.buffer);
    nonceView.setUint16(2, Math.floor(n / 2 ** 32) & 0xffff, false);
    nonceView.setUint32(4, n >>> 0, false);
    return nonce;
  };
  return {
    get tried(): number {
      return counter;
    },
    step(batch: number): Uint8Array | undefined {
      const end = counter + batch;
      for (; counter < end; counter++) {
        const high = Math.floor(counter / 2 ** 32);
        const low = counter >>> 0;
        // nonce = 0x0000 ‖ high (2 bytes) ‖ low (4 bytes), big-endian. Word 9
        // (challenge bytes 36..37 ‖ nonce bytes 0..1, always zero) stays as in
        // `base`; word 10 is nonce bytes 2..5, word 11 nonce bytes 6..7 ‖ 0x80 ‖ 0x00.
        w.set(base);
        w[10] = ((high & 0xffff) << 16) | (low >>> 16);
        w[11] = ((low & 0xffff) << 16) | 0x8000;
        compress(w, out);
        if (((out[0] as number) & mask) === 0) {
          const nonce = nonceBytes(counter);
          counter++;
          return nonce;
        }
      }
      return undefined;
    },
    /** For tests: the nonce of a counter value. */
    nonceAt: nonceBytes,
  };
}

/** Checks a proof as the panel does (for the mock panel and the tests). */
export function proofValid(challenge: Uint8Array, nonce: Uint8Array, difficulty: number): boolean {
  if (challenge.length !== CHALLENGE_BYTES || nonce.length !== NONCE_BYTES) return false;
  const message = new Uint8Array(CHALLENGE_BYTES + NONCE_BYTES);
  message.set(challenge);
  message.set(nonce, CHALLENGE_BYTES);
  return leadingZeroBits(sha256Short(message)) >= difficulty;
}

/**
 * The expected share of the work done after `tried` nonces: the chance that
 * a solution has been found by then (1 − e^(−tried / 2^difficulty)). It only
 * drives the progress display; the real search may end earlier or later.
 */
export function expectedProgress(tried: number, difficulty: number): number {
  return 1 - Math.exp(-tried / 2 ** difficulty);
}
