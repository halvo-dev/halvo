import { createFileRoute } from "@tanstack/react-router";
import { NodesPage } from "@/features/nodes/nodes-page";
import { parseNodesSearch } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/nodes/")({
  validateSearch: parseNodesSearch,
  component: NodesPage,
});
