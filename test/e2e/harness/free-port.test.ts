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
  const handedOut = await freePort();
  const server = createServer();
  // The kernel picks this port, so freePort never handed it out itself.
  await new Promise<void>((accept) => server.listen(0, "127.0.0.1", accept));
  try {
    const address = server.address();
    assert.ok(address !== null && typeof address === "object");
    const busy = address.port;
    // Afterwards one port after the other: any single one may be in use or
    // handed out by an earlier test.
    const candidates = [busy, handedOut];
    let last = handedOut;
    const port = await freePort(() => {
      const first = candidates.shift();
      if (first !== undefined) {
        return first;
      }
      last = last === 19_999 ? 10_000 : last + 1;
      return last;
    });
    assert.equal(candidates.length, 0);
    assert.equal(port, last);
    assert.ok(port !== busy && port !== handedOut);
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

it("never hands out a port that fetch refuses to open", async () => {
  // The range against the blocked ports of this runtime: a refused port fails
  // before any connection, so nothing has to listen.
  const refused = async (port: number): Promise<boolean> => {
    const error: unknown = await fetch(`http://127.0.0.1:${port}`).then(
      () => undefined,
      (reason: unknown) => reason,
    );
    return (
      error instanceof Error && error.cause instanceof Error && error.cause.message === "bad port"
    );
  };
  assert.ok(await refused(10_080));

  const candidates = [10_080];
  let last = 15_000;
  const port = await freePort(() => candidates.shift() ?? ++last);
  assert.equal(candidates.length, 0);
  assert.equal(port, last);
  assert.ok(!(await refused(port)));
});
