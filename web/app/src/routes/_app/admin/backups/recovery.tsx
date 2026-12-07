import { createFileRoute } from "@tanstack/react-router";
import { RecoveryPage } from "@/features/backups/recovery-page";

export const Route = createFileRoute("/_app/admin/backups/recovery")({
  component: RecoveryPage,
});
