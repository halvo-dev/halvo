// Unit tests of the SPEC-0005 helpers (harness/network.ts, harness/coreops.ts,
// the non-privileged scan of harness/fixtures.ts; node --test, no stack;
// TASK-0046).

import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, it } from "node:test";
import { HIDDEN_VAR, lifecycleTestEgg, MOTD_VAR } from "./coreops.ts";
import { isHiddenValue, leakSites } from "./fixtures.ts";
import { listenBanner, parseProbe, probeArgv } from "./network.ts";
import { NODE_PORT_PROBE } from "./node.ts";
import { scanFiles } from "./redact.ts";
import { PORT_PROBE, type RunState } from "./run-state.ts";

describe("port probe (SPEC-0005 AC-36)", () => {
  it("runs on the host in the sudo mode, without a shell", () => {
    const node: RunState["node"] = { mode: "sudo", halvod: "/repo/bin/halvod" };
    assert.deepEqual(probeArgv(node, "udp", "127.0.0.2", 25565, 2000), [
      PORT_PROBE,
      ["-timeout", "2000ms", "--", "udp", "127.0.0.2:25565"],
    ]);
  });

  it("runs in the node container in the container mode", () => {
    const node: RunState["node"] = {
      mode: "container",
      halvod: "/opt/halvo/halvod",
      container: "halvo-e2e-node-ab12cd34",
    };
    assert.deepEqual(probeArgv(node, "tcp", "127.0.0.2", 25566, 500), [
      "docker",
      [
        "exec",
        "halvo-e2e-node-ab12cd34",
        NODE_PORT_PROBE,
        "-timeout",
        "500ms",
        "--",
        "tcp",
        "127.0.0.2:25566",
      ],
    ]);
    assert.throws(() => probeArgv({ mode: "container", halvod: "x" }, "tcp", "127.0.0.2", 1, 1));
  });

  it("parses the answer line and matches the test server's banner", () => {
    assert.equal(parseProbe("answer halvo-test-server tcp 25565\n"), listenBanner("tcp", 25565));
    assert.equal(parseProbe(""), null);
    assert.equal(parseProbe("no answer\n"), null);
  });
});

describe("lifecycle egg (SPEC-0005 AC-38)", () => {
  it("renders the write and the hidden variable into argv after a constant program", () => {
    const egg = lifecycleTestEgg("x");
    const startup = egg.startup as Array<{ argv: string[] }>;
    for (const s of startup) {
      assert.equal(s.argv[0], "/halvo-test-server");
      assert.ok(s.argv.includes(`motd={{var.${MOTD_VAR}}}`));
      assert.ok(s.argv.includes(`hidden={{var.${HIDDEN_VAR}}}`));
    }
    const vars = egg.variables as Array<{ env_name: string; user_access: string }>;
    assert.deepEqual(
      vars.map((v) => [v.env_name, v.user_access]),
      [
        [MOTD_VAR, "write"],
        [HIDDEN_VAR, "hidden"],
      ],
    );
  });
});

describe("non-privileged scan (SPEC-0005 AC-39)", () => {
  it("looks only for hidden variable values", () => {
    assert.equal(isHiddenValue({ label: "hidden-variable", value: "v" }), true);
    assert.equal(isHiddenValue({ label: "hidden-variable-core", value: "v" }), true);
    assert.equal(isHiddenValue({ label: "resources-hidden-variable#2", value: "v" }), true);
    assert.equal(isHiddenValue({ label: "session-cookie", value: "v" }), false);
  });

  it("finds a hidden value in a recording, with its label only", () => {
    const dir = mkdtempSync(join(tmpdir(), "halvo-e2e-scan-"));
    const har = join(dir, "owner.har");
    const clean = join(dir, "owner-trace-1.zip");
    const value = "s3cr3t-hidden-value-0123";
    writeFileSync(har, `{"response":{"content":{"text":"x=${value}"}}}`);
    writeFileSync(clean, "nothing here");
    const findings = scanFiles([har, clean], [{ label: "hidden-variable-core", value }], dir);
    assert.deepEqual(findings, [{ where: "owner.har", label: "hidden-variable-core" }]);
  });
});

describe("leak sites (SPEC-0005 AC-39)", () => {
  it("names the HAR entry and the trace event, never the value", () => {
    const dir = mkdtempSync(join(tmpdir(), "halvo-e2e-sites-"));
    const value = "s3cr3t-hidden-value-0123";
    const har = join(dir, "s.har");
    writeFileSync(
      har,
      JSON.stringify({
        log: {
          entries: [
            {
              request: { method: "GET", url: "http://p/api/client/servers" },
              response: { text: value },
            },
            {
              request: { method: "GET", url: "http://p/api/client/health" },
              response: { text: "ok" },
            },
          ],
        },
      }),
    );
    const secret = { label: "hidden-variable-core", value };
    assert.deepEqual(leakSites(har, secret), ["GET /api/client/servers"]);
    const trace = join(dir, "t.trace");
    writeFileSync(
      trace,
      `${JSON.stringify({ type: "before", callId: "c1", apiName: "apiRequestContext.patch", params: { url: "http://p/api/x?y=1" } })}\n${JSON.stringify({ type: "after", callId: "c1", result: value })}\n`,
    );
    const sites = leakSites(trace, secret);
    assert.deepEqual(sites, ["after apiRequestContext.patch /api/x"]);
    assert.ok(!sites.join("").includes(value));
  });
});
