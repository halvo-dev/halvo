import { Trans, useLingui } from "@lingui/react/macro";
import { useQueries, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ActivityIcon,
  ArchiveIcon,
  ExternalLinkIcon,
  FolderIcon,
  LightbulbIcon,
  type LucideIcon,
  PlayIcon,
  SquareIcon,
  TriangleAlertIcon,
  UsersIcon,
  XIcon,
} from "lucide-react";
import { type ReactNode, useRef, useState, useSyncExternalStore } from "react";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { EventList, EventRow, type EventTone } from "@/components/ui/event-row";
import { Skeleton } from "@/components/ui/skeleton";
import {
  type AnyActivityEvent,
  activityLabel,
  actorLabel,
} from "@/features/activity/activity-model";
import { api, type Server, unwrap } from "@/lib/api";
import { regionFocusClass } from "@/lib/focus";
import { formatDateTime, formatListTime, getMinute, subscribeMinute } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// TASK-0278 AC-04: the context below the server lists: what happened recently on these
// servers, from the existing activity APIs, and one tip. The user's list
// reads the server projection of the first few servers it may read
// (server.activity.read, SPEC-0008 D4); the admin list reads the audit log's
// server scope (admin.audit.read). Without either permission the activity
// panel is not shown at all.
//
// TASK-0432 AC-05: the tip is dismissible (remembered per user in this
// browser) and only promotes what the viewer may do: the SFTP tip needs
// server.files.sftp on a listed server. Actors are names via `actorLabel`
// (raw-ID fallbacks are TASK-0438's fix in features/activity).

const RAIL_EVENTS = 5;
/** The user's rail reads the activity of at most this many servers (one request each). */
const RAIL_SERVERS = 3;

export const railKeys = {
  server: (serverId: string) => ["servers", serverId, "activity", "rail"] as const,
  admin: ["admin", "activity", "servers-rail"] as const,
};

interface RailEvent {
  event: AnyActivityEvent;
  /** The server the event belongs to, when the list knows it. */
  server: Pick<Server, "id" | "name"> | undefined;
}

/** The rail of `/servers`: activity of the user's servers and a tip. */
export function ServersRail({ servers }: { servers: readonly Server[] }) {
  const user = useCurrentUser();
  const readable = servers
    .filter((server) => canPerform(user, "server.activity.read", server))
    .slice(0, RAIL_SERVERS);
  const results = useQueries({
    queries: readable.map((server) => ({
      queryKey: railKeys.server(server.id),
      queryFn: () =>
        unwrap(
          api.GET("/api/client/servers/{server_id}/activity", {
            params: { path: { server_id: server.id }, query: { limit: RAIL_EVENTS } },
          }),
        ),
      retry: false,
    })),
  });
  const pending = results.some((result) => result.isPending);
  const failed = results.find((result) => result.isError);
  const events: RailEvent[] = results
    .flatMap((result, index) =>
      (result.data?.data ?? []).map((event) => ({ event, server: readable[index] })),
    )
    .sort((a, b) => b.event.occurred_at.localeCompare(a.event.occurred_at))
    .slice(0, RAIL_EVENTS);
  const filesServer = servers.find(
    (server) =>
      canPerform(user, "server.files.sftp", server) &&
      canPerform(user, "server.files.read", server),
  );
  return (
    <RailFrame>
      {readable.length > 0 && (
        <ActivityPanel
          pending={pending}
          error={failed?.error ?? null}
          onRetry={() => {
            for (const result of results) if (result.isError) void result.refetch();
          }}
          events={events}
          scope={readable.length < servers.length ? "some" : "all"}
        />
      )}
      {filesServer !== undefined ? (
        <Tip id="servers-sftp">
          <p>
            <Trans>
              Large uploads are faster over SFTP. The address and your user name are in each
              server's Settings under About this server, for example of {filesServer.name}.
            </Trans>
          </p>
          {/* TASK-0442 AC-04: the one place with the whole SFTP connection
              (TASK-0322, the server page's "Connection (SFTP)" link). */}
          <Link
            to="/servers/$serverId/settings"
            params={{ serverId: filesServer.id }}
            className="inline-flex min-h-6 items-center self-start rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4 pointer-coarse:-my-2.5 pointer-coarse:min-h-11"
            data-tip-link="sftp"
          >
            <Trans>Open the SFTP connection</Trans>
          </Link>
        </Tip>
      ) : (
        <Tip id="servers-rights">
          <p>
            <Trans>
              Ask the owner of a server for more rights if an action you need is missing.
            </Trans>
          </p>
        </Tip>
      )}
    </RailFrame>
  );
}

