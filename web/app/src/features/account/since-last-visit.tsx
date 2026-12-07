// TASK-0455 (SPEC-0015 D37, "Seit Ihrem letzten Besuch"): one muted line
// under the title of the viewer's landing page, never a box. It counts only
// what deserves attention (crashes, node outages, failed backups, access
// changes, restores, restarts, backups), heaviest first, at most three items
// and "and N more"; every item links to the filtered activity. The reference
// time is the end of the previous visit, which `markDashboardSeen` returns;
// on the first visit there is no line.
//
// The landing page is `/admin` for anyone holding an admin grant and
// `/servers` for everyone else; only that page marks the visit, once per
// mount (review B2: also when the viewer comes back to it in the same
// session), so a view is never counted twice and never skipped.
//
// The line speaks of what the panel counted (review S1, S2): the effective
// start of the summary (clamped to 31 days, then "in the last 31 days"), and
// "at least" when the summary was cut at its newest 10,000 events.
import type { I18n } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";
import { formatOutage, outageMs } from "@/components/incident-callout";
import { LoadError } from "@/components/load-error";
import { Skeleton } from "@/components/ui/skeleton";
import { StateMark } from "@/components/ui/state-mark";
import { adminGrantsQueryOptions } from "@/lib/admin-grants";
import { api, type Schemas, unwrap } from "@/lib/api";
import { formatDateTime, getDisplayTimeZone } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { sessionQueryOptions, useCurrentUser } from "@/lib/session";

type Summary = Schemas["ActivitySummary"];
type SummaryServer = Schemas["ActivitySummaryServer"];

const NO_OUTAGES: readonly VisitOutage[] = [];

/** Items shown before "and N more". */
export const SINCE_ITEMS_SHOWN = 3;

/**
 * Whether the viewer lands on the admin dashboard: holds any admin grant
 * (root or a role). "pending" until the session and the grants are read.
 */
export function useAdminLanding(): boolean | "pending" {
  const session = useQuery(sessionQueryOptions);
  const user = session.data?.user;
  const grants = useQuery(adminGrantsQueryOptions(user?.id));
  if (user === undefined) return session.isError ? false : "pending";
  if (user.root_admin) return true;
  if (grants.data === undefined) return grants.isError ? false : "pending";
  return grants.data.root || grants.data.grants.length > 0;
}

export type VisitState =
  | { status: "none" }
  | { status: "loading"; since: string }
  | { status: "error"; since: string; retry: () => void }
  | {
      status: "ready";
      /** The effective start the panel counted from (`ActivitySummary.since`). */
      since: string;
      /** The previous visit lies before `since` (the 31-day clamp). */
      clamped: boolean;
      summary: Summary;
    };

type Mark =
  | { status: "idle" }
  | { status: "done"; lastVisit: string | null }
  | { status: "failed" };

/**
 * `markDashboardSeen`, once per mount of the landing page (review B2): a
 * request of this mount, not a shared cached query, so coming back to the
 * page marks again. The ref keeps StrictMode's simulated remount from
 * sending a second request; no refetch on focus or reconnect.
 */
function useVisitMark(enabled: boolean): Mark {
  const [mark, setMark] = useState<Mark>({ status: "idle" });
  const sent = useRef(false);
  useEffect(() => {
    if (!enabled || sent.current) return;
    sent.current = true;
    unwrap(api.POST("/api/client/account/dashboard-seen")).then(
      (visit) => setMark({ status: "done", lastVisit: visit.last_visit_at }),
      () => setMark({ status: "failed" }),
    );
  }, [enabled]);
  return mark;
}

let visitViews = 0;

/** A key per mount of a landing view (re-check B4). */
function nextVisitView(): number {
  visitViews += 1;
  return visitViews;
}

/**
 * Marks the visit (once per mount of the landing page) and reads what
 * happened since the previous one. `none`: not the landing page, the first
 * visit, or the mark failed (the line is a courtesy; it never blocks the page).
 */
