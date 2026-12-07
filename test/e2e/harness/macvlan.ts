// SPEC-0013 macvlan suite (TASK-0126, `task e2e:network`, AC-07, D29; T-N01,
// T-N02): the test topology, the LAN-side listeners and probes.
//
// D29: a `dummy` parent drops every transmitted frame, so the suite uses a
// veth pair: `halvo-mvp0` in the root netns is halvod's `--macvlan-parent`
// (the host's LAN address 192.168.77.10), its peer sits in netns `halvo-lan`
// with the routing gateway 192.168.77.1, an internet-like address
// 203.0.113.10 and the metadata address 169.254.169.254. The host has a
// second address 10.98.7.1 on a dummy interface, reachable from the LAN
// only through the gateway, so "a host address through the gateway" is a
// real routed path. The pool is 192.168.77.128/26 (D1); the gateway routes
// between LAN addresses (ip_forward, no redirects), so a macvlan server
// could reach the host, the metadata address and another macvlan server
// through it unless a layer drops the frames (D23, D29).
//
// The suite runs only in the sudo node mode, on a Linux host whose kernel
// has the netdev egress hook (CONFIG_NETFILTER_EGRESS; halvo-test, CI):
// OrbStack's egress hook is unverified (D29), so the container node mode is
// refused. It refuses to start when the topology's names already exist
// (another run or a leftover), when an address or route of the host or a
// Docker network already covers 192.168.77.0/24 or 10.98.7.1, and removes
// the links and the netns (only those carrying this run's alias), the
// parent filter `netdev halvo_macvlan`, the network `halvo-macvlan` and the
// sandbox containers in its teardown.
//
// The names and addresses are the same as TASK-0121's root suite
// (`task test:daemon-root`). Nothing but the host's own exclusion keeps the
// two apart: on halvo-test the VM lock, in CI separate runners. The run's
// alias on every link it creates keeps its teardown from deleting a
// topology another run built after the preflight.
//
// Every root step is one program with arguments, never a shell (S-12).

