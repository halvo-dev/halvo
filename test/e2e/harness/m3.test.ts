// Unit tests of the M3 harness helpers (node --test, no stack; TASK-0026).

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { baseURLFor, sftpTarget } from "./files.ts";
import { downloadPosts, fsCredentialLeaks, tokenRedacted } from "./har.ts";
import { REDACTED as REDACTED_TOKEN, redactText } from "./redact.ts";
import { clientArgs, parseDigest, parseEntries, sftpAddress, sftpOutcome } from "./sftp.ts";

const FP = `SHA256:${"A".repeat(43)}`;
const SERVER_A = `srv_${"a".repeat(26)}`;
const SERVER_B = `srv_${"b".repeat(26)}`;

describe("sftp client arguments", () => {
  it("brackets IPv6 literals and keeps names and IPv4 as they are (D37)", () => {
    assert.equal(sftpAddress("127.0.0.1", 2022), "127.0.0.1:2022");
    assert.equal(sftpAddress("::1", 2022), "[::1]:2022");
    assert.equal(sftpAddress("node.example.test", 22), "node.example.test:22");
    assert.throws(() => sftpAddress("::1", 0), /invalid SFTP port/);
  });

  it("passes the pinned fingerprint and never the password", () => {
    const args = clientArgs(
      { host: "127.0.0.1", port: 2022, username: `e2e-user.${SERVER_A}`, fingerprint: FP },
      "put",
      ["a.txt", "/tmp/a.txt"],
    );
    assert.deepEqual(args, [
      "-addr",
      "127.0.0.1:2022",
      "-user",
      `e2e-user.${SERVER_A}`,
      "-fingerprint",
      FP,
      "put",
      "a.txt",
      "/tmp/a.txt",
    ]);
  });

  it("refuses a fingerprint that is not SHA256:<43 base64 characters>", () => {
    const t = { host: "127.0.0.1", port: 2022, username: "u", fingerprint: "SHA256:short" };
    assert.throws(() => clientArgs(t, "ls", ["."]), /fingerprint/);
  });

  it("maps the exit codes of tools/sftpclient", () => {
    assert.equal(sftpOutcome(0), "ok");
    assert.equal(sftpOutcome(2), "auth_failed");
    assert.equal(sftpOutcome(3), "host_key_mismatch");
    assert.equal(sftpOutcome(4), "operation_failed");
    assert.equal(sftpOutcome(null), "killed");
  });
});

describe("sftp client output", () => {
  it("parses ls entries with spaces in names", () => {
    assert.deepEqual(
      parseEntries(["entry directory 4096 0755 world", "entry file 12 0644 my file.txt", "ok"]),
      [
        { type: "directory", size: 4096, mode: "0755", name: "world" },
        { type: "file", size: 12, mode: "0644", name: "my file.txt" },
      ],
    );
  });

  it("parses the digest line and fails without one", () => {
    const hex = "0".repeat(64);
    assert.deepEqual(parseDigest([`sha256 ${hex} 7`]), { sha256: hex, bytes: 7 });
    assert.throws(() => parseDigest(["ok"]), /no sha256 line/);
  });
});

describe("files helpers", () => {
  it("points a base URL at another server of the node", () => {
    const base = `http://127.0.0.1:8443/api/servers/${SERVER_A}/fs`;
    assert.equal(
      baseURLFor(base, SERVER_A, SERVER_B),
      `http://127.0.0.1:8443/api/servers/${SERVER_B}/fs`,
    );
    assert.throws(() => baseURLFor("http://x/other", SERVER_A, SERVER_B), /base_url/);
  });

  it("offers no SFTP target when the node reports none", () => {
    assert.throws(
      () =>
        sftpTarget({
          enabled: false,
          host: null,
          port: null,
          username: `e2e-user.${SERVER_A}`,
          host_key_fingerprint: null,
        }),
      /not enabled/,
    );
  });
});

