// Unit tests of the redaction harness (node --test, no browser or stack).

import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, describe, it } from "node:test";
import { deflateRawSync } from "node:zlib";
import {
  countMarkers,
  REDACTED,
  redactFile,
  redactText,
  redactTree,
  type Secret,
  scanTree,
} from "./redact.ts";
import { readZip, writeZip } from "./zip.ts";

const token: Secret = {
  label: "console-token",
  value: "eyJhbGciOiJFZERTQSJ9.payload.signature-xyz",
};
const password: Secret = { label: "admin-password", value: "pa ss/w+rd=&strange" };
const secrets = [token, password];

const root = mkdtempSync(join(tmpdir(), "halvo-redact-test-"));
after(() => rmSync(root, { recursive: true, force: true }));

describe("redactText", () => {
  it("replaces raw, URL-encoded, JSON-escaped and base64 forms", () => {
    const text = [
      `Cookie: a=${token.value}`,
      `body=${encodeURIComponent(password.value)}`,
      JSON.stringify({ password: password.value }),
      Buffer.from(token.value).toString("base64"),
    ].join("\n");
    const out = redactText(text, secrets);
    assert.ok(!out.includes(token.value));
    assert.ok(!out.includes(encodeURIComponent(password.value)));
    assert.ok(!out.includes(password.value));
    assert.ok(!out.includes(Buffer.from(token.value).toString("base64")));
    assert.equal(out.split(REDACTED).length - 1, 4);
  });

  it("replaces a longer secret that contains a shorter one as a whole", () => {
    const command: Secret = {
      label: "enrollment-command",
      value: `halvod enroll --token ${token.value}`,
    };
    const out = redactText(`run: ${command.value}`, [token, command]);
    assert.equal(out, `run: ${REDACTED}`);
  });

  it("leaves text without secrets unchanged", () => {
    assert.equal(redactText("nothing to see", secrets), "nothing to see");
  });
});

describe("zip", () => {
  it("round-trips entries", () => {
    const entries = [
      { name: "trace.trace", data: Buffer.from("a".repeat(10_000)) },
      { name: "resources/ü.json", data: Buffer.from("{}") },
      { name: "empty", data: Buffer.alloc(0) },
    ];
    const back = readZip(writeZip(entries));
    assert.deepEqual(
      back.map((e) => [e.name, e.data.toString()]),
      entries.map((e) => [e.name, e.data.toString()]),
    );
  });

  it("rejects a corrupt entry instead of passing it through", () => {
    const zip = writeZip([{ name: "x", data: Buffer.from("hello hello hello") }]);
    const corrupt = Buffer.from(zip);
    // Flip a byte inside the compressed data (after the 30-byte header and the 1-byte name).
    corrupt[31] = (corrupt[31] ?? 0) ^ 0xff;
    assert.throws(() => readZip(corrupt));
  });

  it("rejects unsupported compression methods", () => {
    const zip = writeZip([{ name: "x", data: deflateRawSync(Buffer.from("y")) }]);
    const patched = Buffer.from(zip);
    const central = patched.indexOf(Buffer.from([0x50, 0x4b, 0x01, 0x02]));
    patched.writeUInt16LE(12, central + 10); // bzip2
    assert.throws(() => readZip(patched), /method 12/);
  });
});