import { type ChildProcess, execFile, spawn } from "node:child_process";
import { closeSync, mkdirSync, openSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { capture, run } from "./proc.ts";
import { rootArgv } from "./node.ts";
import { LAN_LISTEN, LOGS_DIR, PORT_PROBE, type RunState, updateState } from "./run-state.ts";

export const NETWORK_SUITE_ENV = "HALVO_E2E_NETWORK";

/** `task e2e:network` sets HALVO_E2E_NETWORK=1; any other value is off (as the other suites). */
export function networkSuiteFromEnv(env: NodeJS.ProcessEnv = process.env): boolean {
  return env[NETWORK_SUITE_ENV] === "1";
}

/** The D29 topology (the same as TASK-0121's root suite, which runs under the same lock). */
export const MV = {
  parent: "halvo-mvp0",
  peer: "halvo-mvp1",
  lan: "halvo-lan",
  hostOtherIf: "halvo-mvh0",
  hostLan: "192.168.77.10",
  hostOther: "10.98.7.1",
  gateway: "192.168.77.1",
  internet: "203.0.113.10",
  metadata: "169.254.169.254",
  /**
   * A pool-range address on the gateway netns' loopback (F2): the positive
   * controls connect from it, so a pool source's routed path to the host is
   * proven open. The panel assigns the pool's lowest free addresses; the
   * flow has two servers, and the spec checks neither got this one.
   */
  poolSource: "192.168.77.190",
} as const;

/** The node's macvlan pool (MacvlanPool, D1): the gateway and the host lie outside ip_range. */
export const POOL = {
  subnet: "192.168.77.0/24",
  gateway: MV.gateway,
  ip_range: "192.168.77.128/26",
} as const;

/** Daemon objects SPEC-0013 creates on the node (D2, D23; internal/daemon/network/macvlan). */
export const MACVLAN_NETWORK = "halvo-macvlan";
export const PARENT_TABLE = ["netdev", "halvo_macvlan"] as const;
export const SANDBOX_PREFIX = "halvo-net-";
export const SANDBOX_LABEL = "halvo.netns_for";

/** The env switch of the negative control (never set by a task or CI job). */
export const NEGATIVE_CONTROL_ENV = "HALVO_E2E_MACVLAN_NEGATIVE_CONTROL";

/**
 * The negative control (review F1): with HALVO_E2E_MACVLAN_NEGATIVE_CONTROL=1
 * the probe flow removes the parent filter and both servers' guard tables
 * before the routed probes and requires that the gateway now sees server
 * A's frames to server B and the host, so the probes are shown to fail
 * without the D23/D29 layers. Run by hand only; never set by a task.
 */
export function negativeControlFromEnv(env: NodeJS.ProcessEnv = process.env): boolean {
  return env[NEGATIVE_CONTROL_ENV] === "1";
}

const ipv4 = (ip: string): number | null => {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(ip);
  if (m === null) return null;
  const parts = m.slice(1).map(Number);
  if (parts.some((p) => p > 255)) return null;
  return (((parts[0] as number) << 24) >>> 0) + ((parts[1] as number) << 16) + ((parts[2] as number) << 8) + (parts[3] as number);
};

/** Whether two IPv4 CIDRs (or addresses, as /32) overlap; false for anything else (pure). */
export function cidrsOverlap(a: string, b: string): boolean {
  const parse = (c: string): [number, number] | null => {
    const [ip, len = "32"] = c.split("/");
    const n = ipv4(ip ?? "");
    const l = Number(len);
    if (n === null || !Number.isInteger(l) || l < 0 || l > 32) return null;
    const mask = l === 0 ? 0 : (0xffffffff << (32 - l)) >>> 0;
    return [(n & mask) >>> 0, mask];
  };
  const x = parse(a);
  const y = parse(b);
  if (x === null || y === null) return false;
  const mask = (x[1] & y[1]) >>> 0;
  return ((x[0] & mask) >>> 0) === ((y[0] & mask) >>> 0);
}

/** The address space the topology adds to the host (F4). */
export const TOPOLOGY_SPACE = [POOL.subnet, `${MV.hostOther}/32`] as const;

/** Whether `ip` lies in POOL.ip_range (pure, unit-tested). */
export function inPoolRange(ip: string): boolean {
  const m = /^192\.168\.77\.(\d{1,3})$/.exec(ip);
  if (m === null) return false;
  const last = Number(m[1]);
  return last >= 128 && last <= 191;
}

type Step = readonly [string, readonly string[]];

/** The alias that marks the run's links (F5): the run's compose project name. */
export const runMarker = (state: Pick<RunState, "composeProject">) => state.composeProject;

/** The root steps that build the topology, in order (pure, unit-tested). */
export function topologySetup(marker: string): Step[] {
  const lan = (...args: string[]): Step => ["ip", ["-n", MV.lan, ...args]];
  return [
    ["ip", ["netns", "add", MV.lan]],
    ["ip", ["link", "add", MV.parent, "type", "veth", "peer", "name", MV.peer]],
    ["ip", ["link", "set", MV.parent, "alias", marker]],
    ["ip", ["link", "set", MV.peer, "alias", marker]],
    ["ip", ["link", "set", MV.peer, "netns", MV.lan]],
    ["ip", ["addr", "add", `${MV.hostLan}/24`, "dev", MV.parent]],
    ["ip", ["link", "set", MV.parent, "up"]],
    // TASK-0121 forward note: the host reaches its macvlan servers only
    // through the gateway (no L2 path between a parent and its children).
    ["ip", ["route", "add", POOL.ip_range, "via", MV.gateway, "dev", MV.parent]],
    ["ip", ["link", "add", MV.hostOtherIf, "type", "dummy"]],
    ["ip", ["link", "set", MV.hostOtherIf, "alias", marker]],
    ["ip", ["addr", "add", `${MV.hostOther}/32`, "dev", MV.hostOtherIf]],
    ["ip", ["link", "set", MV.hostOtherIf, "up"]],
    lan("link", "set", "lo", "up"),
    lan("link", "set", MV.peer, "up"),
    lan("addr", "add", `${MV.gateway}/24`, "dev", MV.peer),
    lan("addr", "add", `${MV.internet}/32`, "dev", "lo"),
    lan("addr", "add", `${MV.metadata}/32`, "dev", "lo"),
    lan("addr", "add", `${MV.poolSource}/32`, "dev", "lo"),
    lan("route", "add", `${MV.hostOther}/32`, "via", MV.hostLan),
    [
      "ip",
      [
        "netns",
        "exec",
        MV.lan,
        "sysctl",
        "-qw",
        "net.ipv4.ip_forward=1",
        "net.ipv4.conf.all.send_redirects=0",
        `net.ipv4.conf.${MV.peer}.send_redirects=0`,
        "net.ipv4.conf.all.rp_filter=0",
        `net.ipv4.conf.${MV.peer}.rp_filter=0`,
      ],
    ],
  ];
}

/**
 * The object a setup step creates, if any (pure, unit-tested): recorded in
 * the run state right after the step, before the next one (rv0126 N1).
 */
export function createdBy(step: Step): keyof Owned | undefined {
  const [command, args] = step;
  if (command !== "ip") return undefined;
  const a = args.join(" ");
  if (a === `netns add ${MV.lan}`) return "lan";
  if (a.startsWith(`link add ${MV.parent} `)) return "parent";
  if (a.startsWith(`link add ${MV.hostOtherIf} `)) return "hostOtherIf";
  return undefined;
}

/** Which of the run's objects still carry its alias (F5). */
export interface Owned {
  parent: boolean;
  hostOtherIf: boolean;
  lan: boolean;
}

/**
 * The root steps that remove the topology and what halvod left of
 * SPEC-0013 on the host (pure, unit-tested), only for the objects that carry
 * this run's alias: the parent filter goes with the run's parent. Each runs
 * even if one failed; the veth peer goes with its netns.
 */
export function topologyCleanup(owned: Owned): Step[] {
  return [
    ...(owned.parent ? ([["nft", ["delete", "table", ...PARENT_TABLE]]] as Step[]) : []),
    ...(owned.parent ? ([["ip", ["link", "del", MV.parent]]] as Step[]) : []),
    ...(owned.hostOtherIf ? ([["ip", ["link", "del", MV.hostOtherIf]]] as Step[]) : []),
    ...(owned.lan ? ([["ip", ["netns", "del", MV.lan]]] as Step[]) : []),
  ];
}

/** The alias of an `ip -o link show` line, or null (pure, unit-tested). */
export function linkAlias(line: string): string | null {
  return /\balias (\S+)/.exec(line)?.[1] ?? null;
}

async function owned(state: RunState): Promise<Owned> {
  const created = new Set(state.macvlanCreated ?? []);
  const marker = runMarker(state);
  const alias = async (args: string[]) => {
    const [program, argv] = rootArgv(state.node, "ip", args);
    const out = await capture(program, argv, { log: "macvlan-topology.log", timeoutMs: 30_000 }).catch(
      () => "",
    );
    return linkAlias(out) === marker;
  };
  // Recorded by this run's setup, or marked with its alias: the preflight
  // refused any of these names that existed before the run.
  return {
    parent: created.has("parent") || (await alias(["-o", "link", "show", "dev", MV.parent])),
    hostOtherIf:
      created.has("hostOtherIf") || (await alias(["-o", "link", "show", "dev", MV.hostOtherIf])),
    lan: created.has("lan") || (await alias(["-n", MV.lan, "-o", "link", "show", "dev", MV.peer])),
  };
}

/** What of the topology still exists on the host (empty when clean). */
export async function topologyLeftovers(state: RunState): Promise<string[]> {
  const left: string[] = [];
  const probe = async (what: string, command: string, args: string[]) => {
    const [program, argv] = rootArgv(state.node, command, args);
    try {
      await run(program, argv, { log: "macvlan-topology.log", timeoutMs: 30_000 });
      left.push(what);
    } catch {
      // absent
    }
  };
  await probe(MV.parent, "ip", ["link", "show", MV.parent]);
  await probe(MV.hostOtherIf, "ip", ["link", "show", MV.hostOtherIf]);
  await probe(`netns ${MV.lan}`, "test", ["-e", `/run/netns/${MV.lan}`]);
  await probe(PARENT_TABLE.join(" "), "nft", ["list", "table", ...PARENT_TABLE]);
  // rv0126 N2: a failing Docker query is an error, never "absent".
  const networks = await preflightOutput("docker", [
    "network",
    "ls",
    "--quiet",
    "--filter",
    `name=^${MACVLAN_NETWORK}$`,
  ]);
  if (networks.trim() !== "") left.push(`Docker network ${MACVLAN_NETWORK}`);
  return left;
}

/** Fails early, with the reason, on a host that cannot run the macvlan suite. */
export async function checkNetworkHost(state: RunState): Promise<void> {
  if (state.node.mode !== "sudo") {
    throw new Error(
      "task e2e:network runs only in the sudo node mode on Linux (SPEC-0013 D29: OrbStack's " +
        "egress hook is unverified); run it on halvo-test or in CI",
    );
  }
  const left = await topologyLeftovers(state);
  if (left.length > 0) {
    throw new Error(
      `the macvlan topology already exists (${left.join(", ")}): another run holds it or a ` +
        "run left it behind; nothing was changed",
    );
  }
  const taken = await addressSpaceInUse();
  if (taken.length > 0) {
    throw new Error(
      `the host already uses the topology's address space ${TOPOLOGY_SPACE.join(", ")} ` +
        `(${taken.join("; ")}): the run would shadow it; nothing was changed`,
    );
  }
}

/**
 * Addresses, routes (other than the default route) and Docker networks of
 * the host that overlap the topology's address space (F4). The pool would
 * shadow a LAN, and Docker refuses an overlapping halvo-macvlan.
 */
async function addressSpaceInUse(): Promise<string[]> {
  const found: string[] = [];
  const lines = async (args: string[]) =>
    (await preflightOutput("ip", args))
      .split("\n")
      .map((l) => l.trim())
      .filter((l) => l !== "");
  for (const l of await lines(["-4", "-o", "addr", "show"])) {
    const cidr = /\binet (\S+)/.exec(l)?.[1];
    if (cidr !== undefined && TOPOLOGY_SPACE.some((t) => cidrsOverlap(cidr, t))) {
      found.push(`address ${l}`);
    }
  }
  for (const target of [MV.hostLan, MV.hostOther]) {
    for (const l of await lines(["-4", "route", "show", "match", target])) {
      if (!l.startsWith("default")) found.push(`route ${l}`);
    }
  }
  const ids = (await preflightOutput("docker", ["network", "ls", "--quiet"]))
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "");
  if (ids.length > 0) {
    const subnets = await preflightOutput("docker", [
      "network",
      "inspect",
      "--format",
      "{{.Name}} {{range .IPAM.Config}}{{.Subnet}} {{end}}",
      ...ids,
    ]);
    for (const l of subnets.split("\n")) {
      const [name, ...cidrs] = l.trim().split(/\s+/);
      for (const c of cidrs) {
        if (TOPOLOGY_SPACE.some((t) => cidrsOverlap(c, t))) found.push(`Docker network ${name} ${c}`);
      }
    }
  }
  return found;
}

