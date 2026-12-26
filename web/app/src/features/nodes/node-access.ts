// Which parts of a node's pages the viewer may open. The node page and its
// ports page are two addresses with one header (TASK-0640 Q2), and each keeps
// its own check: the shared frame never asks for more than the open page needs.
// Today the panel knows one permission for both (`admin.nodes.manage`).
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export interface NodeAccess {
  /** `/admin/nodes/$nodeId`: overview, servers and settings. */
  node: boolean;
  /** `/admin/nodes/$nodeId/allocations`: the node's ports. */
  ports: boolean;
}

export function useNodeAccess(nodeId: string): NodeAccess {
  const user = useCurrentUser();
  return {
    node: canPerform(user, "admin.nodes.manage", { nodeId }),
    ports: canPerform(user, "admin.nodes.manage", { nodeId }),
  };
}
