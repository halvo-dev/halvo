import { createFileRoute } from "@tanstack/react-router";
import { ServerDatabasesPage } from "@/features/databases/server-databases-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/databases")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function DatabasesPageRoute() {
    const { serverId } = Route.useParams();
    return <ServerDatabasesPage serverId={serverId} />;
  },
});
