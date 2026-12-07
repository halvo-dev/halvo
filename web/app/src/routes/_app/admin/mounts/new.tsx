import { createFileRoute } from "@tanstack/react-router";
import { NewMountPage } from "@/features/mounts/mount-pages";

export const Route = createFileRoute("/_app/admin/mounts/new")({
  component: NewMountPage,
});