/**
 * stdout of one preflight command (as the runner, no shell). rv0126 N2: a
 * failure is never read as "nothing in use"; it fails the run with the
 * command and its output.
 */
export function preflightOutput(command: string, args: readonly string[]): Promise<string> {
  return new Promise((resolve, reject) => {
    execFile(command, args, { timeout: 30_000, maxBuffer: 4 << 20 }, (err, stdout, stderr) => {
      if (err === null) {
        resolve(stdout);
        return;
      }
      const output = `${stdout}${stderr}`.trim().slice(0, 2_000);
      reject(
        new Error(
          `macvlan preflight: ${command} ${args.join(" ")} failed (${err.message.split("\n")[0]})` +
            (output === "" ? "" : `: ${output}`),
        ),
      );
    });
  });
}

export async function setupTopology(state: RunState): Promise<void> {
  for (const step of topologySetup(runMarker(state))) {
    const [command, args] = step;
    const [program, argv] = rootArgv(state.node, command, args);
    await run(program, argv, { log: "macvlan-topology.log", timeoutMs: 30_000 });
    // rv0126 N1: the teardown removes it even if a later step fails.
    const made = createdBy(step);
    if (made !== undefined) {
      updateState((s) => {
        s.macvlanCreated = [...(s.macvlanCreated ?? []), made];
      });
    }
  }
}

