import { createFileRoute } from "@tanstack/react-router";
import { ServerMountsPage } from "@/features/mounts/server-mounts-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/mounts")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function ServerMountsRoute() {
    const { serverId } = Route.useParams();
    return <ServerMountsPage serverId={serverId} />;
  },
});
