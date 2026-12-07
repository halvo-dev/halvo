import { createFileRoute } from "@tanstack/react-router";
import { ServerPage } from "@/features/servers/server-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function ServerRoute() {
    const { serverId } = Route.useParams();
    return <ServerPage serverId={serverId} />;
  },
});
