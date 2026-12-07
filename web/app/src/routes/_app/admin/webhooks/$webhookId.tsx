import { createFileRoute } from "@tanstack/react-router";
import { GlobalWebhookPage } from "@/features/webhooks/webhook-pages";
import { parseDeliverySearch } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/webhooks/$webhookId")({
  validateSearch: parseDeliverySearch,
  component: function GlobalWebhookRoute() {
    const { webhookId } = Route.useParams();
    // A new ID remounts the page, so no draft or shown secret carries over.
    return <GlobalWebhookPage key={webhookId} webhookId={webhookId} />;
  },
});
