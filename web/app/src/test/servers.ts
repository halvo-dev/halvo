// Serves servers through the SPEC-0005 admin list (GET /api/application/servers,
// D22) and the client read of each one, as the node page and the Velocity
// backend picker read them.
import type { AdminServerListItem, Server } from "@/lib/api";
import { json, onGet, problem } from "@/mocks/http";
import { server as network } from "@/test/msw";

export function toListItem(server: Server): AdminServerListItem {
  return {
    id: server.id,
    name: server.name,
    node_id: server.node_id,
    owner_id: server.owner_id,
    external_id: null,
    primary_allocation: server.primary_allocation ?? null,
    runtime_state: server.runtime_state,
    suspended: server.suspended ?? false,
    deletion_state: null,
  };
}

/** `pageSize` splits the list into cursor pages ("1", "2", …). */
export function serveAdminServers(
  servers: Server[],
  { pageSize, items }: { pageSize?: number; items?: AdminServerListItem[] } = {},
) {
  const list = items ?? servers.map(toListItem);
  network.use(
    onGet("/api/application/servers", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const nodeId = params.get("node_id");
      const query = params.get("query")?.toLowerCase() ?? "";
      const matching = list.filter(
        (item) =>
          (nodeId === null || item.node_id === nodeId) &&
          (query === "" ||
            item.name.toLowerCase().includes(query) ||
            item.id.startsWith(query) ||
            (item.external_id ?? "").toLowerCase() === query),
      );
      const size = pageSize ?? matching.length;
      const start = Number(params.get("cursor") ?? "0");
      const end = start + Math.max(1, size);
      return json({
        data: matching.slice(start, end),
        next_cursor: end < matching.length ? String(end) : null,
      });
    }),
    onGet("/api/client/servers/{server_id}", ({ params }) => {
      const found = servers.find((candidate) => candidate.id === params.server_id);
      return found === undefined ? problem("not_found") : json(found);
    }),
  );
}
