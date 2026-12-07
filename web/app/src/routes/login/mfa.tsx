import { createFileRoute } from "@tanstack/react-router";
import { MfaPage } from "@/features/auth/mfa-page";
import { nextSearch } from "@/features/auth/step-search";

export const Route = createFileRoute("/login/mfa")({
  validateSearch: nextSearch,
  component: function MfaRoute() {
    const { next } = Route.useSearch();
    return <MfaPage next={next} />;
  },
});
