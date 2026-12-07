import { createFileRoute } from "@tanstack/react-router";
import type { SuspiciousFilters } from "@/features/backups/backup-model";
import { SuspiciousPage } from "@/features/backups/suspicious-page";

const NODE_ID = /^node_[0-9a-z]{26}$/;

export const Route = createFileRoute("/_app/admin/backups/suspicious")({
  validateSearch: (search: Record<string, unknown>): SuspiciousFilters => {
    const filters: SuspiciousFilters = {};
    if (search.kind === "snapshot" || search.kind === "path") filters.kind = search.kind;
    if (typeof search.node_id === "string" && NODE_ID.test(search.node_id)) {
      filters.node_id = search.node_id;
    }
    return filters;
  },
  component: function SuspiciousRoute() {
    const filters = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <SuspiciousPage
        filters={filters}
        onFilters={(next) => void navigate({ search: next, replace: true })}
      />
    );
  },
});
