import { createFileRoute } from "@tanstack/react-router";
import { ApplicationApiKeysPage } from "@/features/account/api-keys-page";

export const Route = createFileRoute("/_app/admin/api-keys")({
  component: ApplicationApiKeysPage,
});
