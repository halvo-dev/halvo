import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { ServerWebhookPage } from "@/features/webhooks/webhook-pages";
import { parseDeliverySearch } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/servers/$serverId/webhooks/$webhookId")({
  validateSearch: parseDeliverySearch,
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function ServerWebhookRoute() {
    const { serverId, webhookId } = Route.useParams();
    // A new ID remounts the page, so no draft or shown secret carries over.
    return (
      <ServerWebhookPage
        key={`${serverId}/${webhookId}`}
        serverId={serverId}
        webhookId={webhookId}
      />
    );
  },
});
