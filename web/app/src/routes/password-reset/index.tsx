import { createFileRoute } from "@tanstack/react-router";
import { PasswordResetRequestPage } from "@/features/auth/password-reset-request-page";

export const Route = createFileRoute("/password-reset/")({
  component: PasswordResetRequestPage,
});
