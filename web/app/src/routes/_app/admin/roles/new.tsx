import { createFileRoute } from "@tanstack/react-router";
import { NewRolePage } from "@/features/admin-roles/role-pages";

export const Route = createFileRoute("/_app/admin/roles/new")({
  component: NewRolePage,
});
