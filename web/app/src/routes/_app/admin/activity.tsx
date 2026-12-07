import { createFileRoute } from "@tanstack/react-router";
import { parseAdminActivitySearch } from "@/features/activity/activity-search";
import {
  AdminActivityPage,
  validateAdminActivityFilters,
} from "@/features/activity/admin-activity-page";

export const Route = createFileRoute("/_app/admin/activity")({
  // Shape only, so the entry chunk holds no page code or catalog (WEB-10);
  // the page keeps only catalog events.
  validateSearch: parseAdminActivitySearch,
  component: function AdminActivityRoute() {
    // The root route passes unknown search keys through; only validated ones are used.
    const filters = validateAdminActivityFilters(Route.useSearch());
    const navigate = Route.useNavigate();
    return (
      <AdminActivityPage
        filters={filters}
        onFilters={(next) => void navigate({ search: next, replace: true })}
      />
    );
  },
});
