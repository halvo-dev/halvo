import { createFileRoute } from "@tanstack/react-router";
import { MailSettingsPage } from "@/features/admin-settings/settings-pages";

export const Route = createFileRoute("/_app/admin/settings/mail")({
  component: MailSettingsPage,
});
