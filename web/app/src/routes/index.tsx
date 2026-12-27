import { createFileRoute, redirect } from "@tanstack/react-router";
import { startPageAfterSignIn, takeSignInMark } from "@/features/account/applied-preferences";
import { isApiError } from "@/lib/api";
import { sessionQueryOptions } from "@/lib/session";

/**
 * "/" only forwards. Signed out, it goes to the sign-in page without a target,
 * because nobody asked for a page yet. An external sign-in ends here too; one
 * without a target page goes on to the account's start page (TASK-0600).
 */
export const Route = createFileRoute("/")({
  beforeLoad: async ({ context, preload }) => {
    if (preload) return;
    try {
      await context.queryClient.ensureQueryData(sessionQueryOptions);
    } catch (error) {
      if (isApiError(error) && error.status === 401) throw redirect({ to: "/login" });
      // Anything else is handled where the page is: the second step, a failed read.
      throw redirect({ to: "/servers" });
    }
    throw redirect({
      to: takeSignInMark() ? await startPageAfterSignIn(context.queryClient) : "/servers",
    });
  },
});
