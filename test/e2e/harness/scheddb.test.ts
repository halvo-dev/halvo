// SPEC-0007 (TASK-0066): the schedule and database harness and its CI wiring
// (node --test, no stack): pure argv builders keep secrets out of argv, the
// fixture images stay the D57 pins of the halvo_dbhost suites, the injected
// clock cannot start a slot early, and CI and the task runner run the suites.

import assert from "node:assert/strict";
import { assertFuzzTarget, assertTaggedSuite, taskCommands } from "./ci-test-plan.ts";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { assertStrictAttackRunner } from "./attack-wiring.ts";
import { REPO_ROOT } from "./run-state.ts";
import {
  ACCESS_DENIED,
  answerAfter,
  CANNOT_CONNECT,
  clientError,
  DIAL_ANSWER,
  lagFor,
  MARIADB_IMAGE,
  MARIADB_PLATFORM,
  MAX_LAG_SECONDS,
  mariadbClientArgv,
  mariadbContainer,
  mariadbRunArgv,
  optionFile,
  parseRouteSource,
  SCHED_DB_ENV,
  SCHEDULE_CLOCK_SOCKET,
  schedDbFromEnv,
} from "./scheddb.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const section = (source: string, name: string) => {
  const lines = source.split("\n");
  const start = lines.indexOf(`  ${name}:`);
  assert.ok(start >= 0, `${name} is defined`);
  const end = lines.findIndex((line, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(line));
  return lines.slice(start, end < 0 ? undefined : end).join("\n");
};

describe("schedule clock (AC-16: injected time)", () => {
  it("holds the clock 119–178 s back, one second past a minute boundary", () => {
    for (let now = 1_800_000_000; now < 1_800_000_000 + 120; now++) {
      const lag = lagFor(now);
      assert.ok(lag >= 119 && lag <= MAX_LAG_SECONDS, `lag ${lag}`);
      const injected = now - lag;
      assert.equal(injected % 60, 1, "one second past a boundary");
      // A `*` minute schedule saved now: next_run_at = the next boundary.
      const next = injected - 1 + 60;
      assert.ok(next <= now - 60, "next_run_at at least a minute in the real past");
      assert.ok(next - injected >= 59, "the held clock needs 59 s to reach it");
    }
  });
  it("uses the socket name of the schedpanel composition", () => {
    const main = read("test/e2e/tools/schedpanel/main.go");
    assert.ok(main.includes(`const SocketName = "${SCHEDULE_CLOCK_SOCKET}"`));
    // The composition replaces only the schedule service's clock.
    assert.equal((main.match(/\.Clock = /g) ?? []).length, 1);
    assert.match(main, /a\.Schedules\.Clock = scheduleClock/);
  });
  it("is selected only by its env variable", () => {
    assert.equal(schedDbFromEnv({ [SCHED_DB_ENV]: "1" }), true);
    assert.equal(schedDbFromEnv({}), false);
    assert.equal(schedDbFromEnv({ [SCHED_DB_ENV]: "true" }), false);
  });
});

describe("MariaDB fixture (AC-17, D57)", () => {
  it("is exactly the digest-pinned MariaDB of the halvo_dbhost suites and docs/licenses.md", () => {
    const go = read("internal/panel/databases/engines_test.go");
    assert.ok(go.includes(`mariaCurrent = "${MARIADB_IMAGE}"`));
    assert.match(go, /ImagePlatform: "linux\/amd64"/);
    assert.equal(MARIADB_PLATFORM, "linux/amd64");
    const digest = /@(sha256:[0-9a-f]{64})$/.exec(MARIADB_IMAGE)?.[1];
    assert.ok(digest !== undefined);
    assert.ok(read("docs/licenses.md").includes(`\`${digest}\``));
  });
  it("keeps the root password out of argv and runs on the node's host network", () => {
    const argv = mariadbRunArgv("halvo-e2e-abc-mariadb", 23_306, "halvo-e2e-abc");
    assert.deepEqual(argv.slice(argv.indexOf("--network"), argv.indexOf("--network") + 2), [
      "--network",
      "host",
    ]);
    assert.ok(argv.includes("MARIADB_ROOT_PASSWORD"), "the value comes from the CLI's environment");
    assert.ok(!argv.some((a) => a.startsWith("MARIADB_ROOT_PASSWORD=")));
    assert.ok(argv.includes(MARIADB_IMAGE));
    assert.ok(argv.includes("--port=23306"));
    assert.equal(argv[0], "create");
    assert.ok(argv.includes("--ssl-key=/etc/halvo-e2e-tls/key.pem"));
    assert.ok(argv.includes("halvo.e2e.run=halvo-e2e-abc"));
    assert.throws(() => mariadbRunArgv("x", 80, "y"));
    assert.equal(mariadbContainer({ composeProject: "halvo-e2e-abc" }), "halvo-e2e-abc-mariadb");
  });
  it("gives the client its password only as an option file on stdin", () => {
    const argv = mariadbClientArgv(
      { container: "0123abcd" },
      { host: "172.29.0.1", port: 23_306, user: "uabcdefgh_0123456789", schema: "sabcdefgh_e2e" },
      "SELECT 1",
      "halvo-e2e-abc",
    );
    // A client a killed harness leaves behind carries the run label (F9).
    assert.deepEqual(argv.slice(argv.indexOf("--label"), argv.indexOf("--label") + 2), [
      "--label",
      "halvo.e2e.run=halvo-e2e-abc",
    ]);
    assert.equal(argv[argv.indexOf(MARIADB_IMAGE) + 1], "--defaults-extra-file=/dev/stdin");
    assert.ok(argv.includes("container:0123abcd"));
    assert.ok(!argv.some((a) => /password/i.test(a)));
    assert.deepEqual(argv.slice(-2), ["--", "sabcdefgh_e2e"]);
    const bridge = mariadbClientArgv(
      { network: "halvo" },
      { host: "10.0.0.2", port: 23_306, user: "root" },
      "SELECT 1",
      "halvo-e2e-abc",
    );
    assert.deepEqual(bridge.slice(bridge.indexOf("--network"), bridge.indexOf("--network") + 2), [
      "--network",
      "halvo",
    ]);
    assert.equal(optionFile("Abc123Def456"), "[client]\npassword=Abc123Def456\n");
    for (const bad of ["short", "with\nnewline", "quote'xyzabc", "x".repeat(129)]) {
      assert.throws(() => optionFile(bad));
    }
    assert.throws(() =>
      mariadbClientArgv(
        { network: "host" },
        { host: "-h evil", port: 1, user: "root" },
        "SELECT 1",
        "halvo-e2e-abc",
      ),
    );
  });
  it("tells an access denial from a connect failure (F2)", () => {
    assert.equal(
      clientError(
        "ERROR 1045 (28000): Access denied for user 'uabc_def'@'172.29.0.3' (using password: YES)\n",
      ),
      ACCESS_DENIED,
    );
    const connect = clientError("ERROR 2002 (HY000): Can't connect to server on '10.0.0.2' (115)");
    assert.ok(CANNOT_CONNECT.includes(connect ?? 0));
    assert.ok(!CANNOT_CONNECT.includes(ACCESS_DENIED));
    assert.equal(clientError("warning only\n"), null);
  });
  it("reads the node's primary address from its default route", () => {
    assert.equal(
      parseRouteSource("192.0.2.1 via 192.168.139.1 dev eth0 src 192.168.139.2 uid 0 \\    cache "),
      "192.168.139.2",
    );
    assert.equal(parseRouteSource("192.0.2.1 via 10.1.0.1 dev eth0 src 10.1.0.4"), "10.1.0.4");
    for (const bad of ["", "192.0.2.1 dev lo src 127.0.0.1", "unreachable"]) {
      assert.throws(() => parseRouteSource(bad));
    }
  });
});

