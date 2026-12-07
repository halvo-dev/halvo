import type { QueryClient } from "@tanstack/react-query";
import type { AnyRouter } from "@tanstack/react-router";
import { setMfaRequiredHandler, setUnauthorizedHandler } from "@/lib/api";
import { SIGN_IN_STEP_PATHS } from "@/lib/redirect";

/**
 * A 401 from any panel call (session missing or expired) clears every cached
 * query and sends the user to `/login?next=<current route>` (AC-45, 05 §3).
 * A 403 `mfa_required` (SPEC-0009 D90: the session has not finished its
 * second step, or dropped to `mfa_setup_required` after a policy change, D40)
 * sends the user to the second step, which forwards to the setup if needed.
 */
export function installUnauthorizedRedirect(
  router: AnyRouter,
  queryClient: QueryClient,
): () => void {
  setUnauthorizedHandler(() => {
    const location = router.state.location;
    if (location.pathname === "/login") return;
    queryClient.clear();
    void router.navigate({ to: "/login", search: { next: location.href }, replace: true });
  });
  setMfaRequiredHandler(() => {
    const location = router.state.location;
    if (SIGN_IN_STEP_PATHS.has(location.pathname)) return;
    void router.navigate({ to: "/login/mfa", search: { next: location.href }, replace: true });
  });
  return () => {
    setUnauthorizedHandler(undefined);
    setMfaRequiredHandler(undefined);
  };
}
