import { createFileRoute } from "@tanstack/react-router";
import { IdentityProvidersPage } from "@/features/identity-providers/idp-pages";

export const Route = createFileRoute("/_app/admin/identity-providers/")({
  component: IdentityProvidersPage,
});
