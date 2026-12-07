import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { gzipSync } from "node:zlib";
import {
  archiveFiles,
  assertDownloadURL,
  BackupOperationFailure,
  type DownloadGrant,
  expectRevokedStream,
  retryBusyOperation,
} from "./backups.ts";
import { isHiddenValue } from "./fixtures.ts";

function tarFile(name: string, bytes: Buffer): Buffer {
  const header = Buffer.alloc(512);
  header.write(name);
  header.write(`${bytes.length.toString(8).padStart(11, "0")}\0`, 124);
  header.write("0", 156);
  return Buffer.concat([
    header,
    bytes,
    Buffer.alloc((512 - (bytes.length % 512)) % 512),
    Buffer.alloc(1024),
  ]);
}

describe("backup fixture archive", () => {
  it("compares the real gzip-tar bytes, including NUL and non-ASCII bytes", () => {
    const bytes = Buffer.from([0, 255, 127, 3]);
    assert.deepEqual(
      archiveFiles(gzipSync(tarFile("binary.dat", bytes))),
      new Map([["binary.dat", bytes]]),
    );
  });
  it("refuses truncated tar and unsupported records instead of hiding content", () => {
    const tar = tarFile("world.txt", Buffer.from("world\n"));
    assert.throws(() => archiveFiles(gzipSync(tar.subarray(0, 515))), /truncated/);
    tar.write("2", 156);
    assert.throws(() => archiveFiles(gzipSync(tar)), /unsupported/);
  });
  it("reads PAX metadata without treating it as a backed-up file", () => {
    // The record length includes its decimal digits and trailing newline.
    const record = Buffer.from("13 mtime=0.1\n");
    const pax = tarFile("PaxHeaders/world", record);
    const header = pax.subarray(0, 512);
    header.write(`${record.length.toString(8).padStart(11, "0")}\0`, 124);
    header.write("x", 156);
    const data = tarFile("world.txt", Buffer.from("world"));
    assert.deepEqual(
      archiveFiles(
        gzipSync(Buffer.concat([header, record, Buffer.alloc(512 - record.length), data])),
      ),
      new Map([["world.txt", Buffer.from("world")]]),
    );
  });
});

describe("download grant", () => {
  const grant: DownloadGrant = {
    download_id: `bdl_${"a".repeat(26)}`,
    state: "ready",
    url: "https://node.test/api/download",
    token: "fixture-token-abcdef",
    expires_at: "2030-01-01T00:00:00Z",
    error_type: null,
  };
  it("accepts a token-free URL and refuses credentials or query parameters", () => {
    assert.doesNotThrow(() => assertDownloadURL(grant));
    for (const url of [
      "https://user:pass@node.test/download",
      "https://node.test/download?token=x",
      `https://node.test/${grant.token}`,
    ]) {
      assert.throws(() => assertDownloadURL({ ...grant, url }), /exposes/);
    }
  });
  it("scans backup keys, passwords, gateway/S3 credentials and recovery words before redaction", () => {
    for (const label of [
      "backup-server-key",
      "backup-recovery-password",
      "backup-gateway-credential",
      "backup-s3-secret",
      "backup-recovery-words#2",
    ]) {
      assert.equal(isHiddenValue({ label, value: "fixture-value" }), true);
    }
    assert.equal(isHiddenValue({ label: "backup-download-token", value: "allowed-grant" }), false);
  });
});

describe("download revocation deadline", () => {
  it("requires a live stream and observes its close after revocation", async () => {
    let end: ReadableStreamDefaultController<Uint8Array> | undefined;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        end = controller;
        controller.enqueue(new Uint8Array([1]));
      },
    });
    await expectRevokedStream(
      new Response(stream),
      async () => {
        end?.close();
      },
      100,
    );
  });
  it("rejects natural completion of the full archive", async () => {
    await assert.rejects(
      expectRevokedStream(new Response(new Uint8Array(100)), async () => {}, 100),
    );
  });
  it("fails if revocation never ends the stream, and cancels its reader", async () => {
    let canceled = false;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new Uint8Array([1]));
      },
      cancel() {
        canceled = true;
      },
    });
    await assert.rejects(
      expectRevokedStream(new Response(stream), async () => {}, 100, 10),
      /deadline/,
    );
    assert.equal(canceled, true);
  });
  it("does not accept a client-side timeout as server revocation", async () => {
    let end: ReadableStreamDefaultController<Uint8Array> | undefined;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        end = controller;
        controller.enqueue(new Uint8Array([1]));
      },
    });
    await assert.rejects(
      expectRevokedStream(
        new Response(stream),
        async () => {
          end?.error(new DOMException("client deadline", "TimeoutError"));
        },
        100,
      ),
      /client deadline/,
    );
  });
});

describe("D113 bounded operation admission retry", () => {
  const busy = "urn:halvo:problem:backup_repository_busy";
  it("starts one new operation after the documented terminal busy refusal", async () => {
    const attempts: number[] = [];
    const result = await retryBusyOperation(async (attempt) => {
      attempts.push(attempt);
      if (attempt === 0) throw new BackupOperationFailure("backup", busy);
      return "new receipt";
    });
    assert.equal(result, "new receipt");
    assert.deepEqual(attempts, [0, 1]);
  });
  it("never retries an ordinary backup failure or a repeated busy refusal", async () => {
    for (const type of ["urn:halvo:problem:backup_failed", busy]) {
      let calls = 0;
      await assert.rejects(
        retryBusyOperation(async () => {
          calls++;
          throw new BackupOperationFailure("restore", type);
        }),
        BackupOperationFailure,
      );
      assert.equal(calls, type === busy ? 2 : 1);
    }
    let calls = 0;
    await assert.rejects(
      retryBusyOperation(async () => {
        calls++;
        throw new Error("unrelated failure");
      }),
      /unrelated failure/,
    );
    assert.equal(calls, 1);
  });
});
