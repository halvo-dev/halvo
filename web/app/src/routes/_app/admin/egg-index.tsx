import { createFileRoute } from "@tanstack/react-router";
import { EggIndexPage } from "@/features/egg-index/egg-index-page";

export const Route = createFileRoute("/_app/admin/egg-index")({
  component: EggIndexPage,
});
