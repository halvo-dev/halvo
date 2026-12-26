import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { RecentEventsSkeleton } from "@/features/activity/recent-events";
import { ACTIVITY_ITEMS } from "@/features/admin-dashboard/dashboard-activity";
import { dashboardColumns } from "@/features/admin-dashboard/dashboard-columns";
import { UsageSkeleton } from "@/features/admin-dashboard/dashboard-network";
import { DashboardPanel } from "@/features/admin-dashboard/dashboard-panel";
import {
  placeholderRows,
  ServerRowsSkeleton,
  StateSummarySpace,
} from "@/features/admin-dashboard/dashboard-servers";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/**
 * The page before the panel has answered: the panels that nearly always
 * follow, in their real frames and places, as far as the caller's grants allow
 * them. Notices are left out on purpose, most installations have none.
 */
export function DashboardLoading() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const usage = canPerform(user, "admin.nodes.read");
  const activity = canPerform(user, "admin.audit.read");
  const application = canPerform(user, "admin.servers.read");
  const columns = dashboardColumns({ usage, activity });
  return (
    <div aria-busy="true" data-dashboard="loading">
      <p role="status" className="sr-only">{t`Loading the dashboard…`}</p>
      <div aria-hidden="true" className={columns.grid}>
        {usage && (
          <DashboardPanel title={t`Resource usage`} note={t`Last hour`}>
            <UsageSkeleton />
          </DashboardPanel>
        )}
        <DashboardPanel
          title={application ? t`Servers` : t`Your servers`}
          facts={<StateSummarySpace />}
          action={<LinkSpace />}
          className={columns.servers}
          flush
        >
          <ServerRowsSkeleton rows={placeholderRows(application)} uptime={!application} />
        </DashboardPanel>
        {activity && (
          <DashboardPanel
            title={t`Recent activity`}
            action={<LinkSpace />}
            className={columns.activity}
          >
            <RecentEventsSkeleton rows={ACTIVITY_ITEMS} />
          </DashboardPanel>
        )}
      </div>
    </div>
  );
}

/** As high as the "View all" link that comes later. */
function LinkSpace(): ReactNode {
  return <span className="min-h-6 pointer-coarse:min-h-11" />;
}
