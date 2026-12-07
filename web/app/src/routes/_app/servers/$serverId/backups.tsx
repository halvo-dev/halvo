import { createFileRoute } from "@tanstack/react-router";
import { ServerBackupsPage } from "@/features/backups/server-backups-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/backups")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function BackupsPageRoute() {
    const { serverId } = Route.useParams();
    return <ServerBackupsPage serverId={serverId} />;
  },
});