/** The rail of `/admin/servers`: the audit log's server events and a tip. */
export function AdminServersRail({ servers }: { servers: readonly Pick<Server, "id" | "name">[] }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.audit.read");
  const activity = useQuery({
    queryKey: railKeys.admin,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/activity", {
          params: { query: { scope: "server", limit: RAIL_EVENTS } },
        }),
      ),
    enabled: allowed,
    retry: false,
  });
  const dashboard = useQuery({
    queryKey: ["admin", "dashboard"] as const,
    queryFn: () => unwrap(api.GET("/api/application/dashboard")),
    retry: false,
  });
  const byId = new Map(servers.map((server) => [server.id, server]));
  const events: RailEvent[] = (activity.data?.data ?? []).map((event) => {
    const subject = event.subjects.find((entry) => entry.type === "server");
    const id = subject?.id ?? undefined;
    const known = id !== undefined && id !== null ? byId.get(id) : undefined;
    return {
      event,
      server:
        known ??
        (id !== undefined && id !== null && subject?.name !== null && subject?.name !== undefined
          ? { id, name: subject.name }
          : undefined),
    };
  });
  const docs = dashboard.data?.help_links.find(
    (link) => link.label_key === "dashboard.help.documentation",
  );
  const docsHref = docs !== undefined ? safeHref(docs.url) : undefined;
  return (
    <RailFrame>
      {allowed && (
        <ActivityPanel
          pending={activity.isPending}
          error={activity.isError ? activity.error : null}
          onRetry={() => void activity.refetch()}
          events={events}
          scope="admin"
        />
      )}
      <Tip id="admin-servers-search">
        <p>
          <Trans>
            Search also finds a server by its address: paste the ip:port a player reports, such as
            203.0.113.5:25565.
          </Trans>
        </p>
        {docsHref !== undefined && (
          <a
            href={docsHref}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex min-h-6 max-w-full items-center gap-1.5 self-start rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4 pointer-coarse:-my-2.5 pointer-coarse:min-h-11"
          >
            <Trans>Documentation</Trans>
            <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
            <span className="sr-only">{t`(opens in a new tab)`}</span>
          </a>
        )}
      </Tip>
    </RailFrame>
  );
}

/** Only http(s) links leave the panel (T-B07). */
function safeHref(url: string): string | undefined {
  try {
    const parsed = new URL(url);
    return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.href : undefined;
  } catch {
    return undefined;
  }
}

function RailFrame({ children }: { children: ReactNode }) {
  const { t } = useLingui();
  return (
    // Focusable from script only: a dismissed tip hands the focus to the rail.
    <aside
      aria-label={t`About these servers`}
      tabIndex={-1}
      data-servers-rail=""
      className={cn(
        "grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1.8fr)_minmax(18rem,1fr)] [&>*:only-child]:col-span-full",
        regionFocusClass,
      )}
    >
      {children}
    </aside>
  );
}

const TIP_KEY = "halvo.tips.dismissed";

/** The dismissed tips of this browser, by user: `{ [userId]: tipId[] }`. */
function readDismissed(): Record<string, string[]> {
  try {
    const raw = window.localStorage.getItem(TIP_KEY);
    return raw === null ? {} : validDismissed(JSON.parse(raw));
  } catch {
    return {};
  }
}

/**
 * Only arrays of strings survive; anything else a browser kept (an old
 * format, a hand edit) counts as "nothing dismissed" and never breaks the list.
 */
function validDismissed(parsed: unknown): Record<string, string[]> {
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) return {};
  const valid: Record<string, string[]> = {};
  for (const [userId, tips] of Object.entries(parsed)) {
    if (Array.isArray(tips)) {
      valid[userId] = tips.filter((tip): tip is string => typeof tip === "string");
    }
  }
  return valid;
}

/**
 * Whether the user dismissed the tip, and a way to dismiss it. The choice is
 * a convenience: without storage (private mode, blocked) it lasts for the page.
 */
function useTipDismissal(tip: string): [boolean, () => void] {
  const user = useCurrentUser();
  const userId = user?.id ?? "";
  const [dismissed, setDismissed] = useState(() => readDismissed()[userId]?.includes(tip) === true);
  function dismiss() {
    setDismissed(true);
    storeDismissed(userId, tip);
  }
  return [dismissed, dismiss];
}

/** Remembers a dismissed tip; without storage it lasts until the page reloads. */
function storeDismissed(userId: string, tip: string) {
  const all = readDismissed();
  const own = all[userId] ?? [];
  all[userId] = [...own.filter((entry) => entry !== tip), tip];
  try {
    window.localStorage.setItem(TIP_KEY, JSON.stringify(all));
  } catch {
    // Storage is unavailable (private mode, blocked site data).
  }
}

