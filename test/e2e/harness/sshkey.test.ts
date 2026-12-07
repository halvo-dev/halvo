// Unit tests of the harness SSH keys (harness/sshkey.ts; node --test, no stack).

import assert from "node:assert/strict";
import { createPrivateKey, createPublicKey, sign, verify } from "node:crypto";
import { describe, it } from "node:test";
import { FINGERPRINT } from "./sftp.ts";
import { ed25519Blob, generateEd25519, sshFingerprint } from "./sshkey.ts";

describe("Ed25519 SSH keys (SPEC-0009 D21, D22)", () => {
  it("encodes the RFC 8709 blob and the OpenSSH fingerprint (ssh-keygen -lf vector)", () => {
    const raw = Buffer.from(Array.from({ length: 32 }, (_, i) => i + 1));
    const blob = ed25519Blob(raw);
    assert.equal(
      blob.toString("base64"),
      "AAAAC3NzaC1lZDI1NTE5AAAAIAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8g",
    );
    assert.equal(sshFingerprint(blob), "SHA256:mKqU+0K8OhKmA8bBQi9Rz0Q5l7/g160hIP+rJYSTNj4");
    assert.throws(() => ed25519Blob(Buffer.alloc(31)), /32 bytes/);
  });

  it("generates a matching pair: line, PKCS #8 PEM and fingerprint", () => {
    const key = generateEd25519("e2e@halvo");
    const [type, b64, comment] = key.publicLine.split(" ");
    assert.equal(type, "ssh-ed25519");
    assert.equal(comment, "e2e@halvo");
    assert.match(key.fingerprint, FINGERPRINT);
    assert.equal(sshFingerprint(Buffer.from(b64 as string, "base64")), key.fingerprint);
    assert.match(key.privatePem, /^-----BEGIN PRIVATE KEY-----\n/);
    // The PEM signs what the line's key verifies.
    const priv = createPrivateKey(key.privatePem);
    const pub = createPublicKey(priv);
    const sig = sign(null, Buffer.from("halvo"), priv);
    assert.ok(verify(null, Buffer.from("halvo"), pub, sig));
    const raw = Buffer.from(pub.export({ format: "jwk" }).x as string, "base64url");
    assert.equal(ed25519Blob(raw).toString("base64"), b64);
  });

  it("refuses comments that would break the authorized_keys line", () => {
    assert.throws(() => generateEd25519("two words"), /comment/);
    assert.throws(() => generateEd25519(""), /comment/);
  });
});