/**
 * Removes the sandbox containers of the run (label halvo.netns_for, created
 * after `since`), the Docker network and the topology. Returns the errors.
 */
export async function cleanupTopology(state: RunState, since: Date): Promise<string[]> {
  const errors: string[] = [];
  const log = "macvlan-topology.log";
  const ids = (
    await capture(
      "docker",
      ["ps", "--all", "--quiet", "--no-trunc", "--filter", `label=${SANDBOX_LABEL}`],
      { log, timeoutMs: 30_000 },
    ).catch(() => "")
  )
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "");
  if (ids.length > 0) {
    const created = await capture("docker", ["inspect", "--format", "{{.Id}} {{.Created}}", ...ids], {
      log,
      timeoutMs: 30_000,
    }).catch(() => "");
    const ours = created
      .split("\n")
      .map((l) => l.trim().split(" "))
      .filter(([id, at]) => id && at && new Date(at).getTime() >= since.getTime() - 1_000)
      .map(([id]) => id as string);
    if (ours.length > 0) {
      await run("docker", ["rm", "--force", ...ours], { log, timeoutMs: 60_000 }).catch(
        (err: unknown) => errors.push(`remove the sandboxes: ${String(err)}`),
      );
    }
  }
  await run("docker", ["network", "rm", MACVLAN_NETWORK], { log, timeoutMs: 60_000 }).catch(
    () => undefined,
  );
  for (const [command, args] of topologyCleanup(await owned(state))) {
    const [program, argv] = rootArgv(state.node, command, args);
    await run(program, argv, { log, timeoutMs: 30_000 }).catch(() => undefined);
  }
  const left = await topologyLeftovers(state);
  if (left.length > 0) errors.push(`left behind: ${left.join(", ")}`);
  return errors;
}

