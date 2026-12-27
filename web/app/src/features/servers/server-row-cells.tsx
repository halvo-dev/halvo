// Alpenglow: the contents of a server row's cells, shared by the server list,
// the admin list and the dashboard. They take plain display values, never an
// API type, so each list shows what its own API carries and nothing else.
//
// Put the table in an element with `serverRowsContainer`: the cells then drop
// what a narrow table has no room for (the picture, the "/ limit" text). The
// row needs `relative`: the name's link covers the whole row, and controls sit
// above it (`relative z-10`).
import { useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { ServerThumb } from "@/components/ui/server-thumb";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import {
  finiteShare,
  UsageBar,
  UsageDash,
  type UsageMetric,
  UsageText,
  type UsageValue,
} from "@/components/ui/usage-meter";
import { cn } from "@/lib/utils";

/** The container the cells measure themselves against. */
export const serverRowsContainer = "@container/servers min-w-0";

/**
 * A server row on a phone (below 40 rem), 66 to 90 px high: the name and one
 * line of facts beside the row menu, then the state and one named usage value.
 * The quick actions are in the row menu only. Shared by both server lists and
 * the dashboard; a longer state moves the value to its own line.
 */
export const phoneRow = {
  table: "@max-[40rem]/servers:block",
  head: "@max-[40rem]/servers:hidden",
  body: "@max-[40rem]/servers:block",
  row: "@max-[40rem]/servers:flex @max-[40rem]/servers:flex-wrap @max-[40rem]/servers:items-center @max-[40rem]/servers:gap-x-3 @max-[40rem]/servers:gap-y-1.5 @max-[40rem]/servers:px-4 @max-[40rem]/servers:py-2",
  server:
    "@max-[40rem]/servers:order-1 @max-[40rem]/servers:block @max-[40rem]/servers:min-w-0 @max-[40rem]/servers:w-auto @max-[40rem]/servers:grow @max-[40rem]/servers:basis-[calc(100%-3.5rem)] @max-[40rem]/servers:p-0",
  menu: "@max-[40rem]/servers:order-2 @max-[40rem]/servers:-my-1 @max-[40rem]/servers:-me-2 @max-[40rem]/servers:block @max-[40rem]/servers:w-auto @max-[40rem]/servers:self-start @max-[40rem]/servers:p-0",
  state:
    "@max-[40rem]/servers:order-3 @max-[40rem]/servers:block @max-[40rem]/servers:w-auto @max-[40rem]/servers:min-w-0 @max-[40rem]/servers:grow @max-[40rem]/servers:p-0",
  usage:
    "@max-[40rem]/servers:order-4 @max-[40rem]/servers:block @max-[40rem]/servers:w-auto @max-[40rem]/servers:min-w-40 @max-[40rem]/servers:grow-[99] @max-[40rem]/servers:basis-40 @max-[40rem]/servers:p-0 @max-[40rem]/servers:empty:hidden",
} as const;

/** Touch screens with a table: the quick actions as a line of the row. On a phone they are in its menu. */
export const touchLineClass = "mt-1 -ms-3 @max-[40rem]/servers:hidden";

/** The name link (24 px target, also beside the copy button); its `::after` covers the nearest `relative` ancestor (row or card). */
export const serverNameLinkClass =
  "min-h-6 max-w-full min-w-0 content-center rounded-sm text-[15px] leading-5 font-[560] break-words hyphens-manual text-foreground after:absolute after:inset-0 after:content-[''] hover:text-primary @max-[40rem]/servers:min-h-5 @max-[40rem]/servers:basis-full @max-[40rem]/servers:text-sm";

/** The picture, the name as the row's link, and the lines below it. */
export function ServerNameCell({
  serverId,
  name,
  picture,
  target,
  secondary,
  compact,
  children,
}: {
  serverId: string;
  name: string;
  /** The address of the server's picture (`serverIconSrc`); without one a drawn tile. */
  picture: string | undefined;
  /** Where the name leads: the server page (default) or its admin page. */
  target?: "server" | "admin" | undefined;
  /** The muted second line, e.g. the software. */
  secondary?: ReactNode;
  /** A low row (long lists): a smaller picture, centred on the name and its second line. */
  compact?: boolean | undefined;
  /** More lines: the address, notices, a status line. */
  children?: ReactNode;
}) {
  return (
    <div className="flex min-w-0 items-start gap-3">
      <ServerThumb
        serverId={serverId}
        src={picture}
        size={compact === true ? "sm" : "md"}
        className={cn("@max-[46rem]/servers:hidden", compact === true && "mt-2")}
      />
      {/* On a phone the facts and notices share one line below the name. */}
      <div className="flex min-w-0 flex-1 flex-col items-start @max-[40rem]/servers:flex-row @max-[40rem]/servers:flex-wrap @max-[40rem]/servers:gap-x-2">
        {target === "admin" ? (
          <Link to="/admin/servers/$serverId" params={{ serverId }} className={serverNameLinkClass}>
            {name}
          </Link>
        ) : (
          <Link to="/servers/$serverId" params={{ serverId }} className={serverNameLinkClass}>
            {name}
          </Link>
        )}
        {secondary !== undefined && (
          <span className="max-w-full min-w-0 text-[13px] leading-[1.125rem] break-words text-muted-foreground has-[>[data-row-id]]:@max-[40rem]/servers:hidden">
            {secondary}
          </span>
        )}
        {children}
      </div>
    </div>
  );
}

/** How long a server has been running, in words ("Running for 29 min"). */
export interface RowUptime {
  text: string;
  /** The start as an ISO time. */
  since: string;
  /** The start as text, for the tooltip. */
  title: string;
}

/** The facts of a row's second line: software · node · access · uptime. */
export function ServerFacts({
  software,
  node,
  access,
  uptime,
  whole,
  nodeClassName,
}: {
  software?: string | undefined;
  node?: string | undefined;
  /** How the viewer reaches the server; `kind` is `data-row-access` for tests. */
  access?: { kind: string; text: string } | undefined;
  /** The uptime in words, for a table without room for its column. */
  uptime?: RowUptime | undefined;
  /** A line that may be cut says all of it in its tooltip. */
  whole?: boolean | undefined;
  /** Hides the node where the table shows it in a column. */
  nodeClassName?: string | undefined;
}) {
  return (
    <span
      data-row-meta=""
      title={
        whole === true
          ? [software, node, access?.text, uptime?.text].filter(Boolean).join(" · ")
          : undefined
      }
    >
      {software}
      {node !== undefined && (
        <span className={nodeClassName} data-row-node="">
          {software !== undefined && " · "}
          {/* Moves to the next line as a whole: "node-1" never breaks at its hyphen. */}
          <span className="inline-block max-w-full hyphens-manual">{node}</span>
        </span>
      )}
      {access !== undefined && (
        <>
          {(software !== undefined || node !== undefined) && " · "}
          <span data-row-access={access.kind}>{access.text}</span>
        </>
      )}
      {uptime !== undefined && (
        <span className="@min-[76rem]/servers:hidden" data-row-uptime="">
          {" · "}
          <time dateTime={uptime.since} title={uptime.title} className="whitespace-nowrap">
            {uptime.text}
          </time>
        </span>
      )}
    </span>
  );
}

/** The state as a pill: map symbol, tint and words. */
export function ServerStateCell({
  state,
  label,
  value,
  children,
}: {
  state: MapState;
  label: string;
  /** The API's state, as `data-state` for tests. */
  value?: string | undefined;
  /** A muted line under the pill. */
  children?: ReactNode;
}) {
  return (
    <span className="flex min-w-0 flex-col items-start gap-0.5">
      <StateLabel
        variant="pill"
        state={state}
        data-state={value}
        className="@max-[78rem]/servers:text-xs @max-[40rem]/servers:px-2 @max-[40rem]/servers:py-0.5"
      >
        {label}
      </StateLabel>
      {children}
    </span>
  );
}

/**
 * Where a usage value comes from. Only `live` is a current value; `stale` is
 * the last one with its age; `offline` and `unknown` have none, which is a
 * dash with the reason, never a zero.
 */
export type UsageReading =
  | { kind: "live" }
  /** `age` in words, e.g. "3 min". */
  | { kind: "stale"; age: string }
  | { kind: "offline" }
  | { kind: "unknown" };

/** One usage value against its limit: the figures and a thin bar in the metric's colour. */
export function ServerUsageCell({
  metric,
  usage,
  limit,
  reading,
  label,
  phoneLabel,
  id,
  wide,
}: {
  metric: UsageMetric;
  usage: UsageValue | undefined;
  /** The limit's text without a value ("/ 8 GiB"), shown after the dash. */
  limit?: string | undefined;
  /** Default: `live` with a value, `unknown` without one. */
  reading?: UsageReading | undefined;
  /** Names the metric above the value, where no column head does. */
  label?: string | undefined;
  /** Names the metric before the value on a phone, where the table has no heads. */
  phoneLabel?: string | undefined;
  /** `data-usage` for tests; the metric by default. */
  id?: string | undefined;
  /** The bar takes the full width (cards) instead of a table cell's 110 px. */
  wide?: boolean | undefined;
}) {
  const { t } = useLingui();
  const kind = reading?.kind ?? (usage === undefined ? "unknown" : "live");
  const dim = kind === "stale";
  const limitText = usage !== undefined ? usage.limit : limit;
  const share = finiteShare(usage?.share);
  return (
    <span
      data-usage={id ?? metric}
      data-reading={kind}
      className={cn(
        "flex min-w-0 flex-col items-start text-sm @max-[40rem]/servers:text-[13px]",
        // A phone row says the age beside the value, not on a line of its own.
        phoneLabel !== undefined &&
          "@max-[40rem]/servers:grid @max-[40rem]/servers:grid-cols-[1fr_auto] @max-[40rem]/servers:items-baseline @max-[40rem]/servers:gap-x-1.5",
      )}
    >
      {label !== undefined && (
        <span className="text-xs leading-4 text-muted-foreground">{label}</span>
      )}
      {/* Value and limit break apart rather than run into the next column (WCAG 1.4.12). */}
      <span className="leading-5 tabular-nums @max-[40rem]/servers:whitespace-nowrap">
        {phoneLabel !== undefined && (
          <span className="me-1.5 hidden text-xs whitespace-nowrap text-muted-foreground @max-[40rem]/servers:inline">
            {phoneLabel}
          </span>
        )}
        {/* "6 GiB / 20 GiB" keeps its order in right-to-left text. */}
        <span dir="ltr" className="*:whitespace-nowrap">
          <UsageText
            usage={
              usage === undefined
                ? undefined
                : { value: usage.value, limit: undefined, share: usage.share }
            }
            dim={dim}
            empty={<UsageDash label={kind === "offline" ? t`Offline` : t`No live values`} />}
          />
          {limitText !== undefined && (
            <>
              {" "}
              <span className="text-[0.93em] text-muted-foreground @max-[54rem]/servers:sr-only">
                {limitText}
              </span>
            </>
          )}
        </span>
      </span>
      {/* No value or no limit, no scale: an empty track would read as "0 %". */}
      {share !== undefined ? (
        <UsageBar
          share={share}
          metric={metric}
          dim={dim}
          className={cn(
            "mt-1 @max-[40rem]/servers:col-span-full",
            wide !== true && "max-w-[110px] @max-[40rem]/servers:max-w-none",
          )}
        />
      ) : (
        <span aria-hidden="true" className="mt-1 block h-[5px] @max-[40rem]/servers:hidden" />
      )}
      {reading?.kind === "stale" && (
        <span
          className={cn(
            "mt-0.5 text-xs leading-4 text-muted-foreground",
            phoneLabel !== undefined &&
              "@max-[40rem]/servers:col-start-2 @max-[40rem]/servers:row-start-1 @max-[40rem]/servers:mt-0",
          )}
        >
          {t`${reading.age} old`}
        </span>
      )}
    </span>
  );
}

/** How long the server has been running, or a dash with the reason. */
export function ServerUptimeCell({
  since,
  title,
  text,
  offline,
  className,
}: {
  /** The start as an ISO time. */
  since?: string | undefined;
  /** The start as text, for the tooltip. */
  title?: string | undefined;
  /** The duration in words, e.g. "2 h 14 min". */
  text?: string | undefined;
  /** The server is not running, so there is no uptime (otherwise it is unknown). */
  offline?: boolean | undefined;
  className?: string | undefined;
}) {
  const { t } = useLingui();
  if (text === undefined) return <UsageDash label={offline === true ? t`Offline` : t`No data`} />;
  return (
    <time
      dateTime={since}
      title={title}
      data-uptime=""
      className={cn("text-muted-foreground tabular-nums", className)}
    >
      {text}
    </time>
  );
}
