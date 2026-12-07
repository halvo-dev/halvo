import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { ServerWebhooksPage } from "@/features/webhooks/webhook-pages";

export const Route = createFileRoute("/_app/servers/$serverId/webhooks/")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function ServerWebhooksRoute() {
    const { serverId } = Route.useParams();
    return <ServerWebhooksPage serverId={serverId} />;
  },
});
