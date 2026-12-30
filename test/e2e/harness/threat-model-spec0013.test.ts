// SPEC-0013 wiring (TASK-0126): tools/i18ncheck in `task lint` (D26), the
// e2e:network task and its CI job in the sudo node mode, the feature projects
// in the deterministic and online suites, the D29 topology steps, the
// --macvlan-parent flag only in the network suite, and the feature pattern
// lines against contracts/egg/features.yaml.
//
// The threat-row byte and hash pins that lived here were removed by
// TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat model and
// the walk-through structurally.

import { assertE2ERunners } from "./ci-test-plan.ts";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { daemonRunArgs } from "./daemon.ts";
import { FEATURE_LINES, featuresTestEgg, INVALID_IGNORE, NEW_JAVA, OLD_JAVA } from "./features.ts";
import {
  cidrsOverlap,
  createdBy,
  inPoolRange,
  lanListenArgv,
  linkAlias,
  MV,
  NEGATIVE_CONTROL_ENV,
  NETWORK_SUITE_ENV,
  negativeControlFromEnv,
  networkSuiteFromEnv,
  parseProbeCounters,
  POOL,
  preflightOutput,
  PROBE_RULESET_FILE,
  probeLoadArgv,
  probeRuleset,
  runMarker,
  topologyCleanup,
  topologySetup,
  TOPOLOGY_SPACE,
} from "./macvlan.ts";
import { LAN_LISTEN, REPO_ROOT, type RunState } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");


