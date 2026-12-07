// Ed25519 SSH keys for the SPEC-0009 SFTP key login (D21, D22, TASK-0089).
//
// node:crypto creates the key pair; the public half becomes one
// authorized_keys line (`ssh-ed25519 <base64 wire blob> <comment>`) for
// POST /api/client/account/ssh-keys, the private half (PKCS #8 PEM) goes
// only to tools/sftpclient's stdin (-auth publickey). The fingerprint is
// computed as OpenSSH and the panel do (`SHA256:` + unpadded base64 of the
// SHA-256 of the wire blob), so the harness can match the panel's answer.

import { createHash, generateKeyPairSync } from "node:crypto";

export interface Ed25519Key {
  /** One authorized_keys line: type, base64 blob, comment. */
  publicLine: string;
  /** PKCS #8 PEM of the private key: a secret, register it before use. */
  privatePem: string;
  /** `SHA256:<43 base64 characters>`. */
  fingerprint: string;
}

/** SSH wire string: uint32 length, then the bytes (RFC 4251 § 5). */
function sshString(b: Buffer): Buffer {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(b.length);
  return Buffer.concat([len, b]);
}

/** The RFC 8709 public key blob of a raw 32-byte Ed25519 key. */
export function ed25519Blob(raw: Buffer): Buffer {
  if (raw.length !== 32) {
    throw new Error("an Ed25519 public key has 32 bytes");
  }
  return Buffer.concat([sshString(Buffer.from("ssh-ed25519")), sshString(raw)]);
}

export const sshFingerprint = (blob: Buffer): string =>
  `SHA256:${createHash("sha256").update(blob).digest("base64").replace(/=+$/, "")}`;

export function generateEd25519(comment: string): Ed25519Key {
  if (!/^[A-Za-z0-9@._-]{1,64}$/.test(comment)) {
    throw new Error("an SSH key comment of 1 to 64 plain characters");
  }
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  const jwk = publicKey.export({ format: "jwk" });
  if (typeof jwk.x !== "string") {
    throw new Error("node:crypto exported no Ed25519 public key");
  }
  const blob = ed25519Blob(Buffer.from(jwk.x, "base64url"));
  return {
    publicLine: `ssh-ed25519 ${blob.toString("base64")} ${comment}`,
    privatePem: privateKey.export({ format: "pem", type: "pkcs8" }).toString(),
    fingerprint: sshFingerprint(blob),
  };
}
