import { createFileRoute } from "@tanstack/react-router";
import { RolePage } from "@/features/admin-roles/role-pages";

export const Route = createFileRoute("/_app/admin/roles/$roleId")({
  component: function RoleRoute() {
    const { roleId } = Route.useParams();
    return <RolePage key={roleId} roleId={roleId} />;
  },
});