/** A running lanlisten; `stop` closes its stdin, which ends it (also as root through sudo). */
export interface Listeners {
  stop(): Promise<void>;
}

/** argv of lanlisten in the gateway netns (as root) or the root netns (as the runner). */
export function lanListenArgv(
  state: RunState,
  where: "lan" | "host",
  addrs: readonly string[],
): [string, string[]] {
  const args = ["-max", "30m", "--", ...addrs];
  if (where === "host") return [LAN_LISTEN, args];
  return rootArgv(state.node, "ip", ["netns", "exec", MV.lan, LAN_LISTEN, ...args]);
}

/** Starts lanlisten on `addrs` and resolves once every address is bound. */
export async function startListeners(
  state: RunState,
  where: "lan" | "host",
  addrs: readonly string[],
): Promise<Listeners> {
  const [program, argv] = lanListenArgv(state, where, addrs);
  mkdirSync(LOGS_DIR, { recursive: true });
  const fd = openSync(join(LOGS_DIR, `lanlisten-${where}.log`), "a", 0o600);
  const child: ChildProcess = spawn(program, argv, { stdio: ["pipe", "pipe", fd], shell: false });
  const exited = new Promise<number | string>((resolve) => {
    child.on("exit", (code, signal) => resolve(code ?? signal ?? "unknown"));
    child.on("error", () => resolve("spawn-error"));
  });
  const ready = new Promise<void>((resolve, reject) => {
    let out = "";
    const timer = setTimeout(() => reject(new Error(`lanlisten (${where}) not ready in 30 s`)), 30_000);
    child.stdout?.on("data", (chunk: Buffer) => {
      out += chunk.toString("utf8");
      if (out.includes("ready\n")) {
        clearTimeout(timer);
        resolve();
      }
    });
    void exited.then((code) => {
      clearTimeout(timer);
      reject(new Error(`lanlisten (${where}) exited (${code}); see logs/lanlisten-${where}.log`));
    });
  });
  try {
    await ready;
  } catch (err) {
    child.stdin?.end();
    closeSync(fd);
    throw err;
  }
  return {
    async stop() {
      child.stdin?.end();
      await exited;
      closeSync(fd);
    },
  };
}

/** The banner lanlisten answers on `ip:port` (tools/lanlisten Banner). */
export const lanBanner = (ip: string, port: number) => `lanlisten ${ip}:${port}`;

