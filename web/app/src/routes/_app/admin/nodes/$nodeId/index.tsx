import { createFileRoute, redirect } from "@tanstack/react-router";
import type { NodeTab } from "@/features/nodes/node-page";
import { ENTRY_NODE_TABS, parseEntryTab } from "@/routes/-entry-search";

/** The other tabs of the node page (route.tsx). */
export const Route = createFileRoute("/_app/admin/nodes/$nodeId/")({
  // TASK-0304: the selected tab is part of the URL, so every tab can be linked.
  validateSearch: (search: Record<string, unknown>): { tab?: NodeTab } => {
    const tab = parseEntryTab(ENTRY_NODE_TABS, search.tab);
    return tab === undefined ? {} : { tab };
  },
  // The ports have their own address; an old `?tab=ports` link goes there with
  // the rest of its search. `replace`: Back does not return to the old address.
  beforeLoad: ({ params, search, location }) => {
    if (search.tab !== "ports") return;
    const { tab: _tab, ...rest } = location.search as Record<string, unknown>;
    throw redirect({
      to: "/admin/nodes/$nodeId/allocations",
      params: { nodeId: params.nodeId },
      search: rest,
      replace: true,
    });
  },
});
