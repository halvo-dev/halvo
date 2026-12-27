// Task: TASK-0597 AC-02 (the rules behind the fields; no page).
import { afterEach, describe, expect, it } from "vitest";
import { NEW_SETTINGS, readCreateSettings } from "@/features/admin-servers/create-settings-model";
import {
  BUILT_IN_CRASH,
  crashDraft,
  crashOverrides,
  crashProblems,
  FOLLOW_NODE,
  hasOwnAddress,
  networkModes,
  nodeCrashDefaults,
} from "@/features/admin-servers/lifecycle-model";
import { mockLifecycleSupport } from "@/features/admin-servers/lifecycle-support";
import { isReservedTarget, nodesSkippingTarget, pathProblem } from "@/features/mounts/mount-model";
import type { Node, NodeSettings } from "@/lib/api";
import { makeNode } from "@/mocks/fixtures";

const SETTINGS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};
const NETWORKS = [
  { name: "proxy", driver: "bridge" },
  { name: "lan", driver: "ipvlan" },
] as NonNullable<Node["custom_networks"]>;

afterEach(() => mockLifecycleSupport(false));

describe("crash policy", () => {
  const policy = { enabled: true, clean_exit_is_crash: false, lock_seconds: 0, excerpt_lines: 5 };

  // Task: TASK-0597 AC-02
  it("tells the server's own values from those of the node", () => {
    expect(
      crashDraft({
        crash_policy: policy,
        crash_policy_sources: {
          enabled: "node",
          clean_exit_is_crash: "server",
          lock_seconds: "server",
          excerpt_lines: "node",
        },
      }),
    ).toEqual({
      enabled: "node",
      clean_exit_is_crash: "off",
      lock_seconds: "0",
      excerpt_lines: "",
    });
    expect(crashDraft({})).toEqual(FOLLOW_NODE);
    expect(nodeCrashDefaults(undefined)).toBeUndefined();
    expect(nodeCrashDefaults(SETTINGS)).toEqual(BUILT_IN_CRASH);
  });

  // Task: TASK-0597 AC-02
  it("sends only what changed, and null for a value that goes back to the node", () => {
    const own = { ...FOLLOW_NODE, enabled: "off", lock_seconds: "120" } as const;
    expect(crashOverrides(own, { ...own })).toBeUndefined();
    expect(crashOverrides(FOLLOW_NODE, { ...FOLLOW_NODE, lock_seconds: " 0 " })).toEqual({
      lock_seconds: 0,
    });
    expect(crashOverrides(own, FOLLOW_NODE)).toEqual({ enabled: null, lock_seconds: null });
  });

  // Task: TASK-0597 AC-02
  it.each([
    ["lock_seconds", ["", "0", "3600"], ["-1", "3601", "1.5", "x"]],
    ["excerpt_lines", ["", "0", "50"], ["-1", "51", "1e1"]],
  ] as const)("checks the bounds of %s", (field, good, bad) => {
    for (const value of good) {
      expect(crashProblems({ ...FOLLOW_NODE, [field]: value })).toEqual([]);
    }
    for (const value of bad) {
      expect(crashProblems({ ...FOLLOW_NODE, [field]: value })).toEqual([field]);
    }
  });
});

