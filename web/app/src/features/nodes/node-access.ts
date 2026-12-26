// What the viewer may see and change on a node (S-01: the panel decides, this
// only keeps the page from offering what the panel refuses). The node page and
// its ports page are two addresses with one header (TASK-0640 Q2); each keeps
// its own check and the shared frame never asks for more than the open one.
// The contract asks for `admin.nodes.read` to see a node and its ports, for
// `admin.nodes.manage` to change them, and for the latter on every node to
// create a node or to issue an enrollment token (infra/http adminAll).
import type { CurrentUser } from "@/lib/permissions";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export interface NodeAccess {
  /** `/admin/nodes/$nodeId`: overview and settings. */
  node: boolean;
  /** `/admin/nodes/$nodeId/allocations`: the node's ports. */
  ports: boolean;
  /** The servers on the node: their list, or the power actions for all of them. */
  servers: boolean;
}

export function useNodeAccess(nodeId: string): NodeAccess {
  const user = useCurrentUser();
  const read = canPerform(user, "admin.nodes.read", { nodeId });
  return {
    node: read,
    ports: read,
    servers:
      canPerform(user, "admin.servers.read", { nodeId }) ||
      canPerform(user, "admin.nodes.power", { nodeId }),
  };
}

/** Whether the viewer may change this node: its settings, ports and maintenance mode. */
export function useMayManageNode(nodeId: string): boolean {
  return canPerform(useCurrentUser(), "admin.nodes.manage", { nodeId });
}

function managesEveryNode(user: CurrentUser | undefined): boolean {
  if (user === undefined) return false;
  if (user.root_admin || user.adminGrants?.root === true) return true;
  return (
    user.adminGrants?.grants.some(
      (grant) => grant.permission === "admin.nodes.manage" && grant.scope.all,
    ) ?? false
  );
}

/** Whether the viewer may add a node or issue an enrollment token. */
export function useMayEnrollNodes(): boolean {
  return managesEveryNode(useCurrentUser());
}