describe("console probes", () => {
  it("takes the answer after the marker's echo, not an earlier one", () => {
    const lines = [
      "dial ok",
      "echo: probe-1",
      "echo: dial 172.29.0.1:3306",
      "dial failed: connection unavailable",
    ];
    assert.equal(answerAfter(lines, "probe-1", DIAL_ANSWER), "dial failed: connection unavailable");
    assert.equal(answerAfter(lines, "probe-2", DIAL_ANSWER), null);
    assert.equal(answerAfter(["echo: probe-1", "echo: dial x"], "probe-1", DIAL_ANSWER), null);
  });
});

describe("CI and task wiring (AC-18)", () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");
  it("runs the halvo_dbhost suite and its real-engine fuzz run in its own CI job", () => {
    assertTaggedSuite(taskCommands("test:dbhost"), "./internal/panel/databases/...", "halvo_dbhost", false, "40m");
    assertFuzzTarget(taskCommands("test:dbhost"), "./internal/panel/databases", "halvo_dbhost", "FuzzDatabaseIdentifiers");
    assert.match(section(ci, "dbhost"), /- run: task test:dbhost\n/);
    // Every fixture image is pinned by digest.
    const go = read("internal/panel/databases/engines_test.go");
    const images = [...go.matchAll(/= "((?:mysql|mariadb):[^"]+)"/g)].map((m) => m[1] as string);
    assert.equal(images.length, 3);
    for (const image of images)
      assert.match(image, /^(mysql|mariadb):[0-9.]+(-ubi9)?@sha256:[0-9a-f]{64}$/);
  });
  it("fuzzes the cron parser, identifiers and the dial policy in task attack", () => {
    const attack = section(tasks, "attack");
    for (const target of ["FuzzCronParse", "FuzzDatabaseIdentifiers", "FuzzDialPolicy"]) {
      assert.ok(attack.includes(`- ${target}\n`), target);
    }
    assertStrictAttackRunner(attack);
  });
  it("runs the schedule and database flows only in e2e:sched-db, in its own CI job", () => {
    for (const name of ["e2e", "e2e:tier", "e2e:eggs", "e2e:backups"])
      assert.doesNotMatch(section(tasks, name), /HALVO_E2E_SCHED_DB:/);
    assert.match(section(tasks, "e2e:sched-db"), /HALVO_E2E_SCHED_DB: "1"/);
    assert.match(section(ci, "e2e-sched-db"), /- run: task e2e:sched-db\n/);
    const config = read("test/e2e/playwright.config.ts");
    assert.match(config, /name: "schedules",\s+testMatch: \/sched-flow\\\.spec\\\.ts\$\//);
    assert.match(config, /name: "databases",\s+testMatch: \/db-flow\\\.spec\\\.ts\$\//);
    for (const spec of ["test/e2e/specs/sched-flow.spec.ts", "test/e2e/specs/db-flow.spec.ts"]) {
      const flow = read(spec);
      assert.doesNotMatch(flow, /test\.(?:skip|fixme)\(/);
      assert.doesNotMatch(flow, /pendingUntil\(/);
      // Negative case 1: time is injected, never slept.
      assert.doesNotMatch(flow, /(?<!test\.)setTimeout\(|waitForTimeout|\bsleep\b/);
    }
  });
});
