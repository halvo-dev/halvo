import { createFileRoute } from "@tanstack/react-router";
import { NewIdentityProviderPage } from "@/features/identity-providers/idp-pages";

export const Route = createFileRoute("/_app/admin/identity-providers/new")({
  component: NewIdentityProviderPage,
});
