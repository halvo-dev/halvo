import assert from "node:assert/strict";
import { createServer } from "node:net";
import { it } from "node:test";
import { freePort } from "./free-port.ts";

it("hands out distinct ports below every ephemeral range", async () => {
  const ports: number[] = [];
  for (let i = 0; i < 50; i++) {
    ports.push(await freePort());
  }
  assert.equal(new Set(ports).size, ports.length);
  assert.ok(ports.every((port) => port >= 10_000 && port < 20_000));
});

it("skips a port that is in use and one it handed out before", async () => {
  const busy = await freePort();
  const free = await freePort();
  const next = await freePort();
  const server = createServer();
  await new Promise<void>((accept) => server.listen(busy, "127.0.0.1", accept));
  try {
    // free was handed out already; fresh is neither used nor handed out.
    let fresh = next;
    while ([busy, free, next].includes(fresh)) {
      fresh = 10_000 + ((fresh + 1) % 10_000);
    }
    const candidates = [busy, free, fresh];
    assert.equal(await freePort(() => candidates.shift() ?? fresh), fresh);
    assert.equal(candidates.length, 0);
  } finally {
    await new Promise((done) => server.close(done));
  }
});

it("gives up when no candidate is free", async () => {
  const taken = await freePort();
  await assert.rejects(
    freePort(() => taken),
    /no free port/,
  );
});
