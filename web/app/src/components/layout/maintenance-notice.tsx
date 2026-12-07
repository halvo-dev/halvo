// SPEC-0012 D13 (TASK-0118): the one notice of the maintenance state, on
// every page (signed in or not). It names the wait the panel sent in
// `Retry-After`; the app tries again by itself (lib/maintenance.ts) or now on
// request. Admins with admin.updates.manage are let through by the panel and
// never see it.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { WrenchIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { formatWait } from "@/lib/format";
import { retryAfterMaintenance, useMaintenance } from "@/lib/maintenance";

export function MaintenanceNotice() {
  const { i18n } = useLingui();
  const queryClient = useQueryClient();
  const maintenance = useMaintenance();
  const wait =
    maintenance === undefined ? "" : formatWait(maintenance.retryAfterSeconds, i18n.locale);
  return (
    // The live region stays mounted so the notice is announced when it appears
    // (a polite region, not role=status: the pages' own status messages stay unique).
    <div aria-live="polite">
      {maintenance !== undefined && (
        <Callout
          variant="warning"
          className="rounded-none border-x-0 border-t-0"
          data-notice="maintenance"
          icon={<WrenchIcon aria-hidden="true" />}
          title={<Trans>Halvo is being updated.</Trans>}
          description={
            <Trans>
              Some actions are not available right now. This page tries again in {wait}.
            </Trans>
          }
          actions={
            <Button
              variant="outline"
              size="wrap"
              onClick={() => retryAfterMaintenance(queryClient)}
            >
              <Trans>Try again now</Trans>
            </Button>
          }
        />
      )}
    </div>
  );
}
