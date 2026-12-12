// The dominance rule of the admin user actions (SPEC-0010 D25, D52), as far
// as the page can see it, so an action the panel would refuse is explained
// before the sudo confirmation (TASK-0490). It mirrors `dominates` in
// internal/panel/auth/dominance.go. The panel stays authoritative (S-01):
// this only answers "refused" when the visible data proves it. Everything
// the caller cannot see (roles without admin.roles.read, servers outside the
// caller's node scope, subuser access) leaves the action available, and a
// 403 target_not_dominated from the panel is still explained.
import { type Permission, permissions } from "@halvo/permissions";
import type { AdminUser } from "@/features/admin-users/user-queries";
import type { AdminGrants } from "@/lib/admin-grants";
import type { Schemas } from "@/lib/api";

type Scope = { all: boolean; node_ids: readonly string[] };

const NONE: Scope = { all: false, node_ids: [] };

/** `held` covers every node `wanted` covers (NodeScope.Covers). */
function covers(held: Scope, wanted: Scope): boolean {
  if (held.all) return true;
  if (wanted.all) return false;
  return wanted.node_ids.every((node) => held.node_ids.includes(node));
}

function scopeOf(grants: AdminGrants, key: string): Scope {
  if (grants.root) return { all: true, node_ids: [] };
  return grants.grants.find((grant) => grant.permission === key)?.scope ?? NONE;
}

/** The catalog keys of `keys` with their implications, transitively (permissions.Expand). */
function expand(keys: readonly string[]): Permission[] {
  const out = new Set<Permission>();
  const queue = keys.filter((key): key is Permission => Object.hasOwn(permissions, key));
  while (queue.length > 0) {
    const key = queue.pop() as Permission;
    if (out.has(key)) continue;
    out.add(key);
    queue.push(...permissions[key].implies);
  }
  return [...out];
}

export interface DominanceInput {
  /** The actor's effective grants (GET /api/client/account/admin-grants); undefined while unknown. */
  actor: AdminGrants | undefined;
  target: AdminUser;
  /** Every role of the instance; undefined when the caller cannot read them. */
  roles: readonly Schemas["Role"][] | undefined;
  /** The nodes of the target's servers the caller can see; undefined when unknown. */
  serverNodes: readonly string[] | undefined;
  /** The admin server key of the mutated class (D52), e.g. admin.servers.delete. */
  serverKey: Permission;
}

/**
 * True when the visible data proves that the panel refuses the action with
 * 403 target_not_dominated: a root target and an actor who is not root, a
 * role grant of the target outside the actor's node scope, or a visible
 * server of the target on a node where the actor lacks admin.servers.read or
 * `serverKey`. The actor is a human session, so a root actor dominates.
 */
export function provablyNotDominated({
  actor,
  target,
  roles,
  serverNodes,
  serverKey,
}: DominanceInput): boolean {
  if (actor === undefined) return false;
  if (target.root_admin) return !actor.root;
  if (actor.root) return false;
  for (const ref of target.roles) {
    const role = roles?.find((candidate) => candidate.id === ref.id);
    if (role === undefined) continue;
    for (const key of expand(role.permissions)) {
      if (permissions[key].scope !== "admin") continue;
      if (!covers(scopeOf(actor, key), role.nodes)) return true;
    }
  }
  for (const node of serverNodes ?? []) {
    if (!covers(scopeOf(actor, "admin.servers.read"), { all: false, node_ids: [node] })) {
      return true;
    }
    if (!covers(scopeOf(actor, serverKey), { all: false, node_ids: [node] })) return true;
  }
  return false;
}
