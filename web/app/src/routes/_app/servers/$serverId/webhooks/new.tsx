import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { NewServerWebhookPage } from "@/features/webhooks/webhook-pages";

export const Route = createFileRoute("/_app/servers/$serverId/webhooks/new")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function NewServerWebhookRoute() {
    const { serverId } = Route.useParams();
    return <NewServerWebhookPage key={serverId} serverId={serverId} />;
  },
});
