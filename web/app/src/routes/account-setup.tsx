import { createFileRoute } from "@tanstack/react-router";
import { AccountSetupPage } from "@/features/auth/account-setup-page";

// The token is read once from the URL by the page and removed from it (T-B07);
// it is deliberately not part of the route's search schema.
export const Route = createFileRoute("/account-setup")({
  component: AccountSetupPage,
});
