import { createFileRoute } from "@tanstack/react-router";
import { GlobalWebhooksPage } from "@/features/webhooks/webhook-pages";

export const Route = createFileRoute("/_app/admin/webhooks/")({
  component: GlobalWebhooksPage,
});
