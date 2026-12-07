import { createFileRoute } from "@tanstack/react-router";
import { LoginPage } from "@/features/auth/login-page";
import { nextSearch } from "@/features/auth/step-search";

export const Route = createFileRoute("/login/")({
  // `next` is kept as given and only used after `safeNext` accepted it.
  validateSearch: nextSearch,
  component: function LoginRoute() {
    const { next } = Route.useSearch();
    return <LoginPage next={next} />;
  },
});