describe("download form posts in a HAR (AC-47)", () => {
  const token = "eyJhbGciOiJFZERTQSJ9.payload-part.signature-part";
  const har = (text: string, params?: Array<{ name: string; value: string }>) =>
    JSON.stringify({
      log: {
        entries: [
          {
            request: {
              method: "GET",
              url: `http://127.0.0.1:1/api/servers/${SERVER_A}/fs/entries`,
            },
          },
          {
            request: {
              method: "POST",
              url: `http://127.0.0.1:1/api/servers/${SERVER_A}/fs/download`,
              postData: { mimeType: "application/x-www-form-urlencoded", text, params },
            },
          },
        ],
      },
    });

  it("finds the token field before and after redaction", () => {
    const raw = har(`token=${encodeURIComponent(token)}&path=a.txt`, [
      { name: "token", value: encodeURIComponent(token) },
      { name: "path", value: "a.txt" },
    ]);
    const before = downloadPosts(raw);
    assert.equal(before.length, 1);
    assert.deepEqual(before[0]?.tokens, [token, token]);
    assert.equal(tokenRedacted(before[0] as never), false);

    const redacted = redactText(raw, [{ label: "files-token", value: token }]);
    const after = downloadPosts(redacted);
    assert.equal(after.length, 1);
    assert.equal(tokenRedacted(after[0] as never), true);
  });

  it("does not count a post without a token field as redacted", () => {
    const [post] = downloadPosts(har("path=a.txt"));
    assert.ok(post !== undefined);
    assert.equal(tokenRedacted(post), false);
  });

  it("counts the download-session and archive form POSTs and no other File API POST", () => {
    const at = (path: string) =>
      har(`token=${REDACTED_TOKEN}`).replace(`/fs/download"`, `/fs/${path}"`);
    assert.equal(downloadPosts(at("download-sessions")).length, 1);
    assert.equal(tokenRedacted(downloadPosts(at("download-sessions"))[0] as never), true);
    // SPEC-0014 D47 (TASK-0138): the archive download is a form POST with
    // the token in its body too, so the redaction check covers it.
    assert.equal(downloadPosts(at("download-archive")).length, 1);
    assert.deepEqual(downloadPosts(at("download-sessions/abc")), []);
    assert.deepEqual(downloadPosts(at("copies")), []);
  });

  it("finds a token or a redacted secret in a File API URL or Referer (review F3)", () => {
    const doc = (url: string, referer?: string) =>
      JSON.stringify({
        log: {
          entries: [
            {
              request: {
                method: "GET",
                url,
                headers: referer === undefined ? [] : [{ name: "Referer", value: referer }],
              },
            },
          ],
        },
      });
    const fs = `http://127.0.0.1:1/api/servers/${SERVER_A}/fs`;
    assert.deepEqual(
      fsCredentialLeaks(doc(`${fs}/content?path=a.txt`, "http://127.0.0.1:2/servers/x/files")),
      [],
    );
    assert.deepEqual(fsCredentialLeaks(doc(`${fs}/content?path=a.txt&token=abc`)), [
      `URL /api/servers/${SERVER_A}/fs/content`,
    ]);
    assert.deepEqual(
      fsCredentialLeaks(
        doc(`${fs}/download-sessions/s1`, `http://127.0.0.1:2/x?q=${REDACTED_TOKEN}`),
      ),
      [`Referer of /api/servers/${SERVER_A}/fs/download-sessions/s1`],
    );
    // Only File API requests count.
    assert.deepEqual(fsCredentialLeaks(doc("http://127.0.0.1:2/api/client/x?token=abc")), []);
    assert.deepEqual(fsCredentialLeaks("not json"), []);
  });

  it("ignores documents that are not HAR", () => {
    assert.deepEqual(downloadPosts("not json"), []);
  });

  it("SPEC-0014 D34, D47: counts the session exchange and the archive download, not a session read", () => {
    const post = (path: string, method = "POST") => ({
      request: {
        method,
        url: `http://127.0.0.1:1/api/servers/${SERVER_A}/fs/${path}`,
        postData: { text: `token=${encodeURIComponent(token)}&path=a.txt` },
      },
    });
    const doc = JSON.stringify({
      log: {
        entries: [
          post("download-sessions"),
          post("download-archive"),
          post("download-sessions/dls_00000000000000000000000000", "GET"),
          post("downloads"),
        ],
      },
    });
    assert.deepEqual(
      downloadPosts(doc).map((p) => new URL(p.url).pathname.split("/fs/")[1]),
      ["download-sessions", "download-archive"],
    );
  });
});