/** The icon and tint of an event, by its catalog name; decorative. */
function eventLook(name: string): { icon: LucideIcon; tone: EventTone } {
  if (/fail|crash|kill/.test(name)) return { icon: TriangleAlertIcon, tone: "warning" };
  if (/power\.(start|restart)/.test(name)) return { icon: PlayIcon, tone: "success" };
  if (name.includes("power.")) return { icon: SquareIcon, tone: "neutral" };
  if (name.includes("backup")) return { icon: ArchiveIcon, tone: "info" };
  if (/file|sftp/.test(name)) return { icon: FolderIcon, tone: "accent" };
  if (/user|member/.test(name)) return { icon: UsersIcon, tone: "neutral" };
  return { icon: ActivityIcon, tone: "neutral" };
}

function ActivityPanel({
  pending,
  error,
  onRetry,
  events,
  scope,
}: {
  pending: boolean;
  error: unknown;
  onRetry: () => void;
  events: RailEvent[];
  /** Whose events: every listed server, the first few of them, or the audit log. */
  scope: "all" | "some" | "admin";
}) {
  const { t, i18n } = useLingui();
  // TASK-0438 AC-02: list times without seconds, on the shared minute clock.
  const now = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  return (
    <section
      aria-labelledby="servers-rail-activity"
      className="flex min-w-0 flex-col gap-2 rounded-xl border bg-card px-[23px] py-5 max-sm:px-4 max-sm:py-4"
      data-rail="activity"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <h2 id="servers-rail-activity" className="text-section">
          {t`Recent activity`}
        </h2>
        {scope === "admin" && (
          <Link
            to="/admin/activity"
            className="inline-flex min-h-6 items-center rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4 pointer-coarse:-my-2.5 pointer-coarse:min-h-11"
          >
            <Trans>Audit log</Trans>
          </Link>
        )}
      </div>
      {scope === "some" && (
        <p className="text-xs text-muted-foreground">
          <Trans>From your first {RAIL_SERVERS} servers.</Trans>
        </p>
      )}
      {pending ? (
        <div aria-busy="true" className="flex flex-col gap-3" data-activity="loading">
          <p role="status" className="sr-only">
            {t`Loading the activity…`}
          </p>
          {[0, 1, 2].map((key) => (
            <div key={key} className="flex flex-col gap-1.5">
              <Skeleton className="h-4 w-4/5" />
              <Skeleton className="h-3 w-24" />
            </div>
          ))}
        </div>
      ) : error !== null ? (
        <LoadError
          compact
          title={t`The activity could not be loaded`}
          error={error}
          fallback={t`The activity could not be loaded`}
          onRetry={onRetry}
          data-activity="error"
        />
      ) : events.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-activity="empty">
          <Trans>No activity yet. Starts, stops, file changes and backups appear here.</Trans>
        </p>
      ) : (
        <EventList aria-label={t`Recent activity`}>
          {events.map(({ event, server }) => {
            const { icon: Icon, tone } = eventLook(event.event);
            return (
              <EventRow
                key={`${server?.id ?? ""}-${event.id}`}
                icon={<Icon />}
                tone={tone}
                title={
                  <span data-activity-event={event.event}>
                    <span className="hyphens-none [overflow-wrap:anywhere]">
                      {actorLabel(i18n, event.actor, event.event)}
                    </span>{" "}
                    <span className="font-normal">{activityLabel(event.event, i18n.locale)}</span>
                  </span>
                }
                subject={server?.name}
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
    </section>
  );
}

function Tip({ id, children }: { id: string; children: ReactNode }) {
  const { t } = useLingui();
  const [dismissed, dismiss] = useTipDismissal(id);
  const self = useRef<HTMLElement>(null);
  if (dismissed) return null;
  return (
    <section
      ref={self}
      aria-label={t`Tip`}
      className="flex min-w-0 flex-col gap-2 rounded-xl border bg-subtle px-[23px] py-4 text-sm max-sm:px-4 text-muted-foreground"
      data-rail="tip"
      data-tip={id}
    >
      <div className="-mt-1.5 -mr-2 flex items-center justify-between gap-2">
        <p className="flex items-center gap-2 font-semibold text-foreground">
          <LightbulbIcon aria-hidden="true" className="size-4 shrink-0 text-primary" />
          <Trans>Tip</Trans>
        </p>
        <Button
          variant="ghost"
          size="icon"
          className="size-8 text-muted-foreground pointer-coarse:size-11"
          aria-label={t`Dismiss tip`}
          title={t`Dismiss tip`}
          onClick={() => {
            // The button disappears with the tip: the focus goes to the rail.
            const rail = self.current?.closest<HTMLElement>("[data-servers-rail]");
            dismiss();
            rail?.focus();
          }}
        >
          <XIcon aria-hidden="true" />
        </Button>
      </div>
      {children}
    </section>
  );
}
