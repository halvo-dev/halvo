import { Trans, useLingui } from "@lingui/react/macro";
import { type ErrorComponentProps, useRouter } from "@tanstack/react-router";
import { StatusPage } from "@/components/layout/status-page";
import { Button } from "@/components/ui/button";
import { useMaintenance } from "@/lib/maintenance";

/**
 * Route error boundary. Shows a generic message only: error details may contain
 * server data and are not rendered.
 */
export function ErrorPage({ reset }: ErrorComponentProps) {
  const { t } = useLingui();
  const router = useRouter();
  // TASK-0272: while the panel is being updated (the notice above says so),
  // the page shows the maintenance scene instead of the error scene.
  const maintenance = useMaintenance();
  return (
    <StatusPage
      scene={maintenance === undefined ? "error" : "maintenance"}
      title={t`Something went wrong`}
      description={<Trans>An unexpected error occurred. Try again, or reload the page.</Trans>}
      action={
        <Button
          size="lg"
          onClick={() => {
            reset();
            void router.invalidate();
          }}
        >
          <Trans>Try again</Trans>
        </Button>
      }
    />
  );
}
