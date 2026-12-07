import { createFileRoute } from "@tanstack/react-router";
import { EditIdentityProviderPage } from "@/features/identity-providers/idp-pages";

export const Route = createFileRoute("/_app/admin/identity-providers/$idpId")({
  component: function EditIdentityProviderRoute() {
    const { idpId } = Route.useParams();
    return <EditIdentityProviderPage idpId={idpId} />;
  },
});
