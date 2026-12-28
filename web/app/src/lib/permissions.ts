import { type Permission, permissions } from "@halvo/permissions";
import { type AdminGrants, grantsHold } from "@/lib/admin-grants";
import type { Server, User } from "@/lib/api";

/** The signed-in user with the admin grants the panel computed (SPEC-0010 D53). */
export type CurrentUser = User & { adminGrants?: AdminGrants };

/** The node an admin action concerns (D4, D27): its node, or one of its servers' node. */
export interface NodeTarget {
  nodeId: string;
}

/**
 * Whether the UI should offer an action. This only HIDES things: the panel
 * decides every request and the UI still handles 403/404/409 (S-01, 05 §3).
 *
 * Admin scope (SPEC-0010 D4, D27, D53): the caller's effective admin grants
 * from `GET /api/client/account/admin-grants` (root holds everything). With a
 * `NodeTarget` (or a server, by its node) the key must be held on that node;
 * without one, on at least one node — a node-independent key (users, roles,
 * settings, …) is only ever held everywhere. A root admin (the session's
 * flag) holds everything; until the grants arrive nobody else is offered
 * admin actions. Server scope (SPEC-0005 D43, AC-52):
 * the caller's grant set on that server, `Server.effective_permissions`, as
 * the panel computes it (owner, subuser, root admin, suspension and deletion
 * rules of D15). `owner_id` never grants anything here once subusers exist.
 */
export function canPerform(
  user: CurrentUser | undefined,
  permission: Permission,
  target?: Server | NodeTarget,
): boolean {
  if (user === undefined) return false;
  if (permissions[permission].scope === "admin") {
    const nodeId =
      target === undefined ? undefined : "nodeId" in target ? target.nodeId : target.node_id;
    if (user.root_admin) return true;
    return user.adminGrants !== undefined && grantsHold(user.adminGrants, permission, nodeId);
  }
  if (target === undefined || "nodeId" in target) return false;
  return target.effective_permissions?.includes(permission) ?? false;
}

/**
 * Whether the user holds an admin permission on every node. Only then is a list
 * that the panel limits to the caller's nodes complete.
 */
export function holdsEverywhere(user: CurrentUser | undefined, permission: Permission): boolean {
  if (user === undefined) return false;
  if (user.root_admin || user.adminGrants?.root === true) return true;
  return (
    user.adminGrants?.grants.some((grant) => grant.permission === permission && grant.scope.all) ??
    false
  );
}

/** The order of the matrix groups; groups not named here follow in catalog order. */
const GROUP_ORDER = [
  "details",
  "console",
  "power",
  "files",
  "allocations",
  "startup",
  "settings",
  "subusers",
];

/** The server-scope permissions of the catalog, grouped by catalog group. */
export function serverPermissionGroups(): { group: string; keys: Permission[] }[] {
  const groups = new Map<string, Permission[]>();
  for (const description of Object.values(permissions)) {
    if (description.scope !== "server") continue;
    const keys = groups.get(description.group) ?? [];
    keys.push(description.key);
    groups.set(description.group, keys);
  }
  const rank = (group: string) => {
    const index = GROUP_ORDER.indexOf(group);
    return index === -1 ? GROUP_ORDER.length : index;
  };
  return [...groups]
    .map(([group, keys]) => ({ group, keys }))
    .sort((a, b) => rank(a.group) - rank(b.group));
}

/** Server-scope keys a subuser can be given (`subuser` in `grantable_to`, D14). */
export function isGrantableToSubuser(permission: Permission): boolean {
  const description = permissions[permission];
  return description.scope === "server" && description.grantableTo.includes("subuser");
}
