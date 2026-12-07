import { createFileRoute } from "@tanstack/react-router";
import { EmailConfirmPage } from "@/features/account/email-confirm-page";

// Outside `_app`: the mail link works with or without a session (SPEC-0009 D46, D63).
export const Route = createFileRoute("/account/email/confirm")({
  component: EmailConfirmPage,
});
