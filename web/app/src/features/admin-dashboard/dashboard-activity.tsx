import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { LoadError } from "@/components/load-error";
import { RecentEvents, RecentEventsSkeleton } from "@/features/activity/recent-events";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export const ACTIVITY_ITEMS = 4;

/** Mount only when the caller can read the application audit log. */
export function DashboardActivity({ now, className }: { now: number; className?: string }) {
  const { t } = useLingui();
  const canOpenServers = canPerform(useCurrentUser(), "admin.servers.read");
  const activity = useQuery({
    queryKey: ["admin", "activity", "dashboard", ACTIVITY_ITEMS] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/activity", { params: { query: { limit: ACTIVITY_ITEMS } } }),
      ),
    retry: false,
  });
  const title = t`Recent activity`;
  return (
    <DashboardPanel
      title={title}
      action={
        <WidgetLink to="/admin/activity" label={t`View all: ${title}`}>
          <Trans>View all</Trans>
        </WidgetLink>
      }
      className={className}
    >
      {activity.isPending ? (
        <div aria-busy="true" data-activity="loading">
          <p role="status" className="sr-only">
            {t`Loading the audit log…`}
          </p>
          <RecentEventsSkeleton rows={ACTIVITY_ITEMS} />
        </div>
      ) : activity.isError ? (
        <LoadError
          compact
          title={t`The audit log could not be loaded`}
          error={activity.error}
          fallback={t`The audit log could not be loaded`}
          onRetry={() => activity.refetch()}
          data-activity="error"
        />
      ) : activity.data.data.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-activity="empty">
          <Trans>No activity recorded yet.</Trans>
        </p>
      ) : (
        <RecentEvents
          label={title}
          events={activity.data.data.slice(0, ACTIVITY_ITEMS).map((event) => ({ event }))}
          openServers={canOpenServers}
          now={now}
        />
      )}
    </DashboardPanel>
  );
}
