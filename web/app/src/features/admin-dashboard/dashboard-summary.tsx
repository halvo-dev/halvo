import { Trans, useLingui } from "@lingui/react/macro";
import { ChevronRightIcon } from "lucide-react";
import { type ReactNode, useId, useState } from "react";
import { Card } from "@/components/ui/card";
import { StateLabel } from "@/components/ui/state-mark";
import { useNumber } from "@/features/admin/admin-ui";
import { type DashboardNodes, NodesTable } from "@/features/admin-dashboard/dashboard-network";
import { WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { StatusPill } from "@/features/admin-health/health-page";
import type { Schemas } from "@/lib/api";
import { cn } from "@/lib/utils";

/**
 * The end of the dashboard: health, users and nodes in one card, side by side
 * from 1081 px on and one line each below that. Each has its way to its page;
 * the nodes open as a table under the line. The server states stand in the
 * head of the server table.
 */
export function DashboardSummary({
  data,
  nodes,
}: {
  data: Schemas["AdminDashboard"];
  nodes: DashboardNodes;
}) {
  const { t } = useLingui();
  const n = useNumber();
  const tableId = useId();
  const [tableOpen, setTableOpen] = useState(false);
  const { health, users } = data;
  // Without a node the setup list and the usage panel already say so.
  const withNodes =
    nodes.list.allowed && (nodes.list.loading || nodes.list.failed || nodes.shown.length > 0);
  if (health === undefined && users === undefined && !withNodes) return null;
  const healthTitle = t`Health`;
  return (
    <Card className="min-w-0 gap-0 py-0" data-dashboard="summary">
      <div className="flex min-w-0 flex-col divide-y min-[1081px]:flex-row min-[1081px]:divide-x min-[1081px]:divide-y-0">
        {health !== undefined && (
          <SummaryItem
            widget="health"
            title={healthTitle}
            link={
              <WidgetLink to="/admin/health" label={t`Details: ${healthTitle}`}>
                <Trans>Details</Trans>
              </WidgetLink>
            }
          >
            {health.failed_count > 0 ? (
              <StateLabel state="error" pulse={false} data-status={health.status}>
                {health.failed_count === 1
                  ? t`1 check failed`
                  : t`${n(health.failed_count)} checks failed`}
              </StateLabel>
            ) : (
              <StatusPill status={health.status} />
            )}
            {health.stale && (
              <span className="break-words text-muted-foreground">
                <Trans>The results are older than 15 minutes.</Trans>
              </span>
            )}
          </SummaryItem>
        )}
        {users !== undefined && (
          <SummaryItem
            widget="users"
            title={t`Users`}
            link={
              <WidgetLink to="/admin/users">
                <Trans>All users</Trans>
              </WidgetLink>
            }
          >
            <span className="font-[650] tabular-nums">{n(users.total)}</span>
            {users.suspended > 0 && (
              <StateLabel state="error" pulse={false} data-count="suspended-users">
                {t`${n(users.suspended)} suspended`}
              </StateLabel>
            )}
          </SummaryItem>
        )}
        {withNodes && (
          <SummaryItem
            widget="nodes"
            title={t`Nodes`}
            link={
              <WidgetLink to="/admin/nodes">
                <Trans>All nodes</Trans>
              </WidgetLink>
            }
          >
            {data.nodes !== undefined && (
              <span className="font-[650] tabular-nums">{n(data.nodes.total)}</span>
            )}
            {nodes.shown.length === 0 ? (
              <span className="text-muted-foreground">
                {nodes.list.failed ? t`The nodes could not be loaded` : t`Loading the nodes…`}
              </span>
            ) : (
              <button
                type="button"
                aria-expanded={tableOpen}
                aria-controls={tableOpen ? tableId : undefined}
                onClick={() => setTableOpen((open) => !open)}
                className="inline-flex min-h-6 min-w-0 items-center gap-1 rounded-sm text-start hover:text-primary pointer-coarse:-my-2.5 pointer-coarse:min-h-11"
              >
                <ChevronRightIcon
                  aria-hidden="true"
                  className={cn(
                    "size-4 shrink-0 transition-transform motion-reduce:transition-none",
                    tableOpen && "rotate-90",
                  )}
                />
                <Trans>Show the nodes as a table</Trans>
              </button>
            )}
          </SummaryItem>
        )}
      </div>
      {withNodes && tableOpen && (
        <div id={tableId} className="min-w-0 border-t">
          <NodesTable nodes={nodes} />
        </div>
      )}
    </Card>
  );
}

function SummaryItem({
  widget,
  title,
  link,
  children,
}: {
  widget: string;
  title: string;
  link: ReactNode;
  children: ReactNode;
}) {
  const heading = useId();
  return (
    <section
      aria-labelledby={heading}
      data-widget={widget}
      className="flex min-w-0 flex-1 items-center justify-between gap-x-4 px-(--card-inset) py-3 text-sm min-[1081px]:flex-auto"
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
        <h2 id={heading} className="font-semibold">
          {title}
        </h2>
        {children}
      </div>
      <div className="flex shrink-0">{link}</div>
    </section>
  );
}
