import { createFileRoute } from "@tanstack/react-router";
import { NewUserPage } from "@/features/admin-users/user-list-pages";

export const Route = createFileRoute("/_app/admin/users/new")({
  component: NewUserPage,
});
