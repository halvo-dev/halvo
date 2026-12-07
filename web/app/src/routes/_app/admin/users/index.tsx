import { createFileRoute } from "@tanstack/react-router";
import { UsersPage } from "@/features/admin-users/user-list-pages";
import { validateUserSearch } from "@/features/admin-users/user-queries";

export const Route = createFileRoute("/_app/admin/users/")({
  validateSearch: validateUserSearch,
  component: function AdminUsersRoute() {
    const search = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <UsersPage
        search={search}
        onSearch={(next) => void navigate({ search: next, replace: true, resetScroll: false })}
      />
    );
  },
});
