import { createFileRoute } from "@tanstack/react-router";
import { AdminBackupsPage } from "@/features/backups/admin-backups-page";
import type { AdminBackupFilters } from "@/features/backups/backup-model";

const STATES = ["pending", "running", "succeeded", "failed", "uncertain"] as const;
const ID = /^[a-z]+_[0-9a-z]{26}$/;

/** The filters are part of the URL, so a filtered list can be linked (e.g. from a server). */
export function validateBackupFilters(search: Record<string, unknown>): AdminBackupFilters {
  const filters: AdminBackupFilters = {};
  for (const key of ["server_id", "node_id", "target_id"] as const) {
    const value = search[key];
    if (typeof value === "string" && ID.test(value)) filters[key] = value;
  }
  const state = STATES.find((candidate) => candidate === search.state);
  if (state !== undefined) filters.state = state;
  if (search.orphaned === true || search.orphaned === "true") filters.orphaned = true;
  if (search.orphaned === false || search.orphaned === "false") filters.orphaned = false;
  return filters;
}

export const Route = createFileRoute("/_app/admin/backups/")({
  validateSearch: validateBackupFilters,
  component: function AdminBackupsRoute() {
    const filters = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <AdminBackupsPage
        filters={filters}
        onFilters={(next) => void navigate({ search: next, replace: true })}
      />
    );
  },
});