/**
 * One TCP connection from the gateway netns (a LAN host) to `ip:port`: the
 * first answer line, or null. The positive control: a target the server
 * cannot reach answers here, so the path is open and only a macvlan layer
 * drops the server's frames. With `source` (MV.poolSource) the connection
 * comes from a pool-range address, so the host's reply route to the pool is
 * exercised too (review F2).
 */
export async function lanProbe(
  state: RunState,
  ip: string,
  port: number,
  source?: string,
): Promise<string | null> {
  const [program, argv] = rootArgv(state.node, "ip", [
    "netns",
    "exec",
    MV.lan,
    PORT_PROBE,
    "-timeout",
    "2000ms",
    ...(source === undefined ? [] : ["-source", source]),
    "--",
    "tcp",
    `${ip}:${port}`,
  ]);
  const out = await capture(program, argv, { log: "macvlan-probe.log", timeoutMs: 30_000 }).catch(
    () => "",
  );
  return /^answer (.+)$/m.exec(out)?.[1] ?? null;
}

/** The gateway's counter table (review F1): what of server A's traffic reaches the LAN. */
export const PROBE_TABLE = ["inet", "halvo_e2e_probe"] as const;

/** The counters of the probe table, by rule comment. */
export type ProbeCounters = Record<"a-to-b" | "a-to-host" | "a-to-metadata" | "a-to-internet", number>;

/**
 * The gateway's counter table (pure, unit-tested): in `halvo-lan`'s
 * prerouting, before any routing decision, the packets from server A's
 * address that arrived over the veth peer, per destination. They count
 * only what left the host: the parent-device filter (D23, D29) and A's guard
 * drop the others before they reach the wire, whatever the return path.
 * Loading it again resets the counters.
 */
export function probeRuleset(a: string, b: string, bPort: number, internetPort: number): string {
  const [family, table] = PROBE_TABLE;
  const rule = (match: string, comment: string) =>
    `    iifname "${MV.peer}" ip saddr ${a} ${match} counter comment "${comment}"`;
  return [
    `table ${family} ${table} {}`,
    `delete table ${family} ${table}`,
    `table ${family} ${table} {`,
    "  chain pre {",
    "    type filter hook prerouting priority -300; policy accept;",
    rule(`ip daddr ${b} tcp dport ${bPort}`, "a-to-b"),
    rule(`ip daddr { ${MV.hostLan}, ${MV.hostOther} }`, "a-to-host"),
    rule(`ip daddr ${MV.metadata}`, "a-to-metadata"),
    rule(`ip daddr ${MV.internet} tcp dport ${internetPort}`, "a-to-internet"),
    "  }",
    "}",
    "",
  ].join("\n");
}

/** The packet counters of `nft -j list table inet halvo_e2e_probe` (pure, unit-tested). */
export function parseProbeCounters(json: string): ProbeCounters {
  const out: Partial<ProbeCounters> = {};
  const doc = JSON.parse(json) as {
    nftables?: Array<{ rule?: { comment?: string; expr?: Array<Record<string, unknown>> } }>;
  };
  for (const item of doc.nftables ?? []) {
    const rule = item.rule;
    if (rule?.comment === undefined) continue;
    const counter = rule.expr?.find((e) => "counter" in e)?.counter as { packets?: number } | undefined;
    if (counter?.packets !== undefined) out[rule.comment as keyof ProbeCounters] = counter.packets;
  }
  for (const key of ["a-to-b", "a-to-host", "a-to-metadata", "a-to-internet"] as const) {
    if (out[key] === undefined) throw new Error(`probe counter ${key} missing`);
  }
  return out as ProbeCounters;
}

/** The ruleset file of {@link loadProbeCounters}, kept with the logs. */
export const PROBE_RULESET_FILE = join(LOGS_DIR, "macvlan-probe.nft");

/**
 * The argv that loads the probe ruleset from a file. Never `nft -f -`:
 * Node's stdin is a socketpair, and nft 1.0.9 (Ubuntu 24.04, the CI runner)
 * refuses it ("Not a regular file: /dev/stdin"; TASK-0234).
 */
