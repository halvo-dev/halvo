// TASK-0280: the two quiet cards under the node list: the latest audit events
// about nodes and two notes with links to the operator guide. Quiet by design:
// the list stays the page's subject.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon, ExternalLinkIcon } from "lucide-react";
import { type ReactNode, useSyncExternalStore } from "react";
import { LoadError } from "@/components/load-error";
import { Skeleton } from "@/components/ui/skeleton";
import { SectionCard } from "@/features/account/account-ui";
import { activityLabel, actorLabel } from "@/features/activity/activity-model";
import { NODE_TROUBLESHOOTING_URL } from "@/features/nodes/node-card";
import { api, unwrap } from "@/lib/api";
import { formatDateTime, formatListTime, getMinute, subscribeMinute } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** The operator guide's maintenance mode section (docs/operator/nodes.md). */
const NODE_MAINTENANCE_URL =
  "https://github.com/halvo/halvo/blob/main/docs/operator/nodes.md#node-maintenance-mode";

const ACTIVITY_ITEMS = 5;

/** The newest audit events with a node as subject, for holders of admin.audit.read. */
function NodeActivity() {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const now = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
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
            className="size-3.5 transition-transform group-hover/link:translate-x-0.5 motion-reduce:transition-none"
          />
        </Link>
      }
    >
      {activity.isPending ? (
        <div aria-busy="true" className="flex flex-col divide-y" data-node-activity="loading">
          <p role="status" className="sr-only">
            {t`Loading the audit log…`}
          </p>
          {[0, 1, 2].map((key) => (
            <div key={key} className="flex flex-col gap-1.5 py-3 first:pt-0">
              <Skeleton className="h-4 w-4/5" />
              <Skeleton className="h-3 w-24" />
            </div>
          ))}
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
        <ul aria-label={t`Recent node activity`} className="flex min-w-0 flex-col divide-y">
          {activity.data.data.map((event) => {
            const subject =
              event.subjects.find((entry) => entry.type === "node")?.name ??
              event.subjects.find((entry) => entry.name !== null)?.name ??
              null;
            return (
              <li
                key={event.id}
                className="flex min-w-0 flex-col gap-0.5 py-2.5 first:pt-0 last:pb-0"
                data-node-activity-event={event.event}
              >
                <p className="text-sm break-words">
                  <span className="font-semibold">
                    {actorLabel(i18n, event.actor, event.event)}
                  </span>{" "}
                  {activityLabel(event.event, i18n.locale)}
                  {subject !== null && (
                    <>
                      {" · "}
                      <span translate="no" className="break-words text-muted-foreground">
                        {subject}
                      </span>
                    </>
                  )}
                </p>
                {/* TASK-0438: the list time (no seconds), the full stamp in the title. */}
                <time
                  dateTime={event.occurred_at}
                  title={formatDateTime(event.occurred_at, i18n.locale)}
                  className="text-xs text-muted-foreground tabular-nums"
                >
                  {formatListTime(event.occurred_at, i18n.locale, now)}
                </time>
              </li>
            );
          })}
        </ul>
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
