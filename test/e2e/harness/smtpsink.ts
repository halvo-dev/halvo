// The test SMTP sink of the SPEC-0008 mail flows (AC-15, TASK-0075).
//
// A plaintext ESMTP receiver on loopback built on node:net only (no new
// package; test/e2e/package.json is forbidden). The panel reaches it with
// `mail.encryption = none` and `mail.allow_private_network = true`. It
// accepts every message (EHLO/HELO, MAIL, RCPT, DATA, RSET, NOOP, QUIT),
// offers neither STARTTLS nor AUTH and keeps the messages in memory only:
// they carry one-time links, so they are never written to an artifact. The
// log file records the envelope (sender and recipients) and the reply codes,
// never a header or a body line.
//
// parseMessage() reads what the panel composes (internal/panel/mail
// templates.go Compose): RFC 5322 headers with RFC 2047 encoded words and a
// multipart/alternative body with quoted-printable text and HTML parts.

import { appendFileSync, mkdirSync } from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { join } from "node:path";
import { LOGS_DIR } from "./run-state.ts";

/** One accepted message: the SMTP envelope and the raw DATA, dot-unstuffed. */
export interface ReceivedMail {
  from: string;
  to: string[];
  raw: string;
  at: number;
}

/** Bounds of one connection (a test fixture still refuses unbounded input). */
const MAX_LINE = 8 * 1024;
const MAX_MESSAGE = 1024 * 1024;

export interface SmtpSink {
  port: number;
  /** Every accepted message, in arrival order. */
  messages: ReceivedMail[];
  /** Every command verb the sink saw (e.g. "EHLO", "MAIL"), in order. */
  verbs: string[];
  /** Accepted TCP connections so far (D33: a refused dial never connects). */
  connections(): number;
  /** Resolves with the first message (already received or arriving later) that `match` accepts. */
  waitFor(
    match: (m: ReceivedMail) => boolean,
    timeoutMs: number,
    what: string,
  ): Promise<ReceivedMail>;
  close(): Promise<void>;
}

/** The envelope address in `MAIL FROM:<a> …` or `RCPT TO:<b> …`, lowercased. */
export function envelopeAddress(arg: string): string | null {
  const m = /^(?:FROM|TO):\s*<([^<>\s]*)>/i.exec(arg);
  return m === null ? null : (m[1] as string).toLowerCase();
}

/** Reverses SMTP dot-stuffing (RFC 5321 § 4.5.2) of one DATA line. */
export const unstuff = (line: string) => (line.startsWith("..") ? line.slice(1) : line);

