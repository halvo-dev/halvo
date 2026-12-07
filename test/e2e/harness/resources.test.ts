// Unit tests of the SPEC-0004 resource helpers and the pending marker
// (harness/resources.ts, harness/pending.ts; node --test, no stack).

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { pendingReason, RUN_PENDING_ENV, runPending, WAITS_FOR } from "./pending.ts";
import {
  DAEMON_REPORT_MS,
  dedicatableCores,
  HIDDEN_LONG_VAR,
  HIDDEN_ONE_VAR,
  heapFlags,
  JVM_JAVA_MAJOR,
  jvmTestEgg,
  ONE_BYTE_CHOICES,
  PAGE_REFRESH_MS,
  PAGE_WAIT_MS,
  parseArgvLine,
  REPORT_WAIT_MS,
} from "./resources.ts";
import { REPO_ROOT } from "./run-state.ts";

describe("jvmTestEgg (SPEC-0004 AC-41)", () => {
  const egg = jvmTestEgg("Halvo JVM test server (unit)");
  const startup = egg.startup as Array<{ argv: string[] }>;
  const images = egg.images as Array<{ ref: string; java_major?: number }>;

  it("is a halvo.egg/v1 egg with runtime jvm on the test server image", () => {
    assert.equal(egg.format, "halvo.egg/v1");
    assert.equal(egg.name, "Halvo JVM test server (unit)");
    assert.equal(egg.runtime, "jvm");
    assert.deepEqual(
      images.map((i) => [i.ref, i.java_major]),
      [["halvo/test-server:m1", JVM_JAVA_MAJOR]],
    );
  });

  it("splices {{JVM_OPTS}} as one whole element at index 1, after the program only (D20)", () => {
    for (const { argv } of startup) {
      assert.equal(argv[0], "/halvo-test-server");
      assert.equal(argv[1], "{{JVM_OPTS}}");
      assert.equal(argv.filter((a) => a.includes("JVM_OPTS")).length, 1);
    }
  });

  it("places both hidden variables in argv with their name as the anchor (S-13)", () => {
    const argv = startup[0]?.argv ?? [];
    assert.ok(argv.includes(`${HIDDEN_LONG_VAR}={{var.${HIDDEN_LONG_VAR}}}`));
    assert.ok(argv.includes(`${HIDDEN_ONE_VAR}={{var.${HIDDEN_ONE_VAR}}}`));
    const vars = egg.variables as Array<{ env_name: string; user_access: string }>;
    assert.deepEqual(
      vars.map((v) => [v.env_name, v.user_access]),
      [
        [HIDDEN_LONG_VAR, "hidden"],
        [HIDDEN_ONE_VAR, "hidden"],
      ],
    );
  });

  it("contains none of the one-byte secret characters, so the anchored scan stays exact", () => {
    const text = JSON.stringify(egg, null, 2);
    for (const c of ONE_BYTE_CHOICES) {
      assert.ok(!text.includes(c), `the egg JSON contains ${JSON.stringify(c)}`);
    }
  });

  it("sets no planner-owned flag outside the splice (D59, D85)", () => {
    const text = JSON.stringify(egg.startup);
    assert.doesNotMatch(text, /-Xm[sx]|MaxHeapSize|InitialHeapSize|MaxRAM|ActiveProcessorCount/);
  });
});

describe("dedicatableCores (SPEC-0004 AC-36)", () => {
  const core = (index: number, server_id: string | null = null) => ({
    index,
    logical_cpus: [2 * index, 2 * index + 1],
    server_id,
  });
  const settings = (reserved_shared_cores: number) => ({
    disk_overallocation_percent: 0,
    memory_overallocation_percent: 0,
    reserved_shared_cores,
    memory_reserve_mib: 0,
  });

  it("is zero without a topology and on a one-core host (the 2-vCPU CI runner, TASK-0234)", () => {
    assert.equal(dedicatableCores({ id: "n", cpu_cores: null }), 0);
    assert.equal(dedicatableCores({ id: "n", cpu_cores: [core(0)], settings: settings(1) }), 0);
  });

  it("counts free cores beyond the shared reserve", () => {
    const cores = [core(0), core(1, "srv_a"), core(2), core(3)];
    assert.equal(dedicatableCores({ id: "n", cpu_cores: cores, settings: settings(1) }), 2);
    assert.equal(dedicatableCores({ id: "n", cpu_cores: cores, settings: settings(3) }), 0);
    assert.equal(dedicatableCores({ id: "n", cpu_cores: cores }), 2);
  });
});

