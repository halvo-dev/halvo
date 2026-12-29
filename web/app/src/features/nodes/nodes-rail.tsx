// TASK-0280: the two quiet cards under the node list: the latest audit events
// about nodes and two notes with links to the operator guide. Quiet by design:
// the list stays the page's subject.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon, ExternalLinkIcon } from "lucide-react";
import type { ReactNode } from "react";
import { LoadError } from "@/components/load-error";
import { SectionCard } from "@/features/account/account-ui";
import { RecentEvents, RecentEventsSkeleton } from "@/features/activity/recent-events";
import { NODE_TROUBLESHOOTING_URL } from "@/features/nodes/node-card";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** The operator guide's maintenance mode section (docs/operator/nodes.md). */
const NODE_MAINTENANCE_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/nodes.md#node-maintenance-mode";

const ACTIVITY_ITEMS = 5;

/** The newest audit events with a node as subject, for holders of admin.audit.read. */
function NodeActivity() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.audit.read");
  const activity = useQuery({
    queryKey: ["admin", "activity", "nodes-rail"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/activity", {
          params: { query: { subject_type: "node", limit: ACTIVITY_ITEMS } },
        }),
      ),
    enabled: allowed,
    retry: false,
  });
  if (!allowed) return null;
  return (
    <SectionCard
      title={t`Recent node activity`}
      action={
        <Link
          to="/admin/activity"
          className="group/link inline-flex min-h-6 items-center gap-1 pointer-coarse:min-h-11 rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4"
        >
          <Trans>Audit log</Trans>
          <ChevronRightIcon
            aria-hidden="true"
            className="size-3.5 transition-transform group-hover/link:translate-x-0.5 rtl:group-hover/link:-translate-x-0.5 motion-reduce:transition-none"
          />
        </Link>
      }
    >
      {activity.isPending ? (
        <div aria-busy="true" data-node-activity="loading">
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
          data-node-activity="error"
        />
      ) : activity.data.data.length === 0 ? (
        <p className="text-sm break-words text-muted-foreground" data-node-activity="empty">
          <Trans>No node activity recorded yet.</Trans>
        </p>
      ) : (
        <RecentEvents
          label={t`Recent node activity`}
          events={activity.data.data.map((event) => ({ event }))}
        />
      )}
    </SectionCard>
  );
}

function DocsLink({ href, children }: { href: string; children: ReactNode }) {
  const { t } = useLingui();
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex min-h-6 max-w-full items-center gap-1.5 self-start pointer-coarse:min-h-11 rounded-sm text-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
    >
      {children}
      <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">{t`(opens in a new tab)`}</span>
    </a>
  );
}

/** Two notes an admin of nodes needs now and then. */
function NodeTips() {
  const { t } = useLingui();
  return (
    <SectionCard title={t`Good to know`}>
      <ul className="flex min-w-0 flex-col divide-y" data-node-tips="">
        <li className="flex min-w-0 flex-col gap-1.5 pb-3">
          <p className="text-sm font-semibold break-words">{t`A node reports every 30 seconds`}</p>
          <p className="text-sm break-words text-muted-foreground">
            <Trans>
              If the reports stop, the node shows as offline and its servers cannot be started. The
              cause is usually the daemon or the network between node and panel.
            </Trans>
          </p>
          <DocsLink href={NODE_TROUBLESHOOTING_URL}>{t`Troubleshooting nodes`}</DocsLink>
        </li>
        <li className="flex min-w-0 flex-col gap-1.5 pt-3">
          <p className="text-sm font-semibold break-words">{t`Working on a node`}</p>
          <p className="text-sm break-words text-muted-foreground">
            <Trans>
              Turn on maintenance mode on the node's page first. Until you turn it off, actions on
              its servers are refused, also for admins.
            </Trans>
          </p>
          <DocsLink href={NODE_MAINTENANCE_URL}>{t`About maintenance mode`}</DocsLink>
        </li>
      </ul>
    </SectionCard>
  );
}

export function NodesRail() {
  return (
    <div
      className="card-row grid min-w-0 grid-cols-1 gap-5 lg:grid-cols-[repeat(auto-fit,minmax(24rem,1fr))]"
      data-nodes-rail=""
    >
      <NodeActivity />
      <NodeTips />
    </div>
  );
}
