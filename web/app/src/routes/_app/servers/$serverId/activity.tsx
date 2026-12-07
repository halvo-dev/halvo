import { createFileRoute } from "@tanstack/react-router";
import { parseServerActivitySearch } from "@/features/activity/activity-search";
import {
  ServerActivityPage,
  validateServerActivitySearch,
} from "@/features/activity/server-activity-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/activity")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  // Shape only, so the entry chunk holds no page code or catalog (WEB-10);
  // the page keeps only catalog events.
  validateSearch: parseServerActivitySearch,
  component: function ServerActivityRoute() {
    const { serverId } = Route.useParams();
    // The root route passes unknown search keys through; only validated ones are used.
    const search = validateServerActivitySearch(Route.useSearch());
    const navigate = Route.useNavigate();
    return (
      <ServerActivityPage
        serverId={serverId}
        search={search}
        onSearch={(next) => void navigate({ search: next, replace: true })}
      />
    );
  },
});
