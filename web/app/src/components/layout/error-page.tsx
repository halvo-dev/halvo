import { Trans, useLingui } from "@lingui/react/macro";
import { useRouter } from "@tanstack/react-router";
import { useLayoutEffect, useRef } from "react";
import { StatusPage } from "@/components/layout/status-page";
import { RetryButton } from "@/components/retry-button";
import { useMaintenance } from "@/lib/maintenance";

/** Between the page of a failed try and the one that replaces it in the same commit. */
let hadFocus = false;

/**
 * The router renders a new error page after every failed try: its button takes
 * the focus over from the old one (TASK-0760).
 */
function useFocusAfterFailure() {
  const action = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const button = action.current?.querySelector("button");
    if (hadFocus) button?.focus();
    return () => {
      hadFocus = button === document.activeElement;
      queueMicrotask(() => {
        hadFocus = false;
      });
    };
  }, []);
  return action;
}

/**
 * Route error boundary. Shows a generic message only: error details may contain
 * server data and are not rendered.
 */
export function ErrorPage() {
  const { t } = useLingui();
  const router = useRouter();
  const action = useFocusAfterFailure();
  // TASK-0272: while the panel is being updated (the notice above says so),
  // the page shows the maintenance scene instead of the error scene.
  const maintenance = useMaintenance();
  return (
    <StatusPage
      scene={maintenance === undefined ? "error" : "maintenance"}
      title={t`Something went wrong`}
      description={<Trans>An unexpected error occurred. Try again, or reload the page.</Trans>}
      action={
        <div ref={action}>
          {/* Also resets the error boundary, once the routes have loaded again. */}
          <RetryButton variant="default" size="lg" onRetry={() => router.invalidate()} />
        </div>
      }
    />
  );
}
