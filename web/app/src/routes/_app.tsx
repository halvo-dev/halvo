import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";
import { AppShell } from "@/components/layout/app-shell";
import { accountQueryOptions } from "@/features/account/account-queries";
import { applyAccountRegion, loadShell } from "@/features/account/applied-preferences";
import { SudoProvider } from "@/features/auth/sudo";
import { isApiError } from "@/lib/api";
import { activateSignedInTexts, preloadSignedInTexts } from "@/lib/i18n";
import { sessionQueryOptions } from "@/lib/session";

export const Route = createFileRoute("/_app")({
  // Every page below needs a session; without one, go to the login page and come back.
  beforeLoad: async ({ context, location }) => {
    try {
      await context.queryClient.ensureQueryData(sessionQueryOptions);
    } catch (error) {
      if (isApiError(error) && error.status === 401) {
        throw redirect({ to: "/login", search: { next: location.href }, replace: true });
      }
      // SPEC-0009 D1, D38: a session that has not finished its second step
      // (or must set one up first) continues there; the step page forwards.
      if (isApiError(error, "mfa_required")) {
        throw redirect({ to: "/login/mfa", search: { next: location.href }, replace: true });
      }
      throw error;
    }
    // TASK-0690: the sign-in page has loaded only its own texts. The others load
    // alongside the account; no page below renders before they are there.
    preloadSignedInTexts();
    // SPEC-0009 D25 (TASK-0180, TASK-0600): the shell's navigation, content
    // width and button style come from the account, so it is loaded before the
    // first render (no jump). Only after the session is known, so a signed-out
    // visit triggers no second redirect. It never blocks the page for long.
    await loadShell(context.queryClient);
    // SPEC-0013 D16 (TASK-0125): the account's language and time zone apply
    // before the first page renders; a late account is applied by the shell.
    // TASK-0187: the render waits for the account language's catalog, so the
    // first page does not show the detected language first.
    const account = context.queryClient.getQueryData(accountQueryOptions.queryKey);
    if (account !== undefined) await applyAccountRegion(account);
    await activateSignedInTexts();
  },
  component: () => (
    <SudoProvider>
      <AppShell>
        <Outlet />
      </AppShell>
    </SudoProvider>
  ),
});
