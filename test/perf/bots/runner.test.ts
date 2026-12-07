import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer } from "node:net";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("disconnects are recorded once and never replaced; SIGTERM closes the runner", {
  timeout: 60000,
}, async (t) => {
  let attempts = 0;
  const server = createServer((socket) => {
    attempts++;
    socket.destroy();
  });
  // Cleanup runs whether the test passes, fails, times out or is aborted.
  t.after(() => {
    server.close();
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening", { signal: t.signal });
  const address = server.address();
  assert(address !== null && typeof address === "object");
  const child = spawn(
    process.execPath,
    [
      fileURLToPath(new URL("./runner.ts", import.meta.url)),
      "127.0.0.1",
      String(address.port),
      "3",
      "3600",
      fileURLToPath(new URL("./route.json", import.meta.url)),
    ],
    { stdio: ["ignore", "pipe", "pipe"] },
  );
  t.after(() => {
    if (child.exitCode === null && child.signalCode === null)
      child.kill("SIGKILL");
  });
  const closed = once(child, "close");
  closed.catch(() => {});
  const disconnected = new Set<string>();
  await new Promise<void>((resolve, reject) => {
    let buffer = "";
    let done = false;
    const finish = (error?: Error) => {
      if (done) return;
      done = true;
      t.signal.removeEventListener("abort", aborted);
      if (error) reject(error);
      else resolve();
    };
    const aborted = () =>
      finish(new Error("test aborted before three disconnects"));
    if (t.signal.aborted) return aborted();
    t.signal.addEventListener("abort", aborted, { once: true });
    child.once("error", (error) => finish(error));
    child.once("close", (code, signal) =>
      finish(
        new Error(`runner exited (${code ?? signal}) before three disconnects`),
      ),
    );
    child.stdout.on("data", (data: Buffer) => {
      buffer += data.toString();
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const line of lines) {
        try {
          const record = JSON.parse(line) as { kind: string; bot: string };
          if (record.kind !== "disconnected") continue;
          assert(!disconnected.has(record.bot), `${record.bot} reported twice`);
          disconnected.add(record.bot);
          if (disconnected.size === 3) finish();
        } catch (error) {
          finish(error instanceof Error ? error : new Error(String(error)));
        }
      }
    });
  });
  child.kill("SIGTERM");
  const [code] = await closed;
  assert.equal(code, 0);
  assert.equal(attempts, 3);
  assert.deepEqual([...disconnected].sort(), ["hb000", "hb001", "hb002"]);
});

test("SIGTERM cancels planned joins without making replacement connections", {
  timeout: 60000,
}, async (t) => {
  let attempts = 0;
  let firstConnection: (() => void) | undefined;
  const first = new Promise<void>((resolve) => {
    firstConnection = resolve;
  });
  const server = createServer((socket) => {
    attempts++;
    socket.destroy();
    firstConnection?.();
  });
  t.after(() => {
    server.close();
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening", { signal: t.signal });
  const address = server.address();
  assert(address !== null && typeof address === "object");
  const child = spawn(
    process.execPath,
    [
      fileURLToPath(new URL("./runner.ts", import.meta.url)),
      "127.0.0.1",
      String(address.port),
      "3",
      "3600",
      fileURLToPath(new URL("./route.json", import.meta.url)),
      "30000",
    ],
    { stdio: "ignore" },
  );
  t.after(() => {
    if (child.exitCode === null && child.signalCode === null)
      child.kill("SIGKILL");
  });
  const closed = once(child, "close", { signal: t.signal });
  await Promise.race([
    first,
    closed.then(() => {
      throw new Error("runner exited before its first connection");
    }),
  ]);
  child.kill("SIGTERM");
  const [code] = await closed;
  assert.equal(code, 0);
  assert.equal(attempts, 1);
});
