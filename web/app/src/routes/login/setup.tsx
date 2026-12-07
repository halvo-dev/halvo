import { createFileRoute } from "@tanstack/react-router";
import { FirstFactorSetupPage } from "@/features/auth/first-factor-setup-page";
import { nextSearch } from "@/features/auth/step-search";

export const Route = createFileRoute("/login/setup")({
  validateSearch: nextSearch,
  component: function SetupRoute() {
    const { next } = Route.useSearch();
    return <FirstFactorSetupPage next={next} />;
  },
});
