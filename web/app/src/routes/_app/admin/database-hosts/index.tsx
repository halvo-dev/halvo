import { createFileRoute } from "@tanstack/react-router";
import { DatabaseHostsPage } from "@/features/databases/database-hosts-page";

export const Route = createFileRoute("/_app/admin/database-hosts/")({
  component: DatabaseHostsPage,
});
