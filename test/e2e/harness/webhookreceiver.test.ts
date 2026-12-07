// The webhook receiver and the D59 signature check (SPEC-0008 AC-15,
// TASK-0075; node --test, no stack). The vector is the one of
// internal/panel/webhooks rules_test.go TestSign (key "k" × 32, timestamp
// 1764000000, body {"event":"server:backup.complete"}), with the HMAC
// computed by Go's crypto/hmac, so receiver and sender agree byte for byte.

import assert from "node:assert/strict";
import { after, before, describe, it } from "node:test";
import {
  header,
  parseSignature,
  secretKey,
  sign,
  startWebhookReceiver,
  statusFor,
  verifySignature,
  type WebhookReceiver,
} from "./webhookreceiver.ts";

/** webhooks.DisplaySecret of 32 × "k" (rules_test.go). */
const SECRET = "a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s";
const TS = "1764000000";
const BODY = Buffer.from('{"event":"server:backup.complete"}');
/** Go: hex(HMAC-SHA256("k" × 32, "1764000000." + body)). */
const GO_HEX = "8086eeafcd9663a5bf40d70572a299170b7bc4ec1c285d2f7c8693b331cb6981";

const delivery = (signature: string, timestamp = TS, body = BODY) => ({
  headers: { "x-halvo-timestamp": timestamp, "x-halvo-signature": signature },
  body,
});

describe("webhook signature (SPEC-0008 D25, D46 (6), D59)", () => {
  it("signs like the panel: raw 32 secret bytes, timestamp + '.' + body", () => {
    assert.equal(secretKey(SECRET).toString(), "k".repeat(32));
    assert.equal(sign(SECRET, TS, BODY), GO_HEX);
  });

  it("accepts the panel's header and reports its kid", () => {
    assert.deepEqual(verifySignature(delivery(`v1=${GO_HEX}; kid=3`), SECRET, 1764000010), {
      ok: true,
      kid: 3,
      timestamp: 1764000000,
    });
  });

  it("refuses a changed body, another key, a stale timestamp and malformed headers", () => {
    const now = 1764000000;
    const other = Buffer.alloc(32, 7).toString("base64url");
    assert.deepEqual(
      verifySignature(delivery(`v1=${GO_HEX}; kid=3`, TS, Buffer.from("{}")), SECRET, now),
      { ok: false, reason: "mismatch" },
    );
    assert.deepEqual(verifySignature(delivery(`v1=${GO_HEX}; kid=3`), other, now), {
      ok: false,
      reason: "mismatch",
    });
    assert.deepEqual(verifySignature(delivery(`v1=${GO_HEX}; kid=3`), SECRET, now + 301), {
      ok: false,
      reason: "stale",
    });
    for (const bad of [
      `v1=${GO_HEX}`,
      `v1=${GO_HEX.toUpperCase()}; kid=3`,
      `v1=${GO_HEX}; kid=0`,
    ]) {
      assert.deepEqual(verifySignature(delivery(bad), SECRET, now), {
        ok: false,
        reason: "signature format",
      });
    }
    assert.deepEqual(verifySignature(delivery(`v1=${GO_HEX}; kid=3`, "17e8"), SECRET, now), {
      ok: false,
      reason: "timestamp",
    });
    assert.equal(parseSignature(undefined), null);
    assert.throws(() => secretKey(`${SECRET}=`), /unpadded base64url/);
  });
});

describe("webhook receiver (SPEC-0008 AC-15)", () => {
  let receiver: WebhookReceiver;
  before(async () => {
    receiver = await startWebhookReceiver();
  });
  after(async () => {
    await receiver.close();
  });

  it("records the exact body and headers, 204 for /ok and final 400 for /fail (D67)", async () => {
    assert.equal(statusFor("/fail/x"), 400);
    assert.equal(statusFor("/ok/x"), 204);
    const ok = await fetch(receiver.url("/ok/a?q=1"), {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Halvo-Event": "halvo:webhook.test" },
      body: BODY,
    });
    assert.equal(ok.status, 204);
    const failed = await fetch(receiver.url("/fail/b"), { method: "POST", body: "x" });
    assert.equal(failed.status, 400);
    const got = await receiver.waitFor((r) => r.path === "/ok/a", 1_000, "on /ok/a");
    assert.equal(got.method, "POST");
    assert.deepEqual(got.body, BODY);
    assert.equal(header(got, "x-halvo-event"), "halvo:webhook.test");
    assert.equal(header(got, "Content-Type"), "application/json");
    assert.deepEqual(
      receiver.requests.map((r) => [r.path, r.status]),
      [
        ["/ok/a", 204],
        ["/fail/b", 400],
      ],
    );
    await assert.rejects(
      receiver.waitFor((r) => r.path === "/none", 30, "on /none"),
      /2 received/,
    );
  });
});
