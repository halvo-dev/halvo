import { createFileRoute } from "@tanstack/react-router";
import { AdminServerListPage } from "@/features/admin-servers/admin-server-list-page";
import {
  compactAdminServerSearch,
  validateAdminServerSearch,
} from "@/features/admin-servers/admin-server-search";

/**
 * The search and the filters (owner, audit J-13; node, egg and state,
 * TASK-0321) are part of the URL, so a result can be linked and survives a
 * reload; a malformed value is dropped.
 */
export const Route = createFileRoute("/_app/admin/servers/")({
  validateSearch: validateAdminServerSearch,
  component: function AdminServersRoute() {
    const search = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <AdminServerListPage
        search={search}
        onSearch={(next) =>
          void navigate({
            search: compactAdminServerSearch(next),
            replace: true,
            resetScroll: false,
          })
        }
      />
    );
  },
});
