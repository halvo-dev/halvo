import { createFileRoute, redirect } from "@tanstack/react-router";
import { takeSetupUrlToken } from "@/features/setup/setup-handover";
import { SetupPage } from "@/features/setup/setup-page";

// SPEC-0012 D20, D35, D45(7): the setup wizard. The handover token is taken
// from the fragment here, before the page renders or sends a request, and the
// address is replaced without fragment and query (T-B07). It is deliberately
// not part of the route's search schema.
export const Route = createFileRoute("/setup")({
  beforeLoad: ({ location }) => {
    const { strip } = takeSetupUrlToken(location.hash, location.searchStr);
    if (strip) throw redirect({ to: "/setup", replace: true });
  },
  component: SetupPage,
});
