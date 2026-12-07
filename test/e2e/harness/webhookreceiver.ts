// The webhook receiver of the SPEC-0008 webhook flows (AC-15, TASK-0075).
//
// A plain HTTP endpoint on loopback built on node:http only (no new package),
// reached by a **global** webhook with `webhooks.allow_private_network`
// (D22: http only with that admin setting, never for server webhooks). It
// records every request (method, path, headers, the exact body bytes) in
// memory and answers by path: `/fail…` with 400 (a final failure, D23/D67),
// anything else with 204. Request bodies are catalog-only payloads; they are
// kept in memory for the D39 scan and never written to an artifact. The log
// records method, path and status only.
//
// verifySignature() implements the receiver side of the D59 wire contract:
// `X-Halvo-Timestamp` is Unix seconds of the attempt, the signed string is
// `timestamp + "." + body bytes`, HMAC-SHA256 keyed with the raw 32 secret
// bytes (the secret is shown once as unpadded base64url, 43 characters),
// `X-Halvo-Signature: v1=<64 lowercase hex>; kid=<secret version>`.

import { createHmac, timingSafeEqual } from "node:crypto";
import { appendFileSync, mkdirSync } from "node:fs";
import { createServer, type IncomingHttpHeaders } from "node:http";
import { join } from "node:path";
import { LOGS_DIR } from "./run-state.ts";

export interface ReceivedRequest {
  method: string;
  path: string;
  headers: IncomingHttpHeaders;
  body: Buffer;
  status: number;
  at: number;
}

const MAX_BODY = 1024 * 1024;

export interface WebhookReceiver {
  port: number;
  /** `http://127.0.0.1:<port><path>` for a webhook endpoint. */
  url(path: string): string;
  requests: ReceivedRequest[];
  /** Resolves with the first request (already received or arriving later) that `match` accepts. */
  waitFor(
    match: (r: ReceivedRequest) => boolean,
    timeoutMs: number,
    what: string,
  ): Promise<ReceivedRequest>;
  close(): Promise<void>;
}

/** 400 for paths below /fail (D67: 5xx retry, non-429 4xx stay final), else 204. */
export const statusFor = (path: string) => (path.startsWith("/fail") ? 400 : 204);

/** Starts the receiver on a free loopback port; `logName` under artifacts/logs, or no log. */
export function startWebhookReceiver(logName?: string): Promise<WebhookReceiver> {
  if (logName !== undefined) mkdirSync(LOGS_DIR, { recursive: true });
  const log = (line: string) => {
    if (logName === undefined) return;
    appendFileSync(join(LOGS_DIR, logName), `${new Date().toISOString()} ${line}\n`, {
      mode: 0o600,
    });
  };
  const requests: ReceivedRequest[] = [];
  const waiters = new Set<(r: ReceivedRequest) => void>();
  const server = createServer((req, res) => {
    const chunks: Buffer[] = [];
    let size = 0;
    req.on("data", (chunk: Buffer) => {
      size += chunk.length;
      if (size > MAX_BODY) {
        res.writeHead(413).end();
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      const path = (req.url ?? "/").split("?")[0] as string;
      const status = statusFor(path);
      const got: ReceivedRequest = {
        method: req.method ?? "",
        path,
        headers: req.headers,
        body: Buffer.concat(chunks),
        status,
        at: Date.now(),
      };
      requests.push(got);
      log(`${got.method} ${path} -> ${status}`);
      res.writeHead(status).end();
      for (const w of [...waiters]) w(got);
    });
  });
  server.keepAliveTimeout = 1_000;
  return new Promise((resolve, reject) => {
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      if (address === null || typeof address !== "object") {
        reject(new Error("the webhook receiver has no port"));
        return;
      }
      const port = address.port;
      resolve({
        port,
        url: (path) => `http://127.0.0.1:${port}${path}`,
        requests,
        waitFor(match, timeoutMs, what) {
          const found = requests.find(match);
          if (found !== undefined) return Promise.resolve(found);
          return new Promise((res, rej) => {
            const timer = setTimeout(() => {
              waiters.delete(on);
              rej(
                new Error(
                  `no webhook request ${what} within ${timeoutMs} ms (${requests.length} received)`,
                ),
              );
            }, timeoutMs);
            const on = (r: ReceivedRequest) => {
              if (!match(r)) return;
              clearTimeout(timer);
              waiters.delete(on);
              res(r);
            };
            waiters.add(on);
          });
        },
        close() {
          server.closeAllConnections();
          return new Promise((res) => server.close(() => res()));
        },
      });
    });
  });
}

/** One header value of a received request (Node lowercases names). */
export function header(r: Pick<ReceivedRequest, "headers">, name: string): string | undefined {
  const v = r.headers[name.toLowerCase()];
  return Array.isArray(v) ? v.join(", ") : v;
}

export interface Signature {
  hex: string;
  kid: number;
}

/** Parses `v1=<64 lowercase hex>; kid=<version>` (D46 (6), D59); null if malformed. */
export function parseSignature(value: string | undefined): Signature | null {
  const m = /^v1=([0-9a-f]{64}); kid=([1-9]\d*)$/.exec(value ?? "");
  return m === null ? null : { hex: m[1] as string, kid: Number(m[2]) };
}

/** The 32 raw key bytes of a displayed secret (unpadded base64url, 43 characters). */
export function secretKey(secret: string): Buffer {
  if (!/^[A-Za-z0-9_-]{43}$/.test(secret)) {
    throw new Error("a webhook secret is 43 characters of unpadded base64url (D59)");
  }
  const key = Buffer.from(secret, "base64url");
  if (key.length !== 32) throw new Error("a webhook secret decodes to 32 bytes (D59)");
  return key;
}

/** HMAC-SHA256(key, timestamp + "." + body) as lowercase hex (D59). */
export function sign(secret: string, timestamp: string, body: Buffer): string {
  return createHmac("sha256", secretKey(secret))
    .update(Buffer.concat([Buffer.from(`${timestamp}.`, "utf8"), body]))
    .digest("hex");
}

export type Verdict = { ok: true; kid: number; timestamp: number } | { ok: false; reason: string };

/**
 * Verifies a received delivery against `secret` (the receiver's side of
 * D59): a decimal Unix-seconds timestamp within `toleranceSeconds` of
 * `nowSeconds`, a well-formed `v1=…; kid=…` signature and a constant-time
 * match of the HMAC over the exact body bytes.
 */
export function verifySignature(
  r: Pick<ReceivedRequest, "headers" | "body">,
  secret: string,
  nowSeconds: number,
  toleranceSeconds = 300,
): Verdict {
  const ts = header(r, "X-Halvo-Timestamp");
  if (ts === undefined || !/^\d{1,12}$/.test(ts)) return { ok: false, reason: "timestamp" };
  const timestamp = Number(ts);
  if (Math.abs(nowSeconds - timestamp) > toleranceSeconds) return { ok: false, reason: "stale" };
  const sig = parseSignature(header(r, "X-Halvo-Signature"));
  if (sig === null) return { ok: false, reason: "signature format" };
  const want = Buffer.from(sign(secret, ts, r.body), "hex");
  const got = Buffer.from(sig.hex, "hex");
  if (want.length !== got.length || !timingSafeEqual(want, got)) {
    return { ok: false, reason: "mismatch" };
  }
  return { ok: true, kid: sig.kid, timestamp };
}