/** Starts the sink on a free loopback port; `logName` under artifacts/logs, or no log. */
export function startSmtpSink(logName?: string): Promise<SmtpSink> {
  if (logName !== undefined) mkdirSync(LOGS_DIR, { recursive: true });
  const log = (line: string) => {
    if (logName === undefined) return;
    appendFileSync(join(LOGS_DIR, logName), `${new Date().toISOString()} ${line}\n`, {
      mode: 0o600,
    });
  };
  const messages: ReceivedMail[] = [];
  const verbs: string[] = [];
  const waiters = new Set<(m: ReceivedMail) => void>();
  const sockets = new Set<Socket>();
  let connections = 0;

  const server: Server = createServer((socket) => {
    connections++;
    log("connection");
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
    socket.on("error", () => undefined);
    socket.setEncoding("utf8");
    const reply = (code: number, text: string | string[]) => {
      const lines = Array.isArray(text) ? text : [text];
      socket.write(
        lines.map((l, i) => `${code}${i === lines.length - 1 ? " " : "-"}${l}\r\n`).join(""),
      );
      log(`reply ${code}`);
    };
    let buffer = "";
    let from: string | null = null;
    let to: string[] = [];
    let data: string[] | null = null;
    let dataBytes = 0;
    const reset = () => {
      from = null;
      to = [];
      data = null;
      dataBytes = 0;
    };
    const onLine = (line: string) => {
      if (data !== null) {
        if (line === ".") {
          const mail: ReceivedMail = {
            from: from ?? "",
            to,
            raw: data.join("\r\n"),
            at: Date.now(),
          };
          messages.push(mail);
          log(`accepted from=${mail.from} to=${mail.to.join(",")} bytes=${dataBytes}`);
          for (const w of [...waiters]) w(mail);
          reset();
          reply(250, "2.0.0 queued");
          return;
        }
        dataBytes += line.length + 2;
        if (dataBytes > MAX_MESSAGE) {
          reset();
          reply(552, "5.3.4 message too big");
          socket.end();
          return;
        }
        data.push(unstuff(line));
        return;
      }
      const space = line.indexOf(" ");
      const verb = (space < 0 ? line : line.slice(0, space)).toUpperCase();
      const arg = space < 0 ? "" : line.slice(space + 1);
      verbs.push(verb);
      log(`command ${verb}`);
      switch (verb) {
        case "EHLO":
          reset();
          reply(250, ["halvo-e2e-sink", "8BITMIME", "SMTPUTF8"]);
          return;
        case "HELO":
          reset();
          reply(250, "halvo-e2e-sink");
          return;
        case "MAIL": {
          const address = envelopeAddress(arg);
          if (address === null) return reply(501, "5.5.4 syntax: MAIL FROM:<address>");
          reset();
          from = address;
          log(`mail from=${address}`);
          return reply(250, "2.1.0 ok");
        }
        case "RCPT": {
          const address = envelopeAddress(arg);
          if (from === null) return reply(503, "5.5.1 MAIL first");
          if (address === null || address === "")
            return reply(501, "5.5.4 syntax: RCPT TO:<address>");
          to.push(address);
          log(`rcpt to=${address}`);
          return reply(250, "2.1.5 ok");
        }
        case "DATA":
          if (from === null || to.length === 0) return reply(503, "5.5.1 RCPT first");
          data = [];
          return reply(354, "end data with <CR><LF>.<CR><LF>");
        case "RSET":
          reset();
          return reply(250, "2.0.0 ok");
        case "NOOP":
          return reply(250, "2.0.0 ok");
        case "QUIT":
          reply(221, "2.0.0 bye");
          socket.end();
          return;
        default:
          // STARTTLS and AUTH are not offered (mail.encryption = none).
          return reply(502, "5.5.2 command not implemented");
      }
    };
    socket.on("data", (chunk: string) => {
      buffer += chunk;
      for (;;) {
        const at = buffer.indexOf("\r\n");
        if (at < 0) break;
        const line = buffer.slice(0, at);
        buffer = buffer.slice(at + 2);
        onLine(line);
      }
      if (buffer.length > MAX_LINE) {
        reply(500, "5.5.6 line too long");
        socket.destroy();
      }
    });
    reply(220, "halvo-e2e-sink ESMTP");
  });

  return new Promise((resolve, reject) => {
    server.on("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      if (address === null || typeof address !== "object") {
        reject(new Error("the SMTP sink has no port"));
        return;
      }
      resolve({
        port: address.port,
        messages,
        verbs,
        connections: () => connections,
        waitFor(match, timeoutMs, what) {
          const found = messages.find(match);
          if (found !== undefined) return Promise.resolve(found);
          return new Promise((res, rej) => {
            const timer = setTimeout(() => {
              waiters.delete(onMail);
              rej(
                new Error(`no mail ${what} within ${timeoutMs} ms (${messages.length} received)`),
              );
            }, timeoutMs);
            const onMail = (m: ReceivedMail) => {
              if (!match(m)) return;
              clearTimeout(timer);
              waiters.delete(onMail);
              res(m);
            };
            waiters.add(onMail);
          });
        },
        close() {
          for (const s of sockets) s.destroy();
          return new Promise((res) => server.close(() => res()));
        },
      });
    });
  });
}

// --- message parsing -------------------------------------------------------

