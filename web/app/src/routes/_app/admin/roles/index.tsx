import { createFileRoute } from "@tanstack/react-router";
import { RolesPage } from "@/features/admin-roles/role-pages";

export const Route = createFileRoute("/_app/admin/roles/")({
  component: RolesPage,
});
