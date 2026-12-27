// TASK-0597: the node of a server, for its defaults and what it allows.
import { useQuery } from "@tanstack/react-query";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import type { Node, Server } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** Undefined while it loads and for a viewer without admin.nodes.read. */
export function useServerNode(server: Server): Node | undefined {
  const user = useCurrentUser();
  const node = useQuery({
    ...nodeQueryOptions(server.node_id),
    enabled: canPerform(user, "admin.nodes.read", server),
  });
  return node.data;
}
