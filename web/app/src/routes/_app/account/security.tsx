import { createFileRoute } from "@tanstack/react-router";
import { AccountSecurityPage } from "@/features/account/security-page";

export const Route = createFileRoute("/_app/account/security")({
  component: AccountSecurityPage,
});
