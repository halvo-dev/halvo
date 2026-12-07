import { createFileRoute } from "@tanstack/react-router";
import { AccountApiKeysPage } from "@/features/account/api-keys-page";

export const Route = createFileRoute("/_app/account/api-keys")({
  component: AccountApiKeysPage,
});
