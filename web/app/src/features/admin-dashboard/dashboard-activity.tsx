import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ActivityIcon,
  ArchiveIcon,
  CircleAlertIcon,
  ClockIcon,
  FileTextIcon,
  KeyRoundIcon,
  type LucideIcon,
  NetworkIcon,
  PlayIcon,
  RotateCwIcon,
  ServerIcon,
  SettingsIcon,
  SquareIcon,
  UsersIcon,
} from "lucide-react";
import { LoadError } from "@/components/load-error";
import { EventList, EventRow, type EventTone } from "@/components/ui/event-row";
import { Skeleton } from "@/components/ui/skeleton";
import { activityLabel, actorLabel } from "@/features/activity/activity-model";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { api, unwrap } from "@/lib/api";
import { formatDateTime, formatListTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const ACTIVITY_ITEMS = 4;

/** The tile of an event, by its name; the first match wins, failures before their subject. */
const LOOKS: readonly { match: RegExp; icon: LucideIcon; tone: EventTone }[] = [
  { match: /crash|fail|suspect|vulnerable/, icon: CircleAlertIcon, tone: "danger" },
  { match: /backup\.(restore-)?complete$/, icon: ArchiveIcon, tone: "success" },
  { match: /backup/, icon: ArchiveIcon, tone: "neutral" },
  { match: /power\.restart$/, icon: RotateCwIcon, tone: "accent" },
  { match: /power\.start$/, icon: PlayIcon, tone: "success" },
  { match: /power\.(stop|kill)$/, icon: SquareIcon, tone: "neutral" },
  { match: /:(sub)?user\.|:role\./, icon: UsersIcon, tone: "info" },
  { match: /^(auth|account):|api-key|ssh-key/, icon: KeyRoundIcon, tone: "neutral" },
  { match: /:schedule\.|:task\./, icon: ClockIcon, tone: "neutral" },
  { match: /:(file|sftp)\./, icon: FileTextIcon, tone: "neutral" },
  { match: /^node:|:node\.|:allocation\./, icon: NetworkIcon, tone: "neutral" },
  { match: /:server\.create$|install/, icon: ServerIcon, tone: "accent" },
  { match: /settings|startup|:update|:server\./, icon: SettingsIcon, tone: "neutral" },
];

export function eventLook(name: string): { icon: LucideIcon; tone: EventTone } {
  return LOOKS.find((look) => look.match.test(name)) ?? { icon: ActivityIcon, tone: "neutral" };
}

/** Mount only when the caller can read the application audit log. */
export function DashboardActivity({ now, className }: { now: number; className?: string }) {
  const { t, i18n } = useLingui();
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
          <ActivitySkeleton />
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
        <EventList aria-label={t`Recent activity`}>
          {activity.data.data.slice(0, ACTIVITY_ITEMS).map((event) => {
            const server = event.subjects.find((subject) => subject.type === "server");
            const subject =
              server?.name ??
              server?.id ??
              event.subjects.find((entry) => entry.name !== null)?.name;
            const actor = actorLabel(i18n, event.actor, event.event);
            const { icon: Icon, tone } = eventLook(event.event);
            return (
              <EventRow
                key={event.id}
                icon={<Icon />}
                tone={tone}
                title={
                  // A deleted server has no name any more and no page to open.
                  server?.name != null && canOpenServers ? (
                    <Link
                      to="/servers/$serverId"
                      params={{ serverId: server.id }}
                      data-activity-event={event.event}
                    >
                      {activityLabel(event.event, i18n.locale)}
                    </Link>
                  ) : (
                    <span data-activity-event={event.event}>
                      {activityLabel(event.event, i18n.locale)}
                    </span>
                  )
                }
                subject={
                  subject !== undefined ? (
                    <span className="[overflow-wrap:anywhere]" title={actor}>
                      {subject}
                      <span className="sr-only"> · {actor}</span>
                    </span>
                  ) : (
                    actor
                  )
                }
                time={
                  <time
                    dateTime={event.occurred_at}
                    title={formatDateTime(event.occurred_at, i18n.locale)}
                  >
                    {formatListTime(event.occurred_at, i18n.locale, now)}
                  </time>
                }
              />
            );
          })}
        </EventList>
      )}
    </DashboardPanel>
  );
}

/** As high as the four events that replace it. */
export function ActivitySkeleton() {
  return (
    <div className="flex flex-col divide-y">
      {[0, 1, 2, 3].map((key) => (
        <div key={key} className="flex h-[60px] items-center gap-3 last:h-[59px]">
          <Skeleton className="size-[34px] shrink-0 rounded-lg" />
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <Skeleton className="h-3.5 w-1/2" />
            <Skeleton className="h-3 w-1/3" />
          </div>
        </div>
      ))}
    </div>
  );
}
