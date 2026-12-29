import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { takeSignInMark } from "@/features/account/applied-preferences";
import { clearConsoleHistory } from "@/features/console/console-history";
import { clearFileDrafts } from "@/features/files/draft-session";
import { api, isApiError, unwrap } from "@/lib/api";

/**
 * Logout (SPEC-0001 § Behavior 2.5). Only a successful logout or a 401 (the
 * session is already gone) count as signed out. On a network error or any
 * other answer the HttpOnly session may still be valid, so the user stays on
 * the page and sees an error with a retry instead of a misleading login page.
 * Signing out removes the console command history and the unsaved texts of new
 * files from this browser.
 */
export function useSignOut() {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [pending, setPending] = useState(false);
  // How often in a row: the last failure stays on the page while the next try
  // runs, and a new count tells a screen reader about the same text again.
  const [failures, setFailures] = useState(0);

  async function signOut() {
    if (pending) return;
    setPending(true);
    try {
      await unwrap(api.POST("/api/client/auth/logout"));
    } catch (error) {
      if (!(isApiError(error) && error.status === 401)) {
        setFailures((count) => count + 1);
        setPending(false);
        return;
      }
    }
    setPending(false);
    setFailures(0);
    // TASK-0586 (AC-02): signed out, so the stored console history goes too.
    clearConsoleHistory();
    // TASK-0588 (AC-02): at once, because the person may still cancel the
    // navigation below ("Discard your unsaved changes?") and stay on the page.
    clearFileDrafts();
    takeSignInMark();
    // Leave the signed-in pages first: their mounted queries would refetch a cleared cache.
    await navigate({ to: "/login", replace: true });
    queryClient.clear();
  }

  return { signOut, pending, failures };
}
