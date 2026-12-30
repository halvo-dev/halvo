// TASK-0597 (F2-ER-02, F2-ER-05 to F2-ER-07, F2-ER-11, F2-API-10): the crash
// policy with its node defaults, the network modes a node allows and the port
// ranges of an automatic placement. The bounds give early feedback only; the
// panel checks every value again (S-01).
import type { AdminServer, Node, NodeSettings, Schemas } from "@/lib/api";

export type NetworkMode = Schemas["NetworkMode"];
export type NodeCustomNetwork = Schemas["NodeCustomNetwork"];
type CrashOverrides = Schemas["CrashPolicyOverrides"];
export type NodeCrashDefaults = Schemas["NodeCrashDefaults"];

// --- Crash policy (SPEC-0017 D2) ---------------------------------------------

export const CRASH_BOUNDS = {
  lock_seconds: { min: 0, max: 3600 },
  excerpt_lines: { min: 0, max: 50 },
} as const;
export type CrashNumberField = keyof typeof CRASH_BOUNDS;

/** What a node uses while it has no setting of its own (contracts NodeCrashDefaults). */
export const BUILT_IN_CRASH: NodeCrashDefaults = {
  enabled: true,
  clean_exit_is_crash: true,
  lock_seconds: 60,
  excerpt_lines: 2,
};

/** The crash defaults of a node; undefined while its settings are not known. */
export function nodeCrashDefaults(
  settings: NodeSettings | undefined,
): NodeCrashDefaults | undefined {
  return settings === undefined ? undefined : (settings.crash_defaults ?? BUILT_IN_CRASH);
}

/**
 * Why a node cannot apply the settings that came with NodeLink v1.13: a time
 * zone, no start after a restart of the node, and another lock window or
 * excerpt than the built-in ones. The panel refuses such a value for it. Only a
 * node with that contract reports what its operator allows, so the missing
 * report tells. Undefined also for a node the viewer may not read.
 */
export type NodeGap = "outdated" | "not_connected";

export function nodeGap(node: Node | undefined): NodeGap | undefined {
  // Without its settings the panel left out what the viewer may not read.
  if (node?.settings === undefined || node.host_network_allowed != null) return undefined;
  return node.last_seen_at == null ? "not_connected" : "outdated";
}

export type Choice = "node" | "on" | "off";

/** The form's values: "node" and an empty number follow the node. */
export interface CrashDraft {
  enabled: Choice;
  clean_exit_is_crash: Choice;
  lock_seconds: string;
  excerpt_lines: string;
}
export type CrashField = keyof CrashDraft;

/** A server without a value of its own. */
export const FOLLOW_NODE: CrashDraft = {
  enabled: "node",
  clean_exit_is_crash: "node",
  lock_seconds: "",
  excerpt_lines: "",
};

export function crashDraft(
  admin: Pick<AdminServer, "crash_policy" | "crash_policy_sources">,
): CrashDraft {
  const { crash_policy: policy, crash_policy_sources: sources } = admin;
  if (policy === undefined) return FOLLOW_NODE;
  const choice = (field: "enabled" | "clean_exit_is_crash"): Choice =>
    sources?.[field] === "node" ? "node" : policy[field] ? "on" : "off";
  const number = (field: CrashNumberField): string =>
    sources?.[field] === "node" ? "" : String(policy[field] ?? "");
  return {
    enabled: choice("enabled"),
    clean_exit_is_crash: choice("clean_exit_is_crash"),
    lock_seconds: number("lock_seconds"),
    excerpt_lines: number("excerpt_lines"),
  };
}

export function followsNode(draft: CrashDraft): boolean {
  return (Object.keys(FOLLOW_NODE) as CrashField[]).every(
    (field) => draft[field].trim() === FOLLOW_NODE[field],
  );
}

/** A whole number inside its bounds; undefined for anything else. */
export function wholeNumber(text: string, bounds: { min: number; max: number }) {
  const trimmed = text.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value < bounds.min || value > bounds.max ? undefined : value;
}

/** The number fields with a value outside their bounds; an empty one follows the node. */
export function crashProblems(draft: CrashDraft): CrashNumberField[] {
  return (Object.keys(CRASH_BOUNDS) as CrashNumberField[]).filter(
    (field) =>
      draft[field].trim() !== "" && wholeNumber(draft[field], CRASH_BOUNDS[field]) === undefined,
  );
}

