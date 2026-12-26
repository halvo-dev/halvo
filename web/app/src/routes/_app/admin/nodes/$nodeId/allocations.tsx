import { createFileRoute } from "@tanstack/react-router";
import { validateAllocationFilter } from "@/routes/-entry-search";

/** The "Ports" tab of the node page (route.tsx); the list filter is part of the URL. */
export const Route = createFileRoute("/_app/admin/nodes/$nodeId/allocations")({
  validateSearch: validateAllocationFilter,
});
