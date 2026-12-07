// TASK-0208 AC-03, AC-04, AC-06: demo isolation without starting a stack.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer } from "node:net";
import { join } from "node:path";
import { describe, it } from "node:test";
import { assertOwned, NODE, PANEL, PROJECT, REPO, RUN } from "../../../deploy/demo/demo.ts";
import { minecraftStatus } from "../../../deploy/demo/minecraft.ts";

describe("local demo isolation", () => {
  it("requires both the Compose project and the explicit demo label", () => {
    const labels = { "com.docker.compose.project": PROJECT, "halvo.demo": PROJECT };
    assert.doesNotThrow(() => assertOwned(labels));
    const invalid: Array<Record<string, string> | null> = [
      null,
      {},
      { "com.docker.compose.project": PROJECT },
      { ...labels, "halvo.demo": "another-demo" },
      { ...labels, "com.docker.compose.project": "halvo-e2e-abcd" },
    ];
    for (const bad of invalid) {
      assert.throws(() => assertOwned(bad), /ownership labels/);
    }
  });
  it("keeps identity, runtime state and public URLs separate from E2E", () => {
    assert.match(PROJECT, /^halvo-demo-[a-f0-9]{10}$/);
    assert.equal(RUN, join(REPO, "bin/demo/run"));
    assert.equal(PANEL, "https://127.0.0.1:28480");
    assert.equal(NODE, "https://127.0.0.1:28443");
  });
  it("publishes only loopback and gives dind its own socket, disk and namespace", () => {
    const compose = readFileSync(join(REPO, "deploy/demo/compose.yaml"), "utf8");
    const ports = [...compose.matchAll(/- "([^"]+:\d+(?:\/\w+)?)"/g)].map((m) => m[1]);
    assert.equal(ports.length, 5);
    assert.ok(ports.every((port) => port.startsWith("127.0.0.1:")));
    assert.match(compose, /tmpfs: !reset \[\]/);
    assert.match(compose, /postgres:\/var\/lib\/postgresql/);
    assert.match(compose, /docker:\/var\/lib\/docker/);
    assert.doesNotMatch(
      compose,
      /network_mode: host|pid: host|cgroup: host|\/var\/run\/docker.sock:/,
    );
  });
  it("shares pure harness helpers without acquiring the E2E host lock", () => {
    const script = readFileSync(join(REPO, "deploy/demo/demo.ts"), "utf8");
    assert.match(script, /harness\/node\.ts/);
    assert.match(script, /harness\/wait\.ts/);
    assert.doesNotMatch(script, /acquireHostLock|halvo-e2e-docker\.lock|pkill/);
    assert.match(script, /HALVO_DEMO_BUILD_RUNNER/);
  });
});

describe("demo game port probe", () => {
  async function probe(reply?: Buffer) {
    const server = createServer((socket) => {
      socket.once("data", () => {
        if (reply) socket.end(reply);
        else socket.destroy();
      });
    });
    await new Promise<void>((accept) => server.listen(0, "127.0.0.1", accept));
    const address = server.address();
    assert.ok(address && typeof address !== "string");
    try {
      return await minecraftStatus(address.port);
    } finally {
      await new Promise<void>((accept, reject) =>
        server.close((err) => (err ? reject(err) : accept())),
      );
    }
  }
  it("does not mistake a listening TCP proxy for a running Minecraft server", async () => {
    assert.equal(await probe(), false);
    assert.equal(await probe(Buffer.from("HTTP/1.1 200 OK\r\n\r\n")), false);
  });
  it("requires a framed Minecraft status response", async () => {
    const status = Buffer.from(
      JSON.stringify({ version: { name: "Paper 1.21.4" }, players: { max: 20 } }),
    );
    assert.ok(status.length < 125);
    assert.equal(
      await probe(Buffer.concat([Buffer.from([status.length + 2, 0, status.length]), status])),
      true,
    );
  });
});