describe("redactFile, redactTree and scanTree", () => {
  it("redacts plain files and every entry of a trace archive, then scans clean", () => {
    const dir = join(root, "tree");
    mkdirSync(join(dir, "nested"), { recursive: true });
    writeFileSync(
      join(dir, "network.har"),
      JSON.stringify({ headers: [{ name: "Cookie", value: token.value }] }),
    );
    writeFileSync(
      join(dir, "nested", "admin-trace-1.zip"),
      writeZip([
        {
          name: "trace.trace",
          data: Buffer.from(`{"type":"action","value":${JSON.stringify(password.value)}}`),
        },
        { name: "trace.network", data: Buffer.from(`Authorization ${token.value}`) },
        { name: "resources/clean", data: Buffer.from("no secret") },
      ]),
    );
    assert.deepEqual(
      scanTree(dir, secrets)
        .map((f) => `${f.label}@${f.where}`)
        .sort(),
      [
        "admin-password@nested/admin-trace-1.zip!trace.trace",
        "console-token@nested/admin-trace-1.zip!trace.network",
        "console-token@network.har",
      ],
    );

    assert.equal(redactTree(dir, secrets), 3);
    assert.deepEqual(scanTree(dir, secrets), []);
    assert.equal(countMarkers(dir), 3);
    // The archive is still readable after the rewrite.
    const entries = readZip(readFileSync(join(dir, "nested", "admin-trace-1.zip")));
    assert.equal(entries.find((e) => e.name === "resources/clean")?.data.toString(), "no secret");
  });

  it("is idempotent and does not rewrite clean files", () => {
    const file = join(root, "clean.txt");
    writeFileSync(file, "clean");
    assert.equal(redactFile(file, secrets), 0);
    assert.equal(redactFile(file, secrets), 0);
  });

  it("reports labels, never values", () => {
    const dir = join(root, "labels");
    mkdirSync(dir);
    writeFileSync(join(dir, "log"), token.value);
    const findings = scanTree(dir, secrets);
    assert.equal(findings.length, 1);
    assert.ok(!JSON.stringify(findings).includes(token.value));
  });
});

describe("anchored short secrets (SPEC-0002 D41, AC-43)", () => {
  const one: Secret = { label: "hidden-one", value: "~", anchor: "HALVO_E2E_HIDDEN_ONE" };

  it("finds a one-byte value next to its variable name in JSON, HAR, DOM and log forms", () => {
    const forms = [
      JSON.stringify({ env_name: "HALVO_E2E_HIDDEN_ONE", name: "One", value: "~" }),
      // A HAR embeds the body as a JSON string: quotes become \".
      JSON.stringify(JSON.stringify({ env_name: "HALVO_E2E_HIDDEN_ONE", value: "~" })),
      `<dt>HALVO_E2E_HIDDEN_ONE</dt><dd>~</dd>`,
      `<input name="HALVO_E2E_HIDDEN_ONE" value="~">`,
      `variables: HALVO_E2E_HIDDEN_ONE\none=~\n`,
    ];
    for (const text of forms) {
      const out = redactText(text, [one]);
      assert.ok(out.includes(REDACTED), `not redacted: ${text}`);
      assert.equal(redactText(out, [one]), out, "redaction is idempotent");
    }
  });

  it("ignores the byte without its anchor, outside the window or inside other words", () => {
    const far = `HALVO_E2E_HIDDEN_ONE${"x".repeat(3000)}"~"`;
    const cases = [
      `a "~" without the name`,
      far,
      `HALVO_E2E_HIDDEN_ONE path ~/x a~b css a ~ b`,
      `HALVO_E2E_HIDDEN_ONE one=[redacted]`,
    ];
    for (const text of cases) {
      assert.equal(redactText(text, [one]), text, `changed: ${text}`);
    }
  });

  it("is reported by the scanner with its label only", () => {
    const dir = join(root, "anchored");
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "install.log"), "HALVO_E2E_HIDDEN_ONE\none=~\n");
    writeFileSync(join(dir, "clean.log"), "HALVO_E2E_HIDDEN_ONE\none=[redacted]\n");
    assert.deepEqual(scanTree(dir, [one]), [{ where: "install.log", label: "hidden-one" }]);
  });

  it("is redacted inside trace archives", () => {
    const path = join(root, "anchored-trace.zip");
    const body = JSON.stringify({ variables: [{ env_name: "HALVO_E2E_HIDDEN_ONE", value: "~" }] });
    writeFileSync(path, writeZip([{ name: "resources/body.json", data: Buffer.from(body) }]));
    assert.equal(redactFile(path, [one]), 1);
    const [entry] = readZip(readFileSync(path));
    assert.ok(entry !== undefined && !entry.data.toString().includes('"~"'));
  });
});
