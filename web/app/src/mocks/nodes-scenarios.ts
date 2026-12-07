// MOCK BUILDS ONLY. TASK-0280: the `nodes-1`, `nodes-3` and `nodes-12`
// scenarios seed the `servers` state with one, three or twelve nodes, so the
// node cards can be looked at (and screenshotted) with few and many nodes:
// online nodes under different load, an offline one, one that never
// connected, one waiting for enrollment, one in maintenance, one whose panel
// keeps no usage history (501), tags and a very long name.
import type { Node, Schemas } from "@/lib/api";
import { makeNode, makeResourceNode } from "@/mocks/fixtures";

export const NODE_SCENARIOS = ["nodes-1", "nodes-3", "nodes-12"] as const;
export type NodeScenario = (typeof NODE_SCENARIOS)[number];

const MIB = 1024 * 1024;
const GIB = 1024 * MIB;

/** The node whose stats answer 501 not_implemented in `nodes-12`. */
export const NO_HISTORY_NODE_ID = "node_01jd000000000000000000000c";

interface Load {
  /** Share of the node's CPU capacity, 0–1, around which the samples move. */
  cpu: number;
  /** Total and used memory in GiB. */
  memory: [number, number];
  /** Data disk capacity and used, in GiB. */
  disk: [number, number];
}

function id(index: number): string {
  return `node_01jd00000000000000000000${index.toString(32).padStart(2, "0")}`;
}

function ago(minutes: number): string {
  return new Date(Date.now() - minutes * 60_000).toISOString();
}

function cores(logical: number): NonNullable<Node["cpu_cores"]> {
  const physical = Math.max(1, logical / 2);
  return Array.from({ length: physical }, (_, index) => ({
    index,
    logical_cpus: [index, index + physical],
    server_id: null,
    desired: false,
    running: false,
    contention_acknowledged: false,
  }));
}

function online(
  index: number,
  name: string,
  logical: number,
  load: Load,
  extra: Partial<Node> = {},
): Node {
  const nodeId = id(index);
  const [memTotal, memUsed] = load.memory;
  const [diskTotal, diskUsed] = load.disk;
  return makeResourceNode({
    id: nodeId,
    name,
    public_url: `https://${name.toLowerCase()}.example.com:8443`,
    daemon_version: "1.0.0-rc.3",
    last_seen_at: ago(0.2),
    enrolled_at: ago(60 * 24 * 12),
    cpu_cores: cores(logical),
    usage: {
      sampled_at: ago(0.2),
      cpu_pressure_avg10: load.cpu * 10,
      cpu_pressure_avg60: load.cpu * 8,
      memory_available_bytes: (memTotal - memUsed) * GIB,
      data_capacity_bytes: diskTotal * GIB,
      data_free_bytes: (diskTotal - diskUsed) * GIB,
      data_committed_bytes: diskUsed * GIB,
      reserve_monitor_tripped: false,
    },
    allocation: {
      disk_allocated_bytes: diskUsed * GIB,
      disk_allowed_bytes: diskTotal * GIB,
      disk_used_bytes: diskUsed * GIB,
      memory_allocated_mib: memUsed * 1024,
      memory_allowed_mib: (memTotal - 1) * 1024,
      memory_reserve_mib: 1024,
      memory_total_mib: memTotal * 1024,
      unlimited_disk_servers: 0,
      over_allowed: false,
    },
    ...extra,
  });
}

function offline(
  index: number,
  name: string,
  minutesAgo: number | null,
  extra: Partial<Node> = {},
): Node {
  return makeNode({
    id: id(index),
    name,
    public_url: `https://${name.toLowerCase()}.example.com:8443`,
    status: "offline",
    daemon_version: minutesAgo === null ? null : "1.0.0-rc.2",
    last_seen_at: minutesAgo === null ? null : ago(minutesAgo),
    ...extra,
  });
}

/** The nodes of a scenario; node-1 (the `servers` seed's node, with its servers and ports) comes first. */
export function scenarioNodes(scenario: NodeScenario): Node[] {
  const first = makeResourceNode({
    name: "fra-01",
    daemon_version: "1.0.0-rc.3",
    last_seen_at: ago(0.2),
    tags: scenario === "nodes-1" ? [] : ["eu-central", "nvme"],
    auto_allocation: { enabled: true, port_start: 25565, port_end: 25664 },
  });
  if (scenario === "nodes-1") return [first];
  const three = [
    first,
    online(
      2,
      "fra-02",
      16,
      { cpu: 0.72, memory: [64, 41], disk: [1000, 610] },
      {
        tags: ["eu-central"],
      },
    ),
    offline(3, "hel-01", 14, { tags: ["eu-north"] }),
  ];
  if (scenario === "nodes-3") return three;
  return [
    ...three,
    online(
      4,
      "fra-03",
      8,
      { cpu: 0.18, memory: [32, 9], disk: [500, 120] },
      { tags: ["eu-central"] },
    ),
    online(
      5,
      "fra-04",
      8,
      { cpu: 0.91, memory: [32, 30], disk: [500, 470] },
      {
        tags: ["eu-central"],
        maintenance_mode: true,
      },
    ),
    online(6, "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-07", 32, {
      cpu: 0.44,
      memory: [128, 70],
      disk: [2000, 900],
    }),
    online(7, "nbg-01", 4, { cpu: 0.05, memory: [16, 3], disk: [250, 40] }),
    online(
      8,
      "ams-01",
      16,
      { cpu: 0.6, memory: [64, 50], disk: [1000, 300] },
      {
        tags: ["eu-west", "ddos-protected"],
      },
    ),
    online(9, "waw-01", 8, { cpu: 0.33, memory: [32, 12], disk: [500, 200] }),
    offline(10, "lon-01", null),
    makeNode({
      id: id(11),
      name: "lab-raspberry",
      public_url: "https://lab.example.net:8443",
      status: "pending_enrollment",
      enrolled_at: null,
      last_seen_at: null,
      daemon_version: null,
    }),
    online(12, "hel-02", 8, { cpu: 0.25, memory: [32, 8], disk: [500, 90] }),
  ];
}

/**
 * Samples of the last hour for a node with a usage report (its memory, disk
 * and CPU pressure set the level, a slow wave the shape); undefined for
 * node-1, which keeps the parity samples, and for nodes without a report.
 */
export function scenarioSamples(
  node: Node,
  count: number,
): Schemas["NodeStatsSample"][] | undefined {
  const usage = node.usage;
  const totalMib = node.allocation?.memory_total_mib;
  const logical = (node.cpu_cores ?? []).reduce((sum, core) => sum + core.logical_cpus.length, 0);
  if (node.id === id(1) || usage == null || totalMib == null || logical === 0) return undefined;
  const level = Math.min(1, usage.cpu_pressure_avg10 / 10);
  const end = Math.floor(Date.now() / 10_000) * 10_000;
  const seed = Number.parseInt(node.id.slice(-2), 32);
  return Array.from({ length: count }, (_, index) => {
    const wave = Math.sin((index + seed * 7) / 23) * 0.12 + Math.sin((index * seed) / 9) * 0.04;
    const share = Math.min(1, Math.max(0.01, level + wave));
    return {
      sampled_at: new Date(end - (count - 1 - index) * 10_000).toISOString(),
      cpu_usage_permille: Math.round(share * logical * 1000),
      memory_total_bytes: totalMib * MIB,
      memory_available_bytes: usage.memory_available_bytes,
      data_capacity_bytes: usage.data_capacity_bytes,
      data_free_bytes: usage.data_free_bytes,
    };
  });
}
