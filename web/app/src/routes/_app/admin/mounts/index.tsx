import { createFileRoute } from "@tanstack/react-router";
import { MountsPage } from "@/features/mounts/mount-pages";

export const Route = createFileRoute("/_app/admin/mounts/")({
  component: MountsPage,
});
