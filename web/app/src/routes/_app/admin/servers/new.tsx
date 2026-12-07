import { createFileRoute } from "@tanstack/react-router";
import { CreateServerPage } from "@/features/servers/create-server-page";

const BACKUP_ID = /^bkp_[0-9a-z]{26}$/;

/** `?from_backup=` (SPEC-0006 D45) pre-fills the form from a backup. */
export const Route = createFileRoute("/_app/admin/servers/new")({
  validateSearch: (search: Record<string, unknown>): { from_backup?: string } =>
    typeof search.from_backup === "string" && BACKUP_ID.test(search.from_backup)
      ? { from_backup: search.from_backup }
      : {},
  component: function CreateServerRoute() {
    const { from_backup } = Route.useSearch();
    return <CreateServerPage fromBackupId={from_backup} />;
  },
});