export function useSinceLastVisit(enabled: boolean): VisitState {
  const mark = useVisitMark(enabled);
  const since = enabled && mark.status === "done" ? mark.lastVisit : null;
  // Re-check B4: the summary belongs to this landing view. Within a visit the
  // reference time stays the same, so a key of `since` alone would reuse an
  // earlier view's counts after the viewer's grants changed; the mount's own
  // key reads fresh, shows loading until this view's answer arrives, and is
  // dropped with the view. Its retry refetches only the summary.
  const [view] = useState(nextVisitView);
  const summary = useQuery({
    queryKey: ["activity", "summary", view, since] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/client/activity/summary", { params: { query: { since: since ?? "" } } }),
      ),
    enabled: since !== null,
    retry: false,
    staleTime: 60_000,
    gcTime: 0,
  });
  if (since === null) return { status: "none" };
  if (summary.isError) return { status: "error", since, retry: () => void summary.refetch() };
  if (summary.data === undefined) return { status: "loading", since };
  // Review S1: the panel clamps an old visit; speak of what it counted.
  const effective = summary.data.since;
  const clamped = Date.parse(effective) - Date.parse(since) > 1_000;
  return { status: "ready", since: effective, clamped, summary: summary.data };
}

/** A finished node outage the admin's line may name (SPEC-0015 D36). */
export interface VisitOutage {
  nodeId: string;
  name: string;
  startedAt: string | null | undefined;
  endedAt: string | null | undefined;
}

type ItemKind =
  | "crash"
  | "outage"
  | "backup-fail"
  | "restore-fail"
  | "subuser-new"
  | "access"
  | "restore"
  | "backup"
  | "restart";

/** Heaviest first; the order of the line. */
const KINDS: readonly { kind: ItemKind; events: readonly string[] }[] = [
  { kind: "crash", events: ["server:crashed"] },
  { kind: "outage", events: [] },
  { kind: "backup-fail", events: ["server:backup.fail"] },
  { kind: "restore-fail", events: ["server:backup.restore-fail"] },
  { kind: "subuser-new", events: ["server:subuser.create"] },
  { kind: "access", events: ["server:subuser.update", "server:subuser.delete"] },
  { kind: "restore", events: ["server:backup.restore-complete"] },
  { kind: "restart", events: ["server:power.restart"] },
  { kind: "backup", events: ["server:backup.complete"] },
];

interface Item {
  kind: ItemKind;
  count: number;
  /** The servers with the most events, most first (at most three, from the summary). */
  servers: SummaryServer[];
  /** The one event to filter by, when the item stands for exactly one. */
  event: string | undefined;
  outages: VisitOutage[];
}

/** The items of the line, heaviest first (pure, so it is tested without a DOM). */
export function sinceItems(
  summary: Pick<Summary, "events">,
  outages: readonly VisitOutage[],
  since: string,
): Item[] {
  const items: Item[] = [];
  const from = Date.parse(since);
  for (const { kind, events } of KINDS) {
    if (kind === "outage") {
      const inside = outages.filter(
        (outage) =>
          outage.startedAt != null && outage.endedAt != null && Date.parse(outage.endedAt) > from,
      );
      if (inside.length > 0) {
        items.push({ kind, count: inside.length, servers: [], event: undefined, outages: inside });
      }
      continue;
    }
    const matched = summary.events.filter((entry) => events.includes(entry.event));
    const count = matched.reduce((sum, entry) => sum + entry.count, 0);
    if (count === 0) continue;
    const byServer = new Map<string, SummaryServer>();
    for (const entry of matched) {
      for (const server of entry.servers) {
        const known = byServer.get(server.server_id);
        byServer.set(server.server_id, {
          ...server,
          count: (known?.count ?? 0) + server.count,
        });
      }
    }
    items.push({
      kind,
      count,
      servers: [...byServer.values()].sort((a, b) => b.count - a.count).slice(0, 3),
      event: matched.length === 1 ? matched[0]?.event : undefined,
      outages: [],
    });
  }
  return items;
}

/**
 * The reference time as people say it: "08:12" today, "yesterday, 22:10",
 * "Monday, 18:30" within a week, else "23 Nov, 10:59". In the account's zone.
 */
