// The SMTP sink and its message parser (SPEC-0008 AC-15, TASK-0075; node
// --test, no stack). The protocol test speaks SMTP over node:net the way Go's
// net/smtp does (EHLO, MAIL, RCPT, DATA with dot-stuffing, QUIT).

import assert from "node:assert/strict";
import { connect } from "node:net";
import { after, before, describe, it } from "node:test";
import {
  decodeEncodedWords,
  decodeQuotedPrintable,
  envelopeAddress,
  linksIn,
  parseMessage,
  type SmtpSink,
  startSmtpSink,
  unstuff,
} from "./smtpsink.ts";

/** Sends `lines` one after another, each after the previous reply; returns the reply codes. */
function converse(port: number, lines: string[]): Promise<number[]> {
  return new Promise((resolve, reject) => {
    const socket = connect(port, "127.0.0.1");
    socket.setEncoding("utf8");
    const codes: number[] = [];
    let buffer = "";
    let next = 0;
    socket.on("data", (chunk: string) => {
      buffer += chunk;
      for (;;) {
        const at = buffer.indexOf("\r\n");
        if (at < 0) break;
        const line = buffer.slice(0, at);
        buffer = buffer.slice(at + 2);
        if (line[3] === "-") continue; // continuation of a multi-line reply
        codes.push(Number(line.slice(0, 3)));
        if (next < lines.length) socket.write(`${lines[next++]}\r\n`);
        else socket.end();
      }
    });
    socket.on("error", reject);
    socket.on("close", () => resolve(codes));
  });
}

const BOUNDARY = "b0undary";
const COMPOSED = [
  "From: =?utf-8?q?Halvo_E2E?= <panel@example.test>",
  "To: new@example.test",
  "Subject: =?utf-8?q?Set_up_your_Halvo_account_=E2=80=93_e2e?=",
  "MIME-Version: 1.0",
  `Content-Type: multipart/alternative; boundary="${BOUNDARY}"`,
  "",
  `--${BOUNDARY}`,
  "Content-Transfer-Encoding: quoted-printable",
  "Content-Type: text/plain; charset=utf-8",
  "",
  "Open http://127.0.0.1:1234/account-setup#token=3DabcDEF_-0123456789abcdefghijklmno=",
  "pqrstu to choose a password =E2=80=93 the link works once.",
  `--${BOUNDARY}`,
  "Content-Transfer-Encoding: quoted-printable",
  "Content-Type: text/html; charset=utf-8",
  "",
  '<a href=3D"http://127.0.0.1:1234/account-setup#token=3Dabc">Set up</a>',
  `--${BOUNDARY}--`,
  "",
].join("\r\n");

describe("SMTP sink (SPEC-0008 AC-15)", () => {
  let sink: SmtpSink;
  before(async () => {
    sink = await startSmtpSink();
  });
  after(async () => {
    await sink.close();
  });

  it("accepts a message over the net/smtp command sequence, dot-unstuffed", async () => {
    const waiting = sink.waitFor((m) => m.to.includes("new@example.test"), 5_000, "to new@");
    const codes = await converse(sink.port, [
      "EHLO panel.example.test",
      "MAIL FROM:<Panel@Example.test> BODY=8BITMIME",
      "RCPT TO:<new@example.test>",
      "DATA",
      "Subject: dots\r\n\r\n..leading dot\r\nplain\r\n.",
      "QUIT",
    ]);
    assert.deepEqual(codes, [220, 250, 250, 250, 354, 250, 221]);
    const mail = await waiting;
    assert.equal(mail.from, "panel@example.test");
    assert.deepEqual(mail.to, ["new@example.test"]);
    assert.equal(mail.raw, "Subject: dots\r\n\r\n.leading dot\r\nplain");
  });

  it("offers neither STARTTLS nor AUTH and refuses DATA before RCPT", async () => {
    const codes = await converse(sink.port, [
      "EHLO x",
      "STARTTLS",
      "AUTH PLAIN AGFiYwBkZWY=",
      "DATA",
      "MAIL FROM:<a@example.test>",
      "DATA",
      "QUIT",
    ]);
    assert.deepEqual(codes, [220, 250, 502, 502, 503, 250, 503, 221]);
    assert.ok(sink.verbs.includes("STARTTLS"));
    assert.equal(sink.connections(), 2, "one connection per conversation");
  });

  it("waitFor fails with the count when no message matches", async () => {
    await assert.rejects(
      sink.waitFor((m) => m.to.includes("nobody@example.test"), 50, "to nobody@"),
      /no mail to nobody@ within 50 ms/,
    );
  });
});

describe("mail parsing (SPEC-0008 AC-15)", () => {
  it("reads envelope addresses and unstuffs dots", () => {
    assert.equal(envelopeAddress("FROM:<A@B.test> BODY=8BITMIME"), "a@b.test");
    assert.equal(envelopeAddress("TO: <c@d.test>"), "c@d.test");
    assert.equal(envelopeAddress("FROM:a@b.test"), null);
    assert.equal(unstuff("..x"), ".x");
    assert.equal(unstuff(".x"), ".x");
  });

  it("decodes quoted-printable and encoded words as UTF-8", () => {
    assert.equal(decodeQuotedPrintable("a=3Db =E2=80=93 c=\r\nd"), "a=b – cd");
    assert.equal(decodeEncodedWords("=?utf-8?q?Hallo_Welt?= =?utf-8?b?w6Q=?="), "Hallo Weltä");
  });

  it("parses the panel's multipart/alternative message and its links", () => {
    const parsed = parseMessage(COMPOSED);
    assert.equal(parsed.subject, "Set up your Halvo account – e2e");
    assert.equal(parsed.headers.get("from"), "Halvo E2E <panel@example.test>");
    assert.match(parsed.text, /^Open http:/);
    assert.match(parsed.text, /password – the link works once\.$/);
    assert.match(parsed.html, /href="http:\/\/127\.0\.0\.1:1234\/account-setup#token=abc"/);
    assert.deepEqual(linksIn(parsed.text), [
      "http://127.0.0.1:1234/account-setup#token=abcDEF_-0123456789abcdefghijklmnopqrstu",
    ]);
  });
});
