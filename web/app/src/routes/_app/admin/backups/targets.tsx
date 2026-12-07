import { createFileRoute } from "@tanstack/react-router";
import { BackupTargetsPage } from "@/features/backups/backup-targets-page";

export const Route = createFileRoute("/_app/admin/backups/targets")({
  component: BackupTargetsPage,
});