export function visitTime(iso: string, locale: string, now: number): string {
  const zone = getDisplayTimeZone();
  const tz = zone !== undefined ? { timeZone: zone } : {};
  const time = new Date(iso).getTime();
  if (Number.isNaN(time)) return iso;
  const clock = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", ...tz });
  // Calendar days between the two dates in the account's zone.
  const dayKey = new Intl.DateTimeFormat("en-CA", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    ...tz,
  });
  const days = Math.round(
    (Date.parse(dayKey.format(now)) - Date.parse(dayKey.format(time))) / 86_400_000,
  );
  if (days <= 0) return clock.format(time);
  if (days === 1) {
    const word = new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(-1, "day");
    return `${word}, ${clock.format(time)}`;
  }
  if (days < 7) {
    const weekday = new Intl.DateTimeFormat(locale, { weekday: "long", ...tz }).format(time);
    return `${weekday}, ${clock.format(time)}`;
  }
  const date = new Intl.DateTimeFormat(locale, { day: "numeric", month: "short", ...tz }).format(
    time,
  );
  return `${date}, ${clock.format(time)}`;
}

function names(servers: readonly SummaryServer[]): string {
  // A plain comma list: Intl's narrow unit list drops the commas ("Lobby Proxy").
  return servers.map((server) => server.name).join(", ");
}

/** One item's words. Server names (identifiers people chose) stay untranslated. */
function itemText(i18n: I18n, item: Item): string {
  const count = item.count;
  const list = names(item.servers);
  switch (item.kind) {
    case "crash":
      return i18n._(msg`${plural(count, { one: "# crash", other: "# crashes" })} (${list})`);
    case "outage": {
      const [only] = item.outages;
      if (item.outages.length === 1 && only !== undefined) {
        const name = only.name;
        const duration = formatOutage(
          outageMs(only.startedAt ?? null, only.endedAt ?? null),
          i18n.locale,
        );
        return i18n._(msg`${name} was gone for ${duration}`);
      }
      return i18n._(msg`${count} nodes were gone for a while`);
    }
    case "backup-fail":
      return i18n._(
        msg`${plural(count, { one: "# failed backup", other: "# failed backups" })} (${list})`,
      );
    case "restore-fail":
      return i18n._(
        msg`${plural(count, { one: "# failed restore", other: "# failed restores" })} (${list})`,
      );
    case "subuser-new":
      return i18n._(
        msg`${plural(count, { one: "# new subuser", other: "# new subusers" })} (${list})`,
      );
    case "access":
      return i18n._(
        msg`${plural(count, { one: "# access change", other: "# access changes" })} (${list})`,
      );
    case "restore":
      return i18n._(msg`${plural(count, { one: "# restore", other: "# restores" })} (${list})`);
    case "backup":
      return i18n._(msg`${plural(count, { one: "# backup", other: "# backups" })}`);
    case "restart": {
      const [server] = item.servers;
      if (item.servers.length === 1 && server !== undefined) {
        const name = server.name;
        return i18n._(
          msg`${name} was restarted ${plural(count, { one: "once", other: "# times" })}`,
        );
      }
      return i18n._(msg`${plural(count, { one: "# restart", other: "# restarts" })}`);
    }
  }
}

const linkClass =
  "rounded-xs font-medium break-words hyphens-none text-foreground underline decoration-foreground/25 underline-offset-3 hover:text-primary hover:decoration-current focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/** The link of one item: the filtered audit log for its readers, else the server's activity. */
function ItemLink({
  item,
  since,
  audit,
  children,
}: {
  item: Item;
  since: string;
  audit: boolean;
  children: ReactNode;
}) {
  if (item.kind === "outage") {
    const [only] = item.outages;
    return item.outages.length === 1 && only !== undefined ? (
      <Link to="/admin/nodes/$nodeId" params={{ nodeId: only.nodeId }} className={linkClass}>
        {children}
      </Link>
    ) : (
      <Link to="/admin/nodes" className={linkClass}>
        {children}
      </Link>
    );
  }
  const [top] = item.servers;
  if (audit || top === undefined) {
    return (
      <Link
        to="/admin/activity"
        search={{
          scope: "server",
          since,
          ...(item.event !== undefined ? { event: item.event } : {}),
          ...(item.servers.length === 1 && top !== undefined ? { server_id: top.server_id } : {}),
        }}
        className={linkClass}
      >
        {children}
      </Link>
    );
  }
  return (
    <Link
      to="/servers/$serverId/activity"
      params={{ serverId: top.server_id }}
      search={item.event !== undefined ? { event: item.event } : {}}
      className={linkClass}
    >
      {children}
    </Link>
  );
}

