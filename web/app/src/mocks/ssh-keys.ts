// SPEC-0009 D21 (TASK-0153): the mock panel's stand-in for the SSH key parser
// of TASK-0151. It reads one authorized_keys line closely enough to drive
// every state of the UI (unknown type, options, broken base64, type mismatch,
// RSA bounds, duplicates by SHA-256 fingerprint); it does not verify curve
// points and is no replacement for the panel's x/crypto/ssh parser.
import type { Schemas } from "@/lib/api";

type SshKeyType = Schemas["SshKeyType"];

const TYPES: readonly SshKeyType[] = [
  "ssh-ed25519",
  "ecdsa-sha2-nistp256",
  "ecdsa-sha2-nistp384",
  "ecdsa-sha2-nistp521",
  "ssh-rsa",
  "sk-ssh-ed25519@openssh.com",
  "sk-ecdsa-sha2-nistp256@openssh.com",
];

/** Public keys made with ssh-keygen for the fixtures (no private keys exist in the repo). */
export const MOCK_SSH_KEYS = {
  ed25519:
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOfExWB8yhyblTobQtVmDW5ZVtGKurdS38bKBKcDO85z admin@laptop",
  ed25519Fingerprint: "SHA256:8UoZqZLZDDSvLjMFEzXLPJ4zC/3POX81hQvAhwz9BOU",
  ed25519Second:
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBgqvOaOEoDY4XIWk/M3tdBgIjwgajv2/3UU+9pBteJk build@ci",
  ed25519SecondFingerprint: "SHA256:4NvO+qfIx/G4Z7l9DJ+rg8AB8c0Axk1DNWMrsXdzki4",
  ecdsa:
    "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBFatgxeMMVWKksSakXGZJdoL/tyKJCyu+rrzCd7joTAklEfFPcE/t9mnNHav4Gow498WZN7BTXqK2RRevowPNik=",
  ecdsaFingerprint: "SHA256:x1IsvHwtQYJqVtQ8BdikRheouUGuyGKK0STy1nPWfds",
  /** 1024 bits: below the D21 minimum of 2048. */
  rsa1024:
    "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQCkoXunDFN4yx8wPxdpOY+bPD6z36yH37a8RpVt+/Fp2p9Soil7ASUIVIFgqId1Y6EwhQepxFPI8R0xlwZWrZOPhjAW69T/iWZw/1fCkA6Lx/LuJ6TvwyrPSYwGjR9XpHXY7pCWvvNUIi6eqhhgsJLWHDhHu/FQNUGF5KRD647CRQ== old@box",
} as const;

export type ParsedSshKey =
  | { ok: true; type: SshKeyType; blob: Uint8Array }
  | { ok: false; detail: string };

/** Reads the SSH wire string (uint32 length + bytes) at `offset`. */
function readString(blob: Uint8Array, offset: number): { value: Uint8Array; next: number } | null {
  if (offset + 4 > blob.length) return null;
  const view = new DataView(blob.buffer, blob.byteOffset + offset, 4);
  const length = view.getUint32(0);
  const start = offset + 4;
  if (start + length > blob.length) return null;
  return { value: blob.subarray(start, start + length), next: start + length };
}

function rsaBits(blob: Uint8Array, afterType: number): number | null {
  const exponent = readString(blob, afterType);
  if (exponent === null) return null;
  const modulus = readString(blob, exponent.next);
  if (modulus === null) return null;
  let bytes = modulus.value;
  while (bytes.length > 0 && bytes[0] === 0) bytes = bytes.subarray(1);
  const first = bytes[0];
  if (first === undefined) return 0;
  return (bytes.length - 1) * 8 + (32 - Math.clz32(first));
}

export function parseMockSshKey(line: string): ParsedSshKey {
  const trimmed = line.trim();
  if (/[\r\n]/.test(trimmed)) return { ok: false, detail: "ssh: more than one key line" };
  const [type = "", data = ""] = trimmed.split(/\s+/);
  if (!(TYPES as readonly string[]).includes(type)) {
    return /[=,"]/.test(type)
      ? { ok: false, detail: "ssh: key options are not allowed" }
      : { ok: false, detail: `ssh: unsupported key type "${type.slice(0, 64)}"` };
  }
  let blob: Uint8Array;
  try {
    blob = Uint8Array.from(atob(data), (char) => char.charCodeAt(0));
  } catch {
    return { ok: false, detail: "ssh: illegal base64 data" };
  }
  const encoded = readString(blob, 0);
  if (encoded === null || new TextDecoder().decode(encoded.value) !== type) {
    return { ok: false, detail: "ssh: key type does not match the encoded key" };
  }
  if (type === "ssh-rsa") {
    const bits = rsaBits(blob, encoded.next);
    if (bits === null) return { ok: false, detail: "ssh: short read" };
    if (bits < 2048 || bits > 16_384) {
      return { ok: false, detail: `ssh: RSA key has ${bits} bits, 2048 to 16384 are accepted` };
    }
  }
  return { ok: true, type: type as SshKeyType, blob };
}

/** `SHA256:<base64 without padding>`, as ssh-keygen -l prints it. */
export async function sshFingerprint(blob: Uint8Array): Promise<string> {
  const copy = new Uint8Array(blob);
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", copy));
  return `SHA256:${btoa(String.fromCharCode(...digest)).replace(/=+$/, "")}`;
}