describe("heapFlags and parseArgvLine", () => {
  it("emits equal initial and maximum heap", () => {
    assert.deepEqual(heapFlags(256), ["-Xms256M", "-Xmx256M"]);
  });

  it("parses the test server's argv line", () => {
    assert.deepEqual(parseArgvLine('argv: ["/halvo-test-server","-Xms256M"]'), [
      "/halvo-test-server",
      "-Xms256M",
    ]);
    assert.deepEqual(parseArgvLine('[12:00] argv: ["a b"]\n'), ["a b"]);
  });

  it("rejects anything that is not a string array", () => {
    assert.equal(parseArgvLine("echo: argv"), null);
    assert.equal(parseArgvLine("argv: [1,2]"), null);
    assert.throws(() => parseArgvLine("argv: [oops]"));
  });
});

describe("pending (SPEC-0004 D71, SPEC-0005 D38, SPEC-0010 D54)", () => {
  it("no owner is awaited: every SPEC-0010 owner has merged (TASK-0096)", () => {
    assert.deepEqual(Object.keys(WAITS_FOR), []);
  });

  it("needs at least one task", () => {
    assert.throws(() => pendingReason([], "nothing"));
  });

  it("no spec skips and no step is pending", () => {
    const dir = fileURLToPath(new URL("../specs/", import.meta.url));
    const found: string[] = [];
    const pendingIn = new Set<string>();
    for (const name of readdirSync(dir).filter((f) => f.endsWith(".spec.ts"))) {
      const text = readFileSync(join(dir, name), "utf8");
      for (const marker of ["test.fixme(", "test.skip(", ".fixme(", ".skip("]) {
        if (text.includes(marker)) {
          found.push(`${name}: ${marker}`);
        }
      }
      if (text.includes("pendingUntil(")) pendingIn.add(name);
    }
    assert.deepEqual(found, []);
    assert.deepEqual([...pendingIn].sort(), []);
  });

  it("runs pending steps only with HALVO_E2E_RUN_PENDING=1", () => {
    assert.equal(runPending({}), false);
    assert.equal(runPending({ [RUN_PENDING_ENV]: "true" }), false);
    assert.equal(runPending({ [RUN_PENDING_ENV]: "1" }), true);
  });
});

describe("resource report pacing (SPEC-0004 § 12)", () => {
  const read = (...p: string[]) => readFileSync(join(REPO_ROOT, ...p), "utf8");

  it("matches the daemon's report interval and the page's refetch", () => {
    assert.match(
      read("internal", "daemon", "link", "client.go"),
      new RegExp(`ReportInterval = ${DAEMON_REPORT_MS / 1000} \\* time\\.Second`),
    );
    assert.match(
      read("web", "app", "src", "features", "servers", "server-queries.ts"),
      new RegExp(
        `RESOURCE_REFRESH_MS = ${PAGE_REFRESH_MS.toLocaleString("en-US").replace(",", "_")};`,
      ),
    );
  });

  it("waits longer than the worst unphased case, not one interval", () => {
    // A state can arise just after a report: the next one is up to one
    // interval away, its delivery and the panel write add to it.
    assert.ok(REPORT_WAIT_MS > 2 * DAEMON_REPORT_MS);
    assert.ok(PAGE_WAIT_MS > PAGE_REFRESH_MS);
  });
});
