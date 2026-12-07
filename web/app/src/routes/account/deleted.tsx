import { createFileRoute } from "@tanstack/react-router";
import { AccountDeletedPage } from "@/features/account/email-confirm-page";

// Outside `_app`: the session no longer exists after the deletion (SPEC-0009 D26).
export const Route = createFileRoute("/account/deleted")({
  component: AccountDeletedPage,
});
