import { createFileRoute, redirect } from "@tanstack/react-router";
import { ADMIN_TAB_TARGETS, ENTRY_SERVER_TABS, parseEntryTab } from "@/routes/-entry-search";

// TASK-0435 (AC-01): one server page. The former admin view of a server is
// part of `/servers/$serverId/*` now; old links (and `?tab=`) land on the tab
// that holds the same sections.
export const Route = createFileRoute("/_app/admin/servers/$serverId")({
  validateSearch: (
    search: Record<string, unknown>,
  ): { tab?: (typeof ENTRY_SERVER_TABS)[number] } => {
    const tab = parseEntryTab(ENTRY_SERVER_TABS, search.tab);
    return tab === undefined ? {} : { tab };
  },
  beforeLoad: ({ params, search }) => {
    const target = ADMIN_TAB_TARGETS[search.tab ?? "overview"];
    throw redirect({
      to: target.to,
      params: { serverId: params.serverId },
      hash: target.hash,
      replace: true,
    });
  },
});
