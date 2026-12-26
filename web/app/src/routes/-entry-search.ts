// Critical route matching must not import feature UI (Task: TASK-0437 AC-01).
// Keep these in sync with the feature validators until they can share a
// UI-free feature module; -entry-search.test.ts checks their equivalence.
import type { LogSearch } from "@/features/admin-logs/logs-page";
import type { NodeAllocationFilter } from "@/features/admin-servers/admin-queries";
import type { AdminServerTab } from "@/features/eggs/admin-server-page";
import type { EggEditorTab } from "@/features/eggs/egg-editor";
import type { NodeTab } from "@/features/nodes/node-page";

export const ENTRY_NODE_TABS = [
  "overview",
  "ports",
  "servers",
  "settings",
] as const satisfies readonly NodeTab[];
export const ENTRY_SERVER_TABS = [
  "overview",
  "startup",
  "ports",
  "databases",
  "backups",
  "lifecycle",
] as const satisfies readonly AdminServerTab[];
/**
 * TASK-0435 (AC-01): where an old `/admin/servers/$serverId?tab=` link lands on
 * the merged server page; the hash is the admin section's anchor.
 */
export const ADMIN_TAB_TARGETS = {
  overview: { to: "/servers/$serverId/settings", hash: "server-admin" },
  startup: { to: "/servers/$serverId/startup", hash: "server-startup" },
  ports: { to: "/servers/$serverId/network", hash: "server-ports" },
  databases: { to: "/servers/$serverId/databases", hash: "server-databases" },
  backups: { to: "/servers/$serverId/backups", hash: "server-backups" },
  lifecycle: { to: "/servers/$serverId/settings", hash: "server-lifecycle" },
} as const satisfies Record<AdminServerTab, { to: string; hash: string }>;

export const ENTRY_EGG_TABS = [
  "general",
  "startup",
  "variables",
  "install",
  "files",
] as const satisfies readonly EggEditorTab[];

export function parseEntryTab<K extends string>(ids: readonly K[], value: unknown): K | undefined {
  return ids.find((id) => id === value);
}

export function parseNodesSearch(search: Record<string, unknown>): { tags?: string | undefined } {
  if (typeof search.tags !== "string") return {};
  const tags = [...new Set(search.tags.split(",").map((tag) => tag.trim()))]
    .filter((tag) => tag !== "")
    .slice(0, 16);
  return tags.length > 0 ? { tags: tags.join(",") } : {};
}

/** The filter of a node's ports (deep links, reload). */
export function validateAllocationFilter(
  search: Record<string, unknown>,
): Partial<NodeAllocationFilter> {
  const out: Partial<NodeAllocationFilter> = {};
  if (typeof search.ip === "string" && search.ip !== "") out.ip = search.ip;
  if (
    (typeof search.port === "string" || typeof search.port === "number") &&
    String(search.port) !== ""
  ) {
    out.port = String(search.port);
  }
  if (search.assigned === "free" || search.assigned === "assigned") out.assigned = search.assigned;
  return out;
}

export function parseLogSearch(search: Record<string, unknown>): LogSearch {
  const out: LogSearch = {};
  if (typeof search.day === "string" && /^\d{4}-\d{2}-\d{2}$/.test(search.day)) {
    out.day = search.day;
  }
  const level = (["debug", "info", "warn", "error"] as const).find(
    (value) => value === search.level,
  );
  if (level !== undefined) out.level = level;
  if (search.errors === true || search.errors === "true") out.errors = true;
  if (typeof search.q === "string" && search.q !== "") out.q = search.q;
  return out;
}

export function parseDeliverySearch(search: Record<string, unknown>): {
  deliveries?: "failed" | "open" | "sent" | undefined;
} {
  const deliveries = (["failed", "open", "sent"] as const).find(
    (value) => value === search.deliveries,
  );
  return deliveries === undefined ? {} : { deliveries };
}