export interface ParsedMail {
  /** Header names lowercased, unfolded values, encoded words decoded. */
  headers: Map<string, string>;
  subject: string;
  /** The decoded text/plain part. */
  text: string;
  /** The decoded text/html part. */
  html: string;
}

/** Decodes quoted-printable (RFC 2045 § 6.7) to UTF-8. */
export function decodeQuotedPrintable(body: string): string {
  const joined = body.replace(/=\r?\n/g, "");
  const bytes: number[] = [];
  for (let i = 0; i < joined.length; i++) {
    const c = joined[i] as string;
    const hex = joined.slice(i + 1, i + 3);
    if (c === "=" && /^[0-9A-Fa-f]{2}$/.test(hex)) {
      bytes.push(Number.parseInt(hex, 16));
      i += 2;
      continue;
    }
    bytes.push(...Buffer.from(c, "utf8"));
  }
  return Buffer.from(bytes).toString("utf8");
}

/** Decodes RFC 2047 encoded words (`=?utf-8?q?…?=`, `=?utf-8?b?…?=`) in a header value. */
export function decodeEncodedWords(value: string): string {
  return value
    .replace(/\?=\s+=\?/g, "?==?")
    .replace(
      /=\?([^?]+)\?([bBqQ])\?([^?]*)\?=/g,
      (_, _charset: string, enc: string, text: string) =>
        enc.toUpperCase() === "B"
          ? Buffer.from(text, "base64").toString("utf8")
          : decodeQuotedPrintable(text.replace(/_/g, " ")),
    );
}

function splitHead(raw: string): { head: Map<string, string>; body: string } {
  const at = raw.search(/\r?\n\r?\n/);
  const headText = at < 0 ? raw : raw.slice(0, at);
  const body = at < 0 ? "" : raw.slice(at).replace(/^\r?\n\r?\n/, "");
  const head = new Map<string, string>();
  let last: string | undefined;
  for (const line of headText.split(/\r?\n/)) {
    if (/^[ \t]/.test(line) && last !== undefined) {
      head.set(last, `${head.get(last) ?? ""} ${line.trim()}`);
      continue;
    }
    const colon = line.indexOf(":");
    if (colon <= 0) continue;
    last = line.slice(0, colon).trim().toLowerCase();
    head.set(last, line.slice(colon + 1).trim());
  }
  return { head, body };
}

function decodePart(head: Map<string, string>, body: string): string {
  const cte = (head.get("content-transfer-encoding") ?? "7bit").toLowerCase();
  if (cte === "quoted-printable") return decodeQuotedPrintable(body);
  if (cte === "base64") return Buffer.from(body.replace(/\s+/g, ""), "base64").toString("utf8");
  return body;
}

/** Parses one message of the panel (multipart/alternative or a single part). */
export function parseMessage(raw: string): ParsedMail {
  const { head, body } = splitHead(raw);
  const headers = new Map([...head].map(([k, v]) => [k, decodeEncodedWords(v)]));
  const type = head.get("content-type") ?? "text/plain";
  let text = "";
  let html = "";
  const boundary = /boundary="?([^";]+)"?/i.exec(type)?.[1];
  if (/^multipart\//i.test(type) && boundary !== undefined) {
    for (const chunk of body.split(`--${boundary}`).slice(1)) {
      if (chunk.startsWith("--")) break;
      const part = splitHead(chunk.replace(/^\r?\n/, ""));
      const partType = (part.head.get("content-type") ?? "text/plain").toLowerCase();
      const decoded = decodePart(part.head, part.body.replace(/\r?\n$/, ""));
      if (partType.startsWith("text/plain")) text = decoded;
      else if (partType.startsWith("text/html")) html = decoded;
    }
  } else if (/^text\/html/i.test(type)) {
    html = decodePart(head, body);
  } else {
    text = decodePart(head, body);
  }
  return { headers, subject: headers.get("subject") ?? "", text, html };
}

/** Every http(s) URL in a text, in order. */
export function linksIn(text: string): string[] {
  return [...text.matchAll(/https?:\/\/[^\s<>"')]+/g)].map((m) => m[0]);
}
