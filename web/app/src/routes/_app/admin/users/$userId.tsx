import { createFileRoute } from "@tanstack/react-router";
import { AdminUserPage } from "@/features/admin-users/user-page";

export const Route = createFileRoute("/_app/admin/users/$userId")({
  component: function AdminUserRoute() {
    const { userId } = Route.useParams();
    return <AdminUserPage key={userId} userId={userId} />;
  },
});
