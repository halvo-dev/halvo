import { createFileRoute } from "@tanstack/react-router";
import { EggListPage } from "@/features/eggs/egg-list-page";

export const Route = createFileRoute("/_app/admin/eggs/")({
  component: EggListPage,
});
