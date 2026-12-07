// The admin role model of the role editor (SPEC-0010 D1–D5, D27, D30, D52;
// P-PERM-02). The catalog is the generated `@halvo/permissions`: admin-scope
// keys grantable to `admin_role`, grouped by catalog group, with the normative
// implications (`implies`, § Permission implications) and whether a key can be
// granted on a set of nodes (`nodeScoped`, D4). The panel checks everything
// again (grant rule D5, dominance D25/D52, S-01); this only shapes the form.
import { type Permission, permissions } from "@halvo/permissions";
import type { Schemas } from "@/lib/api";

export type Role = Schemas["Role"];
export type RoleCreate = Schemas["RoleCreate"];
export type RoleUpdate = Schemas["RoleUpdate"];
export type RoleNodeScope = Schemas["RoleNodeScope"];

/** Contract bounds (RoleCreate, D1, D24). */
export const ROLE_LIMITS = {
  name: 64,
  description: 1024,
  permissions: 64,
  nodes: 256,
  rolesPerUser: 20,
} as const;

/** Node-scoped groups first (they follow the node picker), then the instance-wide ones. */
const GROUP_ORDER = [
  "servers",
  "nodes",
  "backups",
  "users",
  "roles",
  "eggs",
  "backup_targets",
  "database_hosts",
  "webhooks",
  "api_keys",
  "settings",
  "health",
  "logs",
  "audit",
  "activity",
];

/** Read keys first within a group, then manage, then the fine-grained keys by name. */
function actionRank(action: string): number {
  if (action === "read") return 0;
  if (action === "manage") return 1;
  return 2;
}

/** Every admin-scope key a role can hold (`admin_role` in `grantable_to`). */
export function roleGrantable(): Permission[] {
  return Object.values(permissions)
    .filter(
      (description) =>
        description.scope === "admin" && description.grantableTo.includes("admin_role"),
    )
    .map((description) => description.key);
}

/** The grantable keys grouped by catalog group, in editor order. */
export function rolePermissionGroups(): { group: string; keys: Permission[] }[] {
  const groups = new Map<string, Permission[]>();
  for (const key of roleGrantable()) {
    const group = permissions[key].group;
    groups.set(group, [...(groups.get(group) ?? []), key]);
  }
  const rank = (group: string) => {
    const index = GROUP_ORDER.indexOf(group);
    return index === -1 ? GROUP_ORDER.length : index;
  };
  return [...groups]
    .map(([group, keys]) => ({
      group,
      keys: keys.sort(
        (a, b) =>
          actionRank(permissions[a].action) - actionRank(permissions[b].action) ||
          a.localeCompare(b),
      ),
    }))
    .sort((a, b) => rank(a.group) - rank(b.group) || a.group.localeCompare(b.group));
}

/**
 * The keys implied by `selected` (transitively), each with the selected keys
 * that imply it. A key that is itself selected is listed too, so the editor
 * can store only the keys that are not implied (Role.permissions never
 * repeats implied keys).
 */
export function impliedBy(selected: Iterable<Permission>): Map<Permission, Permission[]> {
  const result = new Map<Permission, Permission[]>();
  for (const source of selected) {
    const seen = new Set<Permission>();
    const queue = [...permissions[source].implies];
    while (queue.length > 0) {
      const key = queue.shift();
      if (key === undefined || seen.has(key) || key === source) continue;
      seen.add(key);
      result.set(key, [...(result.get(key) ?? []), source]);
      queue.push(...permissions[key].implies);
    }
  }
  return result;
}

/** The selection as it is stored: without keys another selected key implies, sorted. */
export function storedPermissions(selected: Iterable<Permission>): Permission[] {
  const keys = new Set(selected);
  const implied = impliedBy(keys);
  return [...keys].filter((key) => !implied.has(key)).sort();
}

/** Keys that a node-restricted role cannot hold (D4: node-independent resources). */
export function nodeIndependent(keys: Iterable<Permission>): Permission[] {
  return [...keys].filter((key) => !permissions[key].nodeScoped).sort();
}

/** Whether a stored key is a role key of this catalog (others are kept unchanged, never dropped). */
export function isKnownRoleKey(key: string): key is Permission {
  return Object.hasOwn(permissions, key) && roleGrantable().includes(key as Permission);
}

/**
 * D52 forward note (TASK-0090): user management keys only reach users the
 * holder dominates, server owners and subusers included. True when the
 * selection holds a user management key.
 */
