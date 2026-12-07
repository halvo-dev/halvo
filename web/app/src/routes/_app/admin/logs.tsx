import { createFileRoute } from "@tanstack/react-router";
import { LogsPage } from "@/features/admin-logs/logs-page";
import { parseLogSearch } from "@/routes/-entry-search";

export const Route = createFileRoute("/_app/admin/logs")({
  validateSearch: parseLogSearch,
  component: LogsPage,
});