/** The number fields with a value only a node with NodeLink v1.13 applies. */
export function crashBeyondOldNodes(draft: CrashDraft): CrashNumberField[] {
  return (Object.keys(CRASH_BOUNDS) as CrashNumberField[]).filter((field) => {
    const value = draft[field].trim();
    return value !== "" && Number(value) !== BUILT_IN_CRASH[field];
  });
}

/** What changes `current` into `next`; null gives a value back to the node. */
export function crashOverrides(current: CrashDraft, next: CrashDraft): CrashOverrides | undefined {
  const overrides: CrashOverrides = {};
  for (const field of ["enabled", "clean_exit_is_crash"] as const) {
    if (next[field] !== current[field]) {
      overrides[field] = next[field] === "node" ? null : next[field] === "on";
    }
  }
  for (const field of ["lock_seconds", "excerpt_lines"] as const) {
    if (next[field].trim() === current[field].trim()) continue;
    overrides[field] = wholeNumber(next[field], CRASH_BOUNDS[field]) ?? null;
  }
  return Object.keys(overrides).length > 0 ? overrides : undefined;
}

// --- Network mode (SPEC-0017 D3 to D5) ---------------------------------------

/** Why a node does not offer a mode. */
export type ModeRefusal =
  | "no_permission"
  | "node_unknown"
  | "node_outdated"
  | "rootless"
  | "no_macvlan_pool"
  | "host_not_allowed"
  | "no_custom_network";

export interface ModeOptions {
  offered: NetworkMode[];
  refused: { mode: NetworkMode; reason: ModeRefusal }[];
}

/**
 * The modes `node` allows and why it does not allow the others. `node` is
 * undefined while none is chosen or the viewer may not read it: only the modes
 * whose consent the panel cannot show are left out then. `current` always
 * stays in the list, so that a stored mode is never shown as another one.
 */
export function networkModes({
  node,
  mayAllocate,
  current,
}: {
  node: Node | undefined;
  /** `admin.servers.allocations`, which host and custom need in addition (S-01). */
  mayAllocate: boolean;
  current?: NetworkMode | undefined;
}): ModeOptions {
  const rootless = node?.docker_mode === "rootless";
  const refusal = (mode: NetworkMode): ModeRefusal | undefined => {
    if (mode === "bridge") return undefined;
    if (mode === "macvlan") {
      if (rootless) return "rootless";
      return node?.settings !== undefined && node.settings.macvlan == null
        ? "no_macvlan_pool"
        : undefined;
    }
    if (!mayAllocate) return "no_permission";
    if (node === undefined) return "node_unknown";
    if (rootless) return "rootless";
    if (mode === "host") {
      if (node.host_network_allowed == null) return "node_outdated";
      return node.host_network_allowed ? undefined : "host_not_allowed";
    }
    if (node.custom_networks == null) return "node_outdated";
    return node.custom_networks.length > 0 ? undefined : "no_custom_network";
  };
  const modes: readonly NetworkMode[] = ["bridge", "macvlan", "host", "custom"];
  const options: ModeOptions = { offered: [], refused: [] };
  for (const mode of modes) {
    const reason = refusal(mode);
    if (reason === undefined || mode === current) options.offered.push(mode);
    else options.refused.push({ mode, reason });
  }
  return options;
}

/**
 * Why a server in `mode` on `node` cannot force its outgoing IP: a rootless
 * Docker has no such address in any mode, and with root only bridge has one.
 * What is not known does not refuse it; the panel checks it again.
 */
export function forcedIpRefusal(
  mode: NetworkMode | undefined,
  node: Node | undefined,
): "rootless" | "mode" | undefined {
  if (node?.docker_mode === "rootless") return "rootless";
  return mode === undefined || mode === "bridge" ? undefined : "mode";
}

/** A mode with an address of its own on the LAN: it uses no host port of the node. */
export function hasOwnAddress(
  mode: NetworkMode,
  network: string | null | undefined,
  networks: readonly NodeCustomNetwork[] | null | undefined,
): boolean {
  if (mode === "macvlan") return true;
  if (mode !== "custom") return false;
  const driver = networks?.find((candidate) => candidate.name === network)?.driver;
  return driver === "macvlan" || driver === "ipvlan";
}

// --- Port ranges of an automatic placement (SPEC-0017 D8) --------------------

export const MAX_PORT_RANGES = 16;