export function needsDominanceHint(selected: Iterable<Permission>): boolean {
  const keys = [...selected];
  return keys.some((key) => key === "admin.users.manage" || key === "admin.users.setup");
}

/** Control characters other than none (the contract pattern `^[^\x00-\x1f\x7f]*$`). */
export function hasNameControl(name: string): boolean {
  // biome-ignore lint/suspicious/noControlCharactersInRegex: the contract refuses exactly these.
  return /[\x00-\x1f\x7f]/.test(name);
}

export type RoleDraftProblem =
  | { field: "name"; kind: "empty" | "length" | "control" }
  | { field: "description"; kind: "length" | "control" }
  | { field: "permissions"; kind: "empty" | "count" }
  | { field: "nodes"; kind: "empty" | "count" | "independent" };

export interface RoleDraft {
  name: string;
  description: string;
  selected: ReadonlySet<Permission>;
  allNodes: boolean;
  nodeIds: ReadonlySet<string>;
  /** Stored keys this catalog does not know (a newer panel): kept as they are. */
  unknown: readonly string[];
}

/** Client-side checks from the contract; the panel checks the same and more (S-01). */
export function checkRoleDraft(draft: RoleDraft): RoleDraftProblem[] {
  const problems: RoleDraftProblem[] = [];
  const name = draft.name.trim();
  if (name === "") problems.push({ field: "name", kind: "empty" });
  else if ([...name].length > ROLE_LIMITS.name) problems.push({ field: "name", kind: "length" });
  else if (hasNameControl(name)) problems.push({ field: "name", kind: "control" });
  if ([...draft.description].length > ROLE_LIMITS.description) {
    problems.push({ field: "description", kind: "length" });
  } else if (draft.description.includes("\u0000")) {
    problems.push({ field: "description", kind: "control" });
  }
  const stored = [...storedPermissions(draft.selected), ...draft.unknown];
  if (stored.length === 0) problems.push({ field: "permissions", kind: "empty" });
  else if (stored.length > ROLE_LIMITS.permissions) {
    problems.push({ field: "permissions", kind: "count" });
  }
  if (!draft.allNodes) {
    if (draft.nodeIds.size === 0) problems.push({ field: "nodes", kind: "empty" });
    else if (draft.nodeIds.size > ROLE_LIMITS.nodes)
      problems.push({ field: "nodes", kind: "count" });
    if (nodeIndependent(draft.selected).length > 0) {
      problems.push({ field: "nodes", kind: "independent" });
    }
  }
  return problems;
}

/** The node scope of the draft as the contract wants it (all: true ⇒ no node IDs). */
export function draftScope(draft: RoleDraft): RoleNodeScope {
  return draft.allNodes
    ? { all: true, node_ids: [] }
    : { all: false, node_ids: [...draft.nodeIds].sort() };
}

/** The draft of an existing role (or an empty one). */
export function roleDraft(role?: Role): RoleDraft {
  return {
    name: role?.name ?? "",
    description: role?.description ?? "",
    selected: new Set((role?.permissions ?? []).filter(isKnownRoleKey)),
    allNodes: role?.nodes.all ?? true,
    nodeIds: new Set(role?.nodes.node_ids ?? []),
    unknown: (role?.permissions ?? []).filter((key) => !isKnownRoleKey(key)),
  };
}

/** The permissions to send: the stored known keys plus the unknown ones. */
export function draftPermissions(draft: RoleDraft): string[] {
  return [...storedPermissions(draft.selected), ...draft.unknown].sort();
}

/** Only the changed fields of an edit (RoleUpdate: absent fields stay). */
export function roleUpdate(role: Role, draft: RoleDraft): RoleUpdate {
  const update: RoleUpdate = {};
  const name = draft.name.trim();
  if (name !== role.name) update.name = name;
  if (draft.description !== role.description) update.description = draft.description;
  const stored = draftPermissions(draft);
  const before = draftPermissions(roleDraft(role));
  if (stored.join(",") !== before.join(",")) update.permissions = stored;
  const scope = draftScope(draft);
  const beforeScope = draftScope(roleDraft(role));
  if (
    scope.all !== beforeScope.all ||
    scope.node_ids.join(",") !== beforeScope.node_ids.join(",")
  ) {
    update.nodes = scope;
  }
  return update;
}