/**
 * The line itself, for the page header's description slot (inline content
 * only: it sits inside the header's paragraph). Loading keeps one quiet bar.
 * A failed summary is `SinceLastVisitError`, below the header.
 */
export function SinceLastVisitLine({
  visit,
  outages,
  now,
}: {
  visit: Extract<VisitState, { status: "loading" | "ready" }>;
  outages?: readonly VisitOutage[];
  now: number;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const audit = canPerform(user, "admin.audit.read");
  const when = visitTime(visit.since, i18n.locale, now);
  const time = (
    <time dateTime={visit.since} title={formatDateTime(visit.since, i18n.locale)}>
      {when}
    </time>
  );
  if (visit.status === "loading") {
    return (
      <span data-since-last-visit="loading" className="inline-flex items-center">
        <span className="sr-only">{t`Loading what happened since your last visit…`}</span>
        <Skeleton aria-hidden="true" className="inline-block h-3.5 w-64 max-w-full align-middle" />
      </span>
    );
  }
  const items = sinceItems(visit.summary, outages ?? NO_OUTAGES, visit.since);
  const { clamped } = visit;
  // Review S2: a cut summary counted only its newest 10,000 events.
  const partial = visit.summary.truncated;
  if (items.length === 0) {
    return (
      <span data-since-last-visit={partial ? "partial" : "quiet"}>
        {partial ? (
          clamped ? (
            <Trans>
              In the last 31 days, since {time}, there was more activity than this overview counts;
              nothing notable among the newest events.
            </Trans>
          ) : (
            <Trans>
              Since {time} there was more activity than this overview counts; nothing notable among
              the newest events.
            </Trans>
          )
        ) : clamped ? (
          <Trans>Nothing notable has happened in the last 31 days, since {time}.</Trans>
        ) : (
          <Trans>Nothing notable has happened since {time}.</Trans>
        )}
      </span>
    );
  }
  const shown = items.slice(0, SINCE_ITEMS_SHOWN);
  const hidden = items.slice(SINCE_ITEMS_SHOWN);
  const more = hidden.reduce((sum, item) => sum + item.count, 0);
  const [rest] = partial ? [hidden[0] ?? shown[0]] : hidden;
  let lead: ReactNode;
  if (clamped) {
    lead = partial ? (
      <Trans>In the last 31 days, since {time}, at least:</Trans>
    ) : (
      <Trans>In the last 31 days, since {time}:</Trans>
    );
  } else {
    lead = partial ? <Trans>Since {time}, at least:</Trans> : <Trans>Since {time}:</Trans>;
  }
  return (
    <span data-since-last-visit={partial ? "items-partial" : "items"}>
      {lead}{" "}
      {shown.map((item, index) => (
        <Fragment key={item.kind}>
          {index > 0 && <Separator />}
          <ItemLink item={item} since={visit.since} audit={audit}>
            {(item.kind === "crash" || item.kind === "outage" || item.kind.endsWith("-fail")) && (
              <StateMark
                state="error"
                className="me-1.5 inline-block size-[0.6875rem] align-[-0.0625rem]"
              />
            )}
            {itemText(i18n, item)}
          </ItemLink>
        </Fragment>
      ))}
      {rest !== undefined && (
        <>
          <Separator />
          <ItemLink item={{ ...rest, event: undefined }} since={visit.since} audit={audit}>
            {partial ? t`and more` : t`and ${more} more`}
          </ItemLink>
        </>
      )}
    </span>
  );
}

function Separator() {
  return (
    <span aria-hidden="true" className="mx-1.5 text-faint-foreground sm:mx-2">
      ·
    </span>
  );
}

/** The summary failed: the app's compact load error, first in the page body. */
export function SinceLastVisitError({
  visit,
  className,
}: {
  visit: Extract<VisitState, { status: "error" }>;
  className?: string;
}) {
  const { t } = useLingui();
  return (
    <LoadError
      compact
      data-since-last-visit="error"
      {...(className !== undefined ? { className } : {})}
      title={t`What happened since your last visit could not be loaded.`}
      onRetry={visit.retry}
    />
  );
}
