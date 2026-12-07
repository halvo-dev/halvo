import { createFileRoute } from "@tanstack/react-router";
import { AccountActivityPage } from "@/features/account/account-activity-page";

export const Route = createFileRoute("/_app/account/activity")({
  component: AccountActivityPage,
});
