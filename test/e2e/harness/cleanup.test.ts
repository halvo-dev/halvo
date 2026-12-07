// Unit tests of the server sweep of the deterministic suite (TASK-0264,
// harness/cleanup.ts; node --test, no stack).

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import {
  type ListedServer,
  leftoverProblem,
  MAX_LEFTOVER_SERVERS,
  sweepsServers,
  toDelete,
} from "./cleanup.ts";
import { REPO_ROOT, type RunState } from "./run-state.ts";

const server = (name: string, runtime_state = "offline"): ListedServer => ({
  id: `srv_${name}`,
  name,
  runtime_state,
});

describe("toDelete (TASK-0264 AC-01)", () => {
  it("deletes every server whose name the project does not hand on", () => {
    const servers = [
      server("e2e-core-network", "running"),
      server("e2e-res-update"),
      server("x"),
    ];
    assert.deepEqual(
      toDelete(servers, ["e2e-core-network"]).map((s) => s.name),
      ["e2e-res-update", "x"],
    );
    assert.deepEqual(toDelete(servers, []).length, 3);
  });
});

describe("leftoverProblem (TASK-0264 AC-01)", () => {
  it("accepts up to MAX_LEFTOVER_SERVERS servers and names them beyond that", () => {
    const two = [server("a"), server("b", "running")];
    assert.equal(MAX_LEFTOVER_SERVERS, 2);
    assert.equal(leftoverProblem([]), null);
    assert.equal(leftoverProblem(two), null);
    const problem = leftoverProblem([...two, server("c")]);
    assert.match(
      problem ?? "",
      /3 servers remain on the node after the project, at most 2 allowed/,
    );
    assert.match(problem ?? "", /a \(offline\), b \(running\), c \(offline\)/);
  });
});

describe("sweepsServers (TASK-0264 AC-01)", () => {
  const base = { suite: "deterministic" } as RunState;
  it("sweeps only the deterministic chain that `e2e` and `e2e-tiers` run", () => {
    assert.equal(sweepsServers(base), true);
    assert.equal(sweepsServers({ ...base, suite: "online" }), false);
    for (const focused of [
      "backupsEnabled",
      "backupsOnly",
      "schedDb",
      "activity",
      "auth",
      "adminSuite",
      "transfers",
      "network",
      "parity",
    ] as const) {
      assert.equal(sweepsServers({ ...base, [focused]: true }), false, focused);
    }
  });
});

describe("sweep wiring (TASK-0264 AC-01)", () => {
  const e2e = join(REPO_ROOT, "test/e2e");
  it("runs the sweep in the teardown of an automatic worker fixture", () => {
    const fixtures = readFileSync(join(e2e, "harness/fixtures.ts"), "utf8");
    assert.match(fixtures, /keepServers: \[\[\], \{ scope: "worker", option: true \}\]/);
    assert.match(fixtures, /\{ scope: "worker", auto: true, timeout: 10 \* 60_000 \}/);
    assert.ok(fixtures.indexOf("await use();") < fixtures.indexOf("sweepServers("));
  });

  it("keeps only servers a spec names, and the network flow's server until its restart", () => {
    const specs = readdirSync(join(e2e, "specs")).filter((f) => f.endsWith(".spec.ts"));
    const source = (f: string) => readFileSync(join(e2e, "specs", f), "utf8");
    const all = specs.map(source).join("\n");
    const kept = new Map<string, string[]>();
    for (const f of specs) {
      const use = /test\.use\(\{ keepServers: \[([^\]]*)\] \}\)/.exec(source(f));
      if (use === undefined || use === null) continue;
      const names = (use[1] ?? "").split(",").map((n) => n.trim());
      kept.set(
        f,
        names.map((n) => {
          // A constant of the same file (core-lifecycle's names).
          const constant = new RegExp(`const ${n} = "([^"]+)";`).exec(source(f));
          return constant?.[1] ?? n.replace(/^"|"$/g, "");
        }),
      );
    }
    for (const [f, names] of kept) {
      for (const name of names) {
        assert.ok(all.includes(`"${name}"`), `${f} keeps ${name}, which no spec names`);
      }
    }
    const network = [...kept]
      .filter(([, names]) => names.includes("e2e-core-network"))
      .map(([f]) => f);
    assert.deepEqual(network.sort(), [
      "core-lifecycle.spec.ts",
      "core-network.spec.ts",
      "core-pages.spec.ts",
      "core-subusers.spec.ts",
      "features-flow.spec.ts",
    ]);
    assert.ok(!kept.has("core-network-restart.spec.ts"), "the restart project deletes it");
    for (const [f, names] of kept) {
      // core-lifecycle's own server is kept only within its project.
      const handedOn = names.filter((n) => !n.startsWith("e2e-core-lifecycle"));
      assert.ok(handedOn.length <= MAX_LEFTOVER_SERVERS, f);
    }
  });
});