export function probeLoadArgv(node: RunState["node"], file: string): [string, string[]] {
  return rootArgv(node, "ip", ["netns", "exec", MV.lan, "nft", "-f", file]);
}

/** Loads (and so resets) the gateway's counter table. */
export async function loadProbeCounters(
  state: RunState,
  a: string,
  b: string,
  bPort: number,
  internetPort: number,
): Promise<void> {
  mkdirSync(LOGS_DIR, { recursive: true });
  writeFileSync(PROBE_RULESET_FILE, probeRuleset(a, b, bPort, internetPort), { mode: 0o644 });
  const [program, argv] = probeLoadArgv(state.node, PROBE_RULESET_FILE);
  await run(program, argv, { log: "macvlan-probe.log", timeoutMs: 30_000 });
}

export async function readProbeCounters(state: RunState): Promise<ProbeCounters> {
  const [program, argv] = rootArgv(state.node, "ip", [
    "netns",
    "exec",
    MV.lan,
    "nft",
    "-j",
    "list",
    "table",
    ...PROBE_TABLE,
  ]);
  return parseProbeCounters(
    await capture(program, argv, { log: "macvlan-probe.log", timeoutMs: 30_000 }),
  );
}

/**
 * The negative control's step (review F1): removes the parent-device filter
 * and the guard table of every listed server's sandbox, as root. The daemon
 * then quarantines the servers at its next check (D6, ≤ 10 s).
 */
export async function removeMacvlanLayers(state: RunState, serverIds: string[]): Promise<void> {
  const log = "macvlan-probe.log";
  const [p0, a0] = rootArgv(state.node, "nft", ["delete", "table", ...PARENT_TABLE]);
  await run(p0, a0, { log, timeoutMs: 30_000 });
  for (const id of serverIds) {
    const pid = await sandboxPid(id);
    const [p, a] = rootArgv(state.node, "nsenter", [
      `--net=/proc/${pid}/ns/net`,
      "--",
      "nft",
      "delete",
      "table",
      "inet",
      "halvo_guard",
    ]);
    await run(p, a, { log, timeoutMs: 30_000 });
  }
}

/** The host port bindings of a server's running containers (D3: none for macvlan). */
export async function serverPortBindings(serverId: string): Promise<string[]> {
  const log = "macvlan-probe.log";
  const ids = (
    await capture(
      "docker",
      ["ps", "--quiet", "--filter", `label=halvo.server_id=${serverId}`, "--filter", "status=running"],
      { log, timeoutMs: 30_000 },
    )
  )
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "");
  if (ids.length === 0) throw new Error(`no running container of ${serverId}`);
  const out = await capture(
    "docker",
    ["inspect", "--format", "{{json .HostConfig.PortBindings}}", ...ids],
    { log, timeoutMs: 30_000 },
  );
  return out
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s !== "" && s !== "{}" && s !== "null");
}

/** The PID of a server's network sandbox `halvo-net-<server>` (D4). */
export async function sandboxPid(serverId: string): Promise<number> {
  const out = await capture(
    "docker",
    ["inspect", "--format", "{{.State.Pid}}", `${SANDBOX_PREFIX}${serverId}`],
    { log: "macvlan-probe.log", timeoutMs: 30_000 },
  );
  const pid = Number(out.trim());
  if (!Number.isSafeInteger(pid) || pid <= 1) {
    throw new Error(`no running sandbox for ${serverId} (pid ${JSON.stringify(out.trim())})`);
  }
  return pid;
}

/**
 * D29's routed pool-to-pool path: in the server's netns (as root, the
 * harness's step, never the tenant's) a host route to `dest` through the
 * LAN gateway, so the frames leave through the parent towards the gateway
 * instead of the (private-mode) direct L2 path.
 */
export async function routeThroughGateway(
  state: RunState,
  serverId: string,
  dest: string,
): Promise<void> {
  const pid = await sandboxPid(serverId);
  const [program, argv] = rootArgv(state.node, "nsenter", [
    `--net=/proc/${pid}/ns/net`,
    "--",
    "ip",
    "route",
    "replace",
    `${dest}/32`,
    "via",
    MV.gateway,
  ]);
  await run(program, argv, { log: "macvlan-probe.log", timeoutMs: 30_000 });
}
