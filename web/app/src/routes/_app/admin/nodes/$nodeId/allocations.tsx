import { createFileRoute } from "@tanstack/react-router";
import { NO_FILTER, type NodeAllocationFilter } from "@/features/admin-servers/admin-queries";
import { NodeAllocationsPage } from "@/features/allocations/node-allocations-page";

/** The list filter is part of the URL (deep links, reload). */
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

export const Route = createFileRoute("/_app/admin/nodes/$nodeId/allocations")({
  validateSearch: validateAllocationFilter,
  component: function NodeAllocationsRoute() {
    const { nodeId } = Route.useParams();
    const search = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <NodeAllocationsPage
        nodeId={nodeId}
        filter={{ ...NO_FILTER, ...search }}
        onFilter={(next) => void navigate({ search: validateAllocationFilter({ ...next }) })}
      />
    );
  },
});
