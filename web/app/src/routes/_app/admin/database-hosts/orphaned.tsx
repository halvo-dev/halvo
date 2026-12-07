import { createFileRoute } from "@tanstack/react-router";
import { OrphanedDatabasesPage } from "@/features/databases/orphaned-databases-page";

export const Route = createFileRoute("/_app/admin/database-hosts/orphaned")({
  component: OrphanedDatabasesPage,
});
