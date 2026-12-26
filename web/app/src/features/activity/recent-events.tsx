// The short activity lists beside other content (dashboard, server lists,
// node list): the newest events in the same sentences as the audit log, each
// with a tinted icon tile. The second line says what the sentence leaves out:
// the server or node, and why something failed. No IP address and no raw
// property here; those stay in the audit log's details.
//
// The caller asks for the events and checks the permission (the audit log
// needs admin.audit.read, a server's activity server.activity.read); this list
// only shows what it is given.

import type { I18n } from "@lingui/core";
import { useLingui } from "@lingui/react/macro";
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
import { useSyncExternalStore } from "react";
import { EventList, EventRow, type EventTone } from "@/components/ui/event-row";
import { Skeleton } from "@/components/ui/skeleton";
import { type AnyActivityEvent, subjectTypeLabel } from "@/features/activity/activity-model";
import { activityNote } from "@/features/activity/activity-sentences";
import { isFailureEvent } from "@/features/activity/activity-timeline-model";
import { type EventSentence, eventSentence } from "@/features/activity/event-sentence";
import { formatDateTime, formatListTime, getMinute, subscribeMinute } from "@/lib/format";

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

export function eventLook(event: Pick<AnyActivityEvent, "event" | "properties">): {
  icon: LucideIcon;
  tone: EventTone;
} {
  // An installation that failed is a failure, although its name says "finish".
  if (isFailureEvent(event)) return { icon: CircleAlertIcon, tone: "danger" };
  return (
    LOOKS.find((look) => look.match.test(event.event)) ?? { icon: ActivityIcon, tone: "neutral" }
  );
}

export interface RecentEvent {
  event: AnyActivityEvent;
  /** The server the event belongs to, when the caller knows it better than the event. */
  server?: { id: string; name: string } | undefined;
}

/** The server or node the sentence does not name, and the reason of a failure. */
function eventContext(
  i18n: I18n,
  { event, server }: RecentEvent,
  named: EventSentence["named"],
): string | undefined {
  const parts: string[] = [];
  if (named?.type !== "server") {
    const name = server?.name ?? event.subjects.find((entry) => entry.type === "server")?.name;
    if (name != null) parts.push(name);
  }
  const node = event.subjects.find((entry) => entry.type === "node" && entry !== named);
  // The node that reported the event is the sentence's actor already.
  if (node?.name != null && node.id !== event.actor.id) {
    parts.push(`${subjectTypeLabel(i18n, "node")} ${node.name}`);
  }
  const note = activityNote(i18n, event.event, event.properties as Record<string, unknown>);
  if (note !== undefined) parts.push(note);
  return parts.length > 0 ? parts.join(" · ") : undefined;
}

/** `formatListTime`, with the time of day for older entries too ("24 Nov, 09:12"): touch has no tooltip. */
function eventTime(iso: string, locale: string, now: number): string {
  const label = formatListTime(iso, locale, now);
  if (now - Date.parse(iso) < 60 * 60_000) return label;
  const clock = formatListTime(iso, locale, now, { withinDay: true });
  return label.includes(clock) ? label : `${label}, ${clock}`;
}

export function RecentEvents({
  events,
  label,
  openServers,
  now: nowProp,
}: {
  events: readonly RecentEvent[];
  /** Accessible name of the list. */
  label: string;
  /** Rows about a server that still exists lead to it. Only when the viewer may open it. */
  openServers?: boolean;
  /** Fixed "now"; without it the times follow a minute clock. */
  now?: number;
}) {
  const { i18n } = useLingui();
  const minute = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  const now = nowProp ?? minute;
  return (
    <EventList aria-label={label}>
      {events.map((entry) => {
        const { event } = entry;
        const { icon: Icon, tone } = eventLook(event);
        const sentence = eventSentence(i18n, event);
        const subject = event.subjects.find((candidate) => candidate.type === "server");
        return (
          <EventRow
            key={`${entry.server?.id ?? ""}-${event.id}`}
            icon={<Icon />}
            tone={tone}
            title={
              // A deleted server has no name any more and no page to open.
              openServers === true && subject?.id != null && subject.name !== null ? (
                <Link
                  to="/servers/$serverId"
                  params={{ serverId: subject.id }}
                  className="font-normal"
                  data-activity-event={event.event}
                >
                  {sentence.node}
                </Link>
              ) : (
                <span className="font-normal" data-activity-event={event.event}>
                  {sentence.node}
                </span>
              )
            }
            subject={eventContext(i18n, entry, sentence.named)}
            time={
              <time
                dateTime={event.occurred_at}
                title={formatDateTime(event.occurred_at, i18n.locale)}
              >
                {eventTime(event.occurred_at, i18n.locale, now)}
              </time>
            }
          />
        );
      })}
    </EventList>
  );
}

/** As high as the events that replace it, when each sentence fits on one line. */
export function RecentEventsSkeleton({ rows }: { rows: number }) {
  return (
    <div aria-hidden="true" className="flex flex-col divide-y">
      {Array.from({ length: rows }, (_, index) => index).map((key) => (
        <div key={key} className="flex h-[60px] items-center gap-3 last:h-[59px]">
          <Skeleton className="size-[34px] shrink-0 rounded-lg" />
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <Skeleton className="h-3.5 w-3/4" />
            <Skeleton className="h-3 w-1/3" />
          </div>
        </div>
      ))}
    </div>
  );
}