describe("network modes", () => {
  const all = { lifecycle: true, mayAllocate: true };
  const allowing = makeNode({
    settings: SETTINGS,
    docker_mode: "root",
    host_network_allowed: true,
    custom_networks: NETWORKS,
  });

  // Task: TASK-0597 AC-02
  it("offers what the node allows and names the reason for the rest", () => {
    expect(networkModes({ ...all, node: allowing })).toEqual({
      offered: ["bridge", "host", "custom"],
      refused: [{ mode: "macvlan", reason: "no_macvlan_pool" }],
    });
    expect(
      networkModes({
        ...all,
        node: { ...allowing, host_network_allowed: false, custom_networks: [] },
      }).refused,
    ).toEqual([
      { mode: "macvlan", reason: "no_macvlan_pool" },
      { mode: "host", reason: "host_not_allowed" },
      { mode: "custom", reason: "no_custom_network" },
    ]);
    expect(networkModes({ ...all, node: makeNode() }).refused).toEqual([
      { mode: "host", reason: "node_outdated" },
      { mode: "custom", reason: "node_outdated" },
    ]);
    expect(networkModes({ ...all, node: { ...allowing, docker_mode: "rootless" } })).toEqual({
      offered: ["bridge", "custom"],
      refused: [
        { mode: "macvlan", reason: "rootless" },
        { mode: "host", reason: "rootless" },
      ],
    });
    expect(networkModes({ ...all, node: undefined }).refused).toEqual([
      { mode: "host", reason: "node_unknown" },
      { mode: "custom", reason: "node_unknown" },
    ]);
  });

  // Task: TASK-0597 AC-02
  it("needs the allocation permission for host and custom, and keeps a stored mode", () => {
    const options = networkModes({ ...all, mayAllocate: false, node: allowing, current: "host" });
    expect(options.offered).toEqual(["bridge", "host"]);
    expect(options.refused).toContainEqual({ mode: "custom", reason: "no_permission" });
  });

  // Task: TASK-0597 AC-02
  it("knows the modes with an address of their own", () => {
    expect(hasOwnAddress("macvlan", undefined, NETWORKS)).toBe(true);
    expect(hasOwnAddress("custom", "lan", NETWORKS)).toBe(true);
    expect(hasOwnAddress("custom", "proxy", NETWORKS)).toBe(false);
    expect(hasOwnAddress("host", undefined, NETWORKS)).toBe(false);
  });
});

describe("settings of a new server", () => {
  const context = {
    lifecycle: true,
    ownLine: true,
    definition: { variables: [] },
    takesPort: true,
    forcible: true,
  };

  // Task: TASK-0597 AC-02
  it("sends nothing for what was left alone, and nothing the panel refuses", () => {
    expect(readCreateSettings(NEW_SETTINGS, context).body).toEqual({});
    const changed = {
      ...NEW_SETTINGS,
      startOnCompletion: true,
      forceOutgoingIp: true,
      own: "./start",
      crash: { ...FOLLOW_NODE, excerpt_lines: "9" },
      autostart: false,
      timezone: "Europe/Berlin",
      mode: "custom",
      networkName: "proxy",
    } as const;
    expect(readCreateSettings(changed, { ...context, forcible: false }).body).toEqual({
      start_on_completion: true,
      startup_command: "./start",
      crash_overrides: { excerpt_lines: 9 },
      autostart: false,
      timezone: "Europe/Berlin",
      network_mode: "custom",
      network_name: "proxy",
    });
    // A panel without the settings gets only what it accepts.
    expect(readCreateSettings(changed, { ...context, lifecycle: false }).body).toEqual({
      start_on_completion: true,
      force_outgoing_ip: true,
    });
    expect(readCreateSettings(changed, { ...context, ownLine: false }).body).not.toHaveProperty(
      "startup_command",
    );
  });
});

describe("mount targets", () => {
  // Task: TASK-0597 AC-02
  it("allows only paths below /mnt/ until the panel has the denylist", () => {
    expect(pathProblem("/data/maps", "target")).toBe("not_below_mnt");
    mockLifecycleSupport(true);
    expect(pathProblem("/data/maps", "target")).toBeUndefined();
    expect(pathProblem("/tmp/x", "target")).toBe("reserved");
    expect(pathProblem("/tmp/x", "source")).toBeUndefined();
  });

  // Task: TASK-0597 AC-02
  it("knows the reserved paths", () => {
    for (const path of ["/", "/proc/1", "/sys", "/dev/shm", "/tmp", "/etc", "/etc/hosts"]) {
      expect(isReservedTarget(path), path).toBe(true);
    }
    for (const path of ["/home", "/home/container"]) expect(isReservedTarget(path)).toBe(true);
    for (const path of ["/etc/app", "/home/container/maps", "/mnt/x", "/temp", "/devices"]) {
      expect(isReservedTarget(path), path).toBe(false);
    }
  });

  // Task: TASK-0597 AC-02
  it("names the nodes that skip a target", () => {
    const old = makeNode({ name: "old" });
    const closed = makeNode({ name: "closed", data_mount_targets_allowed: false });
    const open = makeNode({ name: "open", data_mount_targets_allowed: true });
    const names = (path: string) =>
      nodesSkippingTarget(path, [old, closed, open]).map((node) => node.name);
    expect(names("/mnt/maps")).toEqual([]);
    expect(names("/data")).toEqual(["old"]);
    expect(names("/home/container/maps")).toEqual(["old", "closed"]);
  });
});
