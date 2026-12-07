import { createFileRoute } from "@tanstack/react-router";
import { NodePage, type NodeTab } from "@/features/nodes/node-page";
import { ENTRY_NODE_TABS, parseEntryTab } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/nodes/$nodeId/")({
  // TASK-0304: the selected tab is part of the URL, so every tab can be linked.
  validateSearch: (search: Record<string, unknown>): { tab?: NodeTab } => {
    const tab = parseEntryTab(ENTRY_NODE_TABS, search.tab);
    return tab === undefined ? {} : { tab };
  },
  component: function NodeRoute() {
    const { nodeId } = Route.useParams();
    const { tab } = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <NodePage
        nodeId={nodeId}
        tab={tab}
        onTab={(next) =>
          void navigate({ search: next === "overview" ? {} : { tab: next }, replace: true })
        }
      />
    );
  },
});
