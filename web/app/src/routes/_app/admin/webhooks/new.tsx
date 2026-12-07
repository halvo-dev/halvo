import { createFileRoute } from "@tanstack/react-router";
import { NewGlobalWebhookPage } from "@/features/webhooks/webhook-pages";

export const Route = createFileRoute("/_app/admin/webhooks/new")({
  component: NewGlobalWebhookPage,
});