/** The body of one top-level YAML key at two-space indentation, to the next one. */
function section(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.findIndex((l) => l === `  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("SPEC-0013 wiring (AC-07, D26, D29)", () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");
  const config = read("test/e2e/playwright.config.ts");

  it("task lint runs tools/i18ncheck (D26)", () => {
    assert.match(section(tasks, "lint"), /\n {6}- go run \.\/tools\/i18ncheck\n/);
  });

  it("e2e:network: HALVO_E2E_NETWORK=1 in the sudo node mode, its own CI job", () => {
    const body = section(tasks, "e2e:network");
    assert.match(body, new RegExp(`${NETWORK_SUITE_ENV}: "1"`));
    assert.match(body, /HALVO_E2E_NODE: sudo/);
    assertE2ERunners("e2e:network");
    assert.doesNotMatch(
      body,
      /HALVO_E2E_BACKUP_FIXTURE|HALVO_E2E_SCHED_DB|HALVO_E2E_ACTIVITY|HALVO_E2E_AUTH|HALVO_E2E_ADMIN/,
    );
    for (const name of ["e2e", "e2e:tier", "e2e:eggs", "e2e:backups", "e2e:admin", "e2e:auth"]) {
      assert.doesNotMatch(section(tasks, name), new RegExp(NETWORK_SUITE_ENV), name);
    }
    const job = section(ci, "e2e-network");
    assert.match(job, /- run: task e2e:network\n/);
    assert.match(job, /^ {6}- name: .*\n {8}timeout-minutes: \d+\n {8}run: bash tools\/ci\/install-chromium\.sh\n {6}- /m);
    assert.match(job, /nftables/);
  });

  it("the negative control is opt-in only and never set by a task or CI job (review F1)", () => {
    assert.equal(negativeControlFromEnv({}), false);
    assert.equal(negativeControlFromEnv({ [NEGATIVE_CONTROL_ENV]: "true" }), false);
    assert.equal(negativeControlFromEnv({ [NEGATIVE_CONTROL_ENV]: "1" }), true);
    assert.ok(!tasks.includes(NEGATIVE_CONTROL_ENV));
    assert.ok(!ci.includes(NEGATIVE_CONTROL_ENV));
  });

  it("the suite switch is exactly HALVO_E2E_NETWORK=1", () => {
    assert.equal(networkSuiteFromEnv({}), false);
    assert.equal(networkSuiteFromEnv({ [NETWORK_SUITE_ENV]: "true" }), false);
    assert.equal(networkSuiteFromEnv({ [NETWORK_SUITE_ENV]: "1" }), true);
  });

  it("the feature projects run in the deterministic and the online suite; the macvlan one alone", () => {
    assert.match(config, /\{ name: "features", spec: \/features-flow\\\.spec\\\.ts\$\/ \}/);
    assert.match(
      config,
      /name: "features-online",\n\s+testMatch: \/features-online\\\.spec\\\.ts\$\//,
    );
    assert.match(
      config,
      /name: "network-macvlan",\n\s+testMatch: \/network-macvlan\\\.spec\\\.ts\$\//,
    );
    // The formatter may wrap the condition (TASK-0138 adds !parity, TASK-0567 !steamcmd).
    assert.match(config, /&&\s+!network(\s+&&\s+!steamcmd)?\n/);
  });

  it("--macvlan-parent halvo-mvp0 only in the network suite (D1)", () => {
    const base = {
      daemonDirs: {
        root: "/var/tmp/halvo-e2e-x/root",
        state: "/s",
        volumes: "/v",
        servers: "/srv",
        installLogs: "/l",
      },
      daemonListen: "127.0.0.1:1",
      sftpListen: "127.0.0.1:2",
      containerUid: 1000,
      containerGid: 1000,
      node: { mode: "sudo", halvod: "/bin/halvod" },
    } as unknown as RunState;
    assert.ok(!daemonRunArgs(base).includes("--macvlan-parent"));
    const args = daemonRunArgs({ ...base, network: true });
    assert.equal(args[args.indexOf("--macvlan-parent") + 1], MV.parent);
    assert.equal(args.at(-1), "--dev");
  });
});

describe("the D29 topology (harness/macvlan.ts)", () => {
  it("the pool keeps the gateway and the host outside ip_range", () => {
    assert.deepEqual(POOL, {
      subnet: "192.168.77.0/24",
      gateway: "192.168.77.1",
      ip_range: "192.168.77.128/26",
    });
    assert.equal(inPoolRange(POOL.gateway), false);
    assert.equal(inPoolRange(MV.hostLan), false);
    assert.equal(inPoolRange("192.168.77.128"), true);
    assert.equal(inPoolRange("192.168.77.191"), true);
    assert.equal(inPoolRange("192.168.77.192"), false);
    assert.equal(inPoolRange("10.98.7.130"), false);
  });

  it("a veth parent (never a dummy, D29), the gateway netns routes without redirects", () => {
    const steps = topologySetup("halvo-e2e-abcd").map(([c, a]) => [c, ...a].join(" "));
    assert.ok(steps.includes(`ip link add ${MV.parent} type veth peer name ${MV.peer}`));
    assert.ok(!steps.some((s) => s.includes(`${MV.parent} type dummy`)));
    assert.ok(steps.includes(`ip link set ${MV.peer} netns ${MV.lan}`));
    assert.ok(steps.includes(`ip -n ${MV.lan} addr add ${MV.gateway}/24 dev ${MV.peer}`));
    assert.ok(steps.includes(`ip -n ${MV.lan} addr add ${MV.internet}/32 dev lo`));
    assert.ok(steps.includes(`ip -n ${MV.lan} addr add ${MV.metadata}/32 dev lo`));
    assert.ok(steps.includes(`ip -n ${MV.lan} route add ${MV.hostOther}/32 via ${MV.hostLan}`));
    // Review F2: the positive controls' pool source lives on the gateway's loopback.
    assert.ok(steps.includes(`ip -n ${MV.lan} addr add ${MV.poolSource}/32 dev lo`));
    assert.equal(inPoolRange(MV.poolSource), true);
    // Review F5: every link the run creates carries its alias.
    for (const link of [MV.parent, MV.peer, MV.hostOtherIf]) {
      assert.ok(steps.includes(`ip link set ${link} alias halvo-e2e-abcd`), link);
    }
    assert.ok(
      steps.indexOf(`ip link set ${MV.peer} alias halvo-e2e-abcd`) <
        steps.indexOf(`ip link set ${MV.peer} netns ${MV.lan}`),
      "the peer is marked before it moves",
    );
    const sysctl = steps.find((s) => s.includes("sysctl"));
    assert.ok(sysctl?.startsWith(`ip netns exec ${MV.lan} sysctl -qw net.ipv4.ip_forward=1`));
    assert.ok(sysctl?.includes("net.ipv4.conf.all.send_redirects=0"));
    // Every step is one program with arguments (S-12), never a shell.
    for (const [command] of topologySetup("m")) assert.ok(["ip"].includes(command), command);
  });

  it("the cleanup removes the parent filter, both links and the netns (D29), only the run's", () => {
    assert.deepEqual(
      topologyCleanup({ parent: true, hostOtherIf: true, lan: true }).map(([c, a]) =>
        [c, ...a].join(" "),
      ),
      [
        "nft delete table netdev halvo_macvlan",
        `ip link del ${MV.parent}`,
        `ip link del ${MV.hostOtherIf}`,
        `ip netns del ${MV.lan}`,
      ],
    );
    // Review F5: another run's (or the root suite's) objects are left alone.
    assert.deepEqual(topologyCleanup({ parent: false, hostOtherIf: false, lan: false }), []);
    assert.deepEqual(
      topologyCleanup({ parent: false, hostOtherIf: true, lan: false }).map(([c, a]) =>
        [c, ...a].join(" "),
      ),
      [`ip link del ${MV.hostOtherIf}`],
    );
    assert.equal(runMarker({ composeProject: "halvo-e2e-1a2b3c4d" }), "halvo-e2e-1a2b3c4d");
    assert.equal(
      linkAlias(
        "7: halvo-mvp0@if6: <BROADCAST> mtu 1500 qdisc noqueue state UP mode DEFAULT\\    link/ether 02:00 brd ff:ff alias halvo-e2e-1a2b3c4d",
      ),
      "halvo-e2e-1a2b3c4d",
    );
    assert.equal(linkAlias("7: halvo-mvp0@if6: <BROADCAST> mtu 1500"), null);
  });

  it("each creating setup step is recorded before the next one (rv0126 N1)", () => {
    const made = topologySetup("m")
      .map((step) => createdBy(step))
      .filter((x) => x !== undefined);
    assert.deepEqual(made, ["lan", "parent", "hostOtherIf"]);
    // The netns is the very first step: a failure right after it is covered.
    assert.equal(createdBy(topologySetup("m")[0] as never), "lan");
  });

  it("a failing preflight command fails with its output, never as 'nothing in use' (rv0126 N2)", async () => {
    await assert.rejects(
      preflightOutput(process.execPath, ["-e", "process.stderr.write('boom'); process.exit(3)"]),
      (err: Error) => /macvlan preflight: .* failed .*: boom$/.test(err.message),
    );
    assert.equal(
      await preflightOutput(process.execPath, ["-e", "process.stdout.write('ok')"]),
      "ok",
    );
  });

  it("the preflight's overlap test covers the pool subnet and the dummy address (review F4)", () => {
    assert.deepEqual([...TOPOLOGY_SPACE], ["192.168.77.0/24", "10.98.7.1/32"]);
    assert.equal(cidrsOverlap("192.168.77.5/24", "192.168.77.0/24"), true);
    assert.equal(cidrsOverlap("192.168.64.0/20", "192.168.77.0/24"), true);
    assert.equal(cidrsOverlap("192.168.0.0/16", "192.168.77.0/24"), true);
    assert.equal(cidrsOverlap("10.98.0.0/16", "10.98.7.1/32"), true);
    assert.equal(cidrsOverlap("192.168.178.1/24", "192.168.77.0/24"), false);
    assert.equal(cidrsOverlap("172.17.0.0/16", "192.168.77.0/24"), false);
    assert.equal(cidrsOverlap("fd00::/8", "192.168.77.0/24"), false);
  });

  it("the probe ruleset loads from a file, never from Node's socketpair stdin (TASK-0234)", () => {
    const [program, argv] = probeLoadArgv({ mode: "sudo", halvod: "/bin/halvod" }, PROBE_RULESET_FILE);
    assert.equal(program, "sudo");
    assert.deepEqual(argv.slice(-7), ["ip", "netns", "exec", MV.lan, "nft", "-f", PROBE_RULESET_FILE]);
    assert.ok(PROBE_RULESET_FILE.startsWith("/"));
    assert.doesNotMatch(read("test/e2e/harness/macvlan.ts"), /"nft", "-f", "-"/);
  });

  it("the gateway's probe counters count server A's frames per destination (review F1)", () => {
    const rules = probeRuleset("192.168.77.128", "192.168.77.129", 25576, 8080);
    assert.ok(
      rules.startsWith("table inet halvo_e2e_probe {}\ndelete table inet halvo_e2e_probe\n"),
    );
    assert.match(rules, /type filter hook prerouting priority -300; policy accept;/);
    assert.match(
      rules,
      /iifname "halvo-mvp1" ip saddr 192\.168\.77\.128 ip daddr 192\.168\.77\.129 tcp dport 25576 counter comment "a-to-b"/,
    );
    assert.match(
      rules,
      /ip daddr \{ 192\.168\.77\.10, 10\.98\.7\.1 \} counter comment "a-to-host"/,
    );
    assert.match(rules, /ip daddr 169\.254\.169\.254 counter comment "a-to-metadata"/);
    assert.match(rules, /ip daddr 203\.0\.113\.10 tcp dport 8080 counter comment "a-to-internet"/);
    const rule = (comment: string, packets: number) => ({
      rule: { comment, expr: [{ match: {} }, { counter: { packets, bytes: packets * 60 } }] },
    });
    const doc = JSON.stringify({
      nftables: [
        { metainfo: {} },
        { table: {} },
        rule("a-to-b", 0),
        rule("a-to-host", 0),
        rule("a-to-metadata", 0),
        rule("a-to-internet", 3),
      ],
    });
    assert.deepEqual(parseProbeCounters(doc), {
      "a-to-b": 0,
      "a-to-host": 0,
      "a-to-metadata": 0,
      "a-to-internet": 3,
    });
    assert.throws(() => parseProbeCounters(JSON.stringify({ nftables: [rule("a-to-b", 0)] })));
  });

  it("lanlisten runs as root only in the gateway netns", () => {
    const state = { node: { mode: "sudo", halvod: "/bin/halvod" } } as unknown as RunState;
    assert.deepEqual(lanListenArgv(state, "host", ["10.98.7.1:1"]), [
      LAN_LISTEN,
      ["-max", "30m", "--", "10.98.7.1:1"],
    ]);
    const [program, argv] = lanListenArgv(state, "lan", ["203.0.113.10:8080"]);
    assert.equal(program, "sudo");
    const at = argv.indexOf("ip");
    assert.deepEqual(argv.slice(at), [
      "ip",
      "netns",
      "exec",
      MV.lan,
      LAN_LISTEN,
      "-max",
      "30m",
      "--",
      "203.0.113.10:8080",
    ]);
  });
});

describe("the feature flows (harness/features.ts, D10, D12)", () => {
  const features = read("contracts/egg/features.yaml");

  it("each pattern line carries a fixed pattern of features.yaml", () => {
    assert.ok(features.includes(`contains: ${FEATURE_LINES.eula}\n`));
    for (const p of [
      "UnsupportedClassVersionError",
      "has been compiled by a more recent version of the Java Runtime",
    ]) {
      assert.ok(features.includes(`contains: ${p}\n`), p);
      assert.ok(FEATURE_LINES.java_version.includes(p), p);
    }
    // The other ids' patterns do not occur in the lines (one event each).
    for (const p of ["Invalid server login token", "unable to create native thread", "0x202"]) {
      for (const line of Object.values(FEATURE_LINES)) assert.ok(!line.includes(p), p);
    }
  });

  it("the features egg enables eula and java_version on two labels of the test image", () => {
    const egg = featuresTestEgg("x") as {
      features: string[];
      images: Array<{ label: string; ref: string }>;
    };
    assert.deepEqual(egg.features, ["eula", "java_version"]);
    assert.deepEqual(
      egg.images.map((i) => i.label),
      [OLD_JAVA, NEW_JAVA],
    );
    assert.deepEqual(
      egg.images.map((i) => i.ref),
      ["halvo/test-server:m1", "halvo/test-server:m1"],
    );
  });

  it("the ignore line is an invalid glob (SPEC-0006 D22, backup_ignore_invalid)", () => {
    assert.equal(INVALID_IGNORE, "[\n");
  });
});
