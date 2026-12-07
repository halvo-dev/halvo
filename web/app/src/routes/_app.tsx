import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";
import { AppShell } from "@/components/layout/app-shell";
import { accountQueryOptions } from "@/features/account/account-queries";
import { applyAccountRegion } from "@/features/account/applied-preferences";
import { SudoProvider } from "@/features/auth/sudo";
import { isApiError } from "@/lib/api";
import { sessionQueryOptions } from "@/lib/session";

/** How long the first render waits for the account (its navigation layout). */
const ACCOUNT_WAIT_MS = 1500;

/** Resolves when `promise` settles or after `ms`, whichever comes first. */
async function settleWithin(promise: Promise<unknown>, ms: number): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  await Promise.race([
    promise,
    new Promise<void>((resolve) => {
      timer = setTimeout(resolve, ms);
    }),
  ]);
  clearTimeout(timer);
}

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
    // SPEC-0009 D25 (TASK-0180): the shell's navigation layout comes from the
    // account, so it is loaded before the first render (no sidebar-to-top
    // jump). Only after the session is known, so a signed-out visit triggers
    // no second redirect. A failed or slow read never blocks the page: after
    // ACCOUNT_WAIT_MS the shell renders with the remembered layout.
    await settleWithin(
      context.queryClient
        .ensureQueryData({ ...accountQueryOptions, retry: false })
        .catch(() => undefined),
      ACCOUNT_WAIT_MS,
    );
    // SPEC-0013 D16 (TASK-0125): the account's language and time zone apply
    // before the first page renders; a late account is applied by the shell.
    // TASK-0187: the render waits for the account language's catalog, so the
    // first page does not show the detected language first.
    const account = context.queryClient.getQueryData(accountQueryOptions.queryKey);
    if (account !== undefined) await applyAccountRegion(account);
  },
  component: () => (
    <SudoProvider>
      <AppShell>
        <Outlet />
      </AppShell>
    </SudoProvider>
  ),
});
