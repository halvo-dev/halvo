import { createFileRoute } from "@tanstack/react-router";
import { GeneralSettingsPage } from "@/features/admin-settings/settings-pages";

export const Route = createFileRoute("/_app/admin/settings/")({
  component: GeneralSettingsPage,
});
