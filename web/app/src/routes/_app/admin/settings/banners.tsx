import { createFileRoute } from "@tanstack/react-router";
import { AdminBannersPage } from "@/features/notifications/admin-banners-page";

export const Route = createFileRoute("/_app/admin/settings/banners")({
  component: AdminBannersPage,
});
