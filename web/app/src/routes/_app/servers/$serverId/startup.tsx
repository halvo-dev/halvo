import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { StartupPage } from "@/features/startup/startup-page";

export const Route = createFileRoute("/_app/servers/$serverId/startup")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function StartupPageRoute() {
    const { serverId } = Route.useParams();
    return <StartupPage serverId={serverId} />;
  },
});
