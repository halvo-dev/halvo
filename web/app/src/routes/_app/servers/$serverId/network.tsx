import { createFileRoute } from "@tanstack/react-router";
import { NetworkPage } from "@/features/network/network-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/network")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function NetworkPageRoute() {
    const { serverId } = Route.useParams();
    return <NetworkPage serverId={serverId} />;
  },
});
