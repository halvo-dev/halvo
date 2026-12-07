// TASK-0434 (design critique 2026-12-05, P1-4): the one answer when a node
// stops responding. One `Callout` at the top of the server frame and on
// `/admin`: the cause, since when (relative, the absolute time in the
// `<time>` title), the affected servers as state marks (dashboard) or this
// server (server page), "Open node" for whoever may read the node (otherwise
// "let the operator know"), and the node page's troubleshooting steps behind
// `details`. Several nodes collapse into one callout with a count. When the
// node is back the callout turns into one success line with the length of the
// outage, until it is dismissed or the page is left. The data comes from the
// callers (server frame, dashboard); this file only draws and keeps time.
//
// TASK-0455 (SPEC-0015 D36, "Nachtwache"): the callout carries the silent
// node's terrain (the dashed coast and its dotted ghost rings) instead of an
// icon, the minutes count on quietly once a minute (no live region), and a
// single outage under a day is drawn as a dashed line from the last contact
// to now. The recovery line keeps that line with its end, and the stored
// window (`last_outage_*`) brings it back after a reload until it is
// dismissed.
//
// AC-02b (review B1): the panel exposes no start time, so a node that looks
// silent may only be waiting for its first report after a panel restart.
// The alarm therefore needs a confirmation (`useConfirmedSilence`): for
// node readers an open stored window (D36), otherwise two minutes
// (`INCIDENT_CALM_MS`) of this page's own observation, counted from the
// first read that showed the silence (not from `last_seen_at`). Until then a calm, neutral note. A recovery line comes
// only from a finished stored window (both D36 fields), which the panel
// never writes for a gap that began before it started.
import type { I18n } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { type ReactNode, useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { type MapState, StateMark } from "@/components/ui/state-mark";
import { Relief } from "@/features/admin-dashboard/relief";
import { reliefSeed } from "@/features/admin-dashboard/relief-model";
import { formatDateTime, getDisplayTimeZone, subscribeMinute } from "@/lib/format";
import { cn } from "@/lib/utils";

/** How often a page with an open incident rereads the node (a node reports every 30 s). */
export const INCIDENT_POLL_MS = 10_000;

/** Affected servers named in the callout; the rest is a count. */
export const INCIDENT_SERVERS_SHOWN = 4;

/**
 * AC-02b (TASK-0455): this page must watch a silent node this long before it
 * alarms (four heartbeats; after a panel restart a node reports within 30 s).
 */
export const INCIDENT_CALM_MS = 2 * 60_000;

/** How long after its end a stored outage still shows as the recovery line. */
export const RECOVERY_KEEP_MS = 24 * 60 * 60_000;

/** The outage line is drawn for outages shorter than this; longer ones count in days. */
const OUTAGE_LINE_MAX_MS = 24 * 60 * 60_000;

/** Silent nodes drawn as terrain in a callout for several; the rest is "+N". */
const RELIEFS_SHOWN = 3;

export interface IncidentNode {
  id: string;
  /** Absent when the caller may not read the node (a server owner). */
  name: string | undefined;
  /** The node's last report (`last_seen_at`); null when it never reported. */
  since: string | null;
  /**
   * The panel confirms the outage: an open stored window (D36
   * `last_outage_started_at` set, `last_outage_ended_at` null), for viewers
   * who may read the node. The alarm then needs no observation of the page.
   */
  panelConfirmed?: boolean;
}

export interface AffectedServer {
  id: string;
  name: string;
  state: MapState;
  /** The state's label, e.g. "State unknown". */
  stateLabel: string;
}

export interface AffectedSummary {
  servers: readonly AffectedServer[];
  total: number;
  atLeast: boolean;
  hidden: boolean;
}

export interface Recovery {
  node: IncidentNode;
  /** The outage in milliseconds, from the last report before it to the first after it. */
  downMs: number;
  /** The first report after the outage, when known (draws the end of the line). */
  endedAt?: string | null;
}

interface Watch {
  /** Per silent node and silence (`id@since`): when this page first saw it silent. */
  silent: Readonly<Record<string, number>>;
  /** The time of the latest observation or timer. */
  clock: number;
}

const silenceKey = (node: IncidentNode) => `${node.id}@${node.since ?? ""}`;

/** Whether the silence is confirmed (pure, for tests). */
export function silenceConfirmed(
  node: IncidentNode,
  watch: Pick<Watch, "silent">,
  now: number,
): boolean {
  // The panel's open stored window (D36) confirms it at once.
  if (node.panelConfirmed === true) return true;
  // Otherwise only two minutes of this page's own watch (re-check B1a: an
  // earlier online read proves nothing about a panel restart in between).
  const first = watch.silent[silenceKey(node)];
  return first !== undefined && now - first >= INCIDENT_CALM_MS;
}

/**
 * AC-02b (review B1): the silent nodes whose alarm is confirmed. The first
 * silent observation is recorded after each change of the nodes (an effect,
 * with the real clock); a timer re-renders when the next silence is due.
 */
export function useConfirmedSilence(down: readonly IncidentNode[]): ReadonlySet<string> {
  const [watch, setWatch] = useState<Watch>(() => ({ silent: {}, clock: 0 }));
  const downKey = down.map(silenceKey).join(",");
  useEffect(() => {
    const at = Date.now();
    setWatch((current) => {
      const silent: Record<string, number> = {};
      for (const key of downKey === "" ? [] : downKey.split(",")) {
        silent[key] = current.silent[key] ?? at;
      }
      return { silent, clock: at };
    });
  }, [downKey]);
  // Re-render when the earliest pending silence is due.
  const due = Object.values(watch.silent)
    .map((first) => first + INCIDENT_CALM_MS)
    .filter((when) => when > watch.clock);
  const next = due.length > 0 ? Math.min(...due) : undefined;
  useEffect(() => {
    if (next === undefined) return undefined;
    const timer = window.setTimeout(
      () => setWatch((current) => ({ ...current, clock: Date.now() })),
      Math.max(0, next - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [next]);
  const confirmed = new Set<string>();
  for (const node of down) {
    if (silenceConfirmed(node, watch, watch.clock)) confirmed.add(node.id);
  }
  return confirmed;
}

/** A node's stored outage window (SPEC-0015 D36, `Node.last_outage_*`). */
export interface OutageWindow {
  id: string;
  name: string | undefined;
  startedAt: string | null | undefined;
  endedAt: string | null | undefined;
}

/**
 * The finished outages that show as recovery lines (the only source of
 * one, review B1): every valid stored window (ended after it started) that
 * ended less than `RECOVERY_KEEP_MS` ago. The panel stores only gaps of at
 * least 45 s, each of them a confirmed outage (re-check B3), so a short one
 * (75 s) gets its line too; the two-minute grace is only for unconfirmed
 * silence.
 */
export function storedRecoveries(windows: readonly OutageWindow[], now: number): Recovery[] {
  const result: Recovery[] = [];
  for (const window of windows) {
    const { startedAt, endedAt } = window;
    if (startedAt == null || endedAt == null) continue;
    const start = Date.parse(startedAt);
    const end = Date.parse(endedAt);
    if (Number.isNaN(start) || Number.isNaN(end) || end <= start) continue;
    if (now - end > RECOVERY_KEEP_MS) continue;
    const downMs = end - start;
    result.push({ node: { id: window.id, name: window.name, since: startedAt }, downMs, endedAt });
  }
  return result;
}

/** Milliseconds between two ISO times; 0 when either is missing or the order is wrong. */
export function outageMs(from: string | null, to: string | null): number {
  if (from === null || to === null) return 0;
  const start = Date.parse(from);
  const end = Date.parse(to);
  if (Number.isNaN(start) || Number.isNaN(end)) return 0;
  return Math.max(0, end - start);
}

/** An outage's length in the largest sensible unit: minutes below two hours, hours below two days, then days; at least one minute. */
export function outageParts(ms: number): { value: number; unit: "minute" | "hour" | "day" } {
  const minutes = Math.max(1, Math.round(ms / 60_000));
  if (minutes < 120) return { value: minutes, unit: "minute" };
  if (minutes < 48 * 60) return { value: Math.round(minutes / 60), unit: "hour" };
  return { value: Math.round(minutes / (24 * 60)), unit: "day" };
}

/** The compact length for the recovery line ("14 min", "14 Min."). */
export function formatOutage(ms: number, locale: string): string {
  const { value, unit } = outageParts(ms);
  return new Intl.NumberFormat(locale, { style: "unit", unit, unitDisplay: "short" }).format(value);
}

/**
 * The length after "for" / "seit" as a translated plural, because German
 * needs the dative there ("seit 3 Tagen"), which Intl's unit format lacks.
 */
function outageText(i18n: I18n, ms: number): string {
  const { value, unit } = outageParts(ms);
  switch (unit) {
    case "minute":
      return i18n._(msg`${plural(value, { one: "# minute", other: "# minutes" })}`);
    case "hour":
      return i18n._(msg`${plural(value, { one: "# hour", other: "# hours" })}`);
    case "day":
      return i18n._(msg`${plural(value, { one: "# day", other: "# days" })}`);
  }
}

/**
 * The current time, renewed at the start of every minute (one shared timer),
 * so "for 14 minutes" counts on quietly: the callout has no live region, the
 * new number is never announced.
 */
export function useMinuteNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => subscribeMinute(() => setNow(Date.now())), []);
  return now;
}

/** "23:12" in the account's time zone. */
function clockTime(iso: string, locale: string): string {
  const zone = getDisplayTimeZone();
  return new Intl.DateTimeFormat(locale, {
    hour: "2-digit",
    minute: "2-digit",
    ...(zone !== undefined ? { timeZone: zone } : {}),
  }).format(new Date(iso));
}

/**
 * The silent node's terrain (Nachtwache): the dashed coast, the inner rings
 * as dotted ghosts; a calm note shows only the neutral coast. Several nodes:
 * up to three reliefs side by side, then "+N". Decorative: the title says it.
 */
function IncidentMark({
  nodes,
  calm,
  compact,
}: {
  nodes: readonly IncidentNode[];
  calm: boolean;
  compact: boolean;
}) {
  const shown = nodes.slice(0, RELIEFS_SHOWN);
  const more = nodes.length - shown.length;
  return (
    <div
      aria-hidden="true"
      data-incident-relief={nodes.length}
      className={cn(
        "row-span-3 flex items-start gap-1 text-xs text-muted-foreground",
        nodes.length > 1 ? "w-24" : compact ? "w-10" : "w-14 @xl/callout:w-20",
      )}
    >
      {shown.map((node) => (
        <Relief
          key={node.id}
          seed={reliefSeed(node.id)}
          rings={undefined}
          quiet={calm}
          ghost={!calm}
          className="min-w-0 flex-1"
        />
      ))}
      {more > 0 && <span className="shrink-0 self-center">+{more}</span>}
    </div>
  );
}

/**
 * The outage drawn as a line (Nachtwache): dashed from the last contact to
 * now (an open ring) or to the first report after it (a solid success tick,
 * the length in the middle). Decorative: the sentence beside it has the facts.
 */
function OutageLine({
  start,
  end,
  surface,
}: {
  start: string;
  end: string | null;
  /** The surface the middle label sits on, so the dashes stop behind it. */
  surface: "danger" | "success";
}) {
  const { t, i18n } = useLingui();
  return (
    <div
      aria-hidden="true"
      data-outage-line={end === null ? "open" : "closed"}
      className="relative mt-2 h-7 w-full max-w-[35rem] font-mono text-[0.71875rem] leading-none text-muted-foreground tabular-nums"
    >
      <span className="absolute inset-x-0 top-2.5 border-t-[1.5px] border-dashed border-danger-solid" />
      <span className="absolute top-1 left-0 h-3 w-[1.5px] bg-danger-solid" />
      {end === null ? (
        <span className="absolute top-1.5 -right-1 size-2.5 rounded-full border-[1.5px] border-danger-solid bg-danger-soft" />
      ) : (
        <span className="absolute top-1 right-0 h-3 w-0.5 bg-success-solid" />
      )}
      <span className="absolute top-5 left-0">{clockTime(start, i18n.locale)}</span>
      {end !== null && (
        <span
          className={cn(
            "absolute top-0 left-1/2 -translate-x-1/2 px-1.5 font-sans text-xs text-foreground",
            surface === "danger" ? "bg-danger-soft" : "bg-success-soft",
          )}
        >
          {formatOutage(outageMs(start, end), i18n.locale)}
        </span>
      )}
      <span className="absolute top-5 right-0">
        {end === null ? t`now` : clockTime(end, i18n.locale)}
      </span>
    </div>
  );
}

/** "Last contact at 23:12." (today's outage) or "… on 23 Nov 2026, 10:59:00." */
function LastContact({ since, now }: { since: string; now: number }) {
  const { t, i18n } = useLingui();
  if (now - Date.parse(since) < OUTAGE_LINE_MAX_MS) {
    const time = clockTime(since, i18n.locale);
    return <>{t`Last contact at ${time}.`}</>;
  }
  const date = formatDateTime(since, i18n.locale);
  return <>{t`Last contact on ${date}.`}</>;
}

/** "14 minutes" as a `<time>` whose title is the absolute last report. */
function Since({ since, now }: { since: string; now: number }) {
  const { i18n } = useLingui();
  return (
    <time
      dateTime={since}
      title={formatDateTime(since, i18n.locale)}
      className="underline decoration-dotted decoration-from-font underline-offset-3"
    >
      {outageText(i18n, now - Date.parse(since))}
    </time>
  );
}

/** A node's name as an identifier (never translated, mono like everywhere else). */
function NodeName({ children }: { children: string }) {
  return (
    <span translate="no" className="font-mono break-all">
      {children}
    </span>
  );
}

function OutageTitle({ nodes, now }: { nodes: readonly IncidentNode[]; now: number }) {
  const { t } = useLingui();
  const [node] = nodes;
  if (nodes.length > 1 || node === undefined) {
    const count = nodes.length;
    return <>{t`${count} nodes are not responding`}</>;
  }
  const { since } = node;
  if (node.name === undefined) {
    return since !== null ? (
      <Trans>
        The node of this server has not responded for <Since since={since} now={now} />
      </Trans>
    ) : (
      <Trans>The node of this server is not responding</Trans>
    );
  }
  const name = <NodeName>{node.name}</NodeName>;
  return since !== null ? (
    <Trans>
      Node {name} has not responded for <Since since={since} now={now} />
    </Trans>
  ) : (
    <Trans>Node {name} is not responding</Trans>
  );
}

/** The affected servers as state marks with their names; the rest as a count. */
function AffectedServers({
  servers,
  total,
  atLeast,
  hidden,
  several,
}: {
  servers: readonly AffectedServer[];
  total: number;
  atLeast: boolean;
  hidden: boolean;
  several: boolean;
}) {
  const { t } = useLingui();
  // Never a zero the caller cannot know: servers outside the caller's grants.
  if (total === 0 && hidden) return <Trans>The affected servers are not visible to you.</Trans>;
  if (total === 0) {
    return several ? (
      <Trans>No server runs on these nodes.</Trans>
    ) : (
      <Trans>No server runs on it.</Trans>
    );
  }
  const label = atLeast
    ? t`At least ${total} servers affected:`
    : total === 1
      ? t`1 server affected:`
      : t`${total} servers affected:`;
  const shown = servers.slice(0, INCIDENT_SERVERS_SHOWN);
  const more = total - shown.length;
  return (
    // The label on its own line in a narrow callout, beside the names from
    // 36rem; names wrap at their hyphens, not inside a word.
    <span className="flex min-w-0 flex-col gap-1 @xl/callout:flex-row @xl/callout:flex-wrap @xl/callout:items-baseline @xl/callout:gap-x-3">
      <span>{label}</span>
      <ul aria-label={t`Affected servers`} className="flex min-w-0 flex-wrap gap-x-3 gap-y-1">
        {shown.map((server) => (
          <li
            key={server.id}
            className="flex min-w-0 items-center gap-1.5"
            data-incident-server={server.id}
          >
            <StateMark state={server.state} />
            <span className="min-w-0 break-words text-foreground">{server.name}</span>
            <span className="sr-only">{`(${server.stateLabel})`}</span>
          </li>
        ))}
      </ul>
      {more > 0 && <span>{t`and ${more} more`}</span>}
    </span>
  );
}

/** Several nodes: each name with how long it has been silent. */
function NodeList({ nodes, now }: { nodes: readonly IncidentNode[]; now: number }) {
  const { t } = useLingui();
  return (
    <ul aria-label={t`Nodes that are not responding`} className="flex flex-wrap gap-x-4 gap-y-1">
      {nodes.map((node) => (
        <li key={node.id} className="min-w-0" data-incident-node={node.id}>
          <NodeName>{node.name ?? node.id}</NodeName>{" "}
          {node.since !== null ? (
            <Trans>
              for <Since since={node.since} now={now} />
            </Trans>
          ) : (
            <Trans>never reported</Trans>
          )}
        </li>
      ))}
    </ul>
  );
}

export function IncidentCallout({
  nodes,
  scope,
  affected,
  openNode,
  steps,
  confirmed,
  className,
}: {
  /** The nodes that do not respond; nothing renders without one. */
  nodes: readonly IncidentNode[];
  /** `server`: the callout of one server's page; `dashboard`: the panel's. */
  scope: "server" | "dashboard";
  /**
   * Dashboard: the affected servers (all nodes together). `atLeast`: the total
   * is a lower bound (pages or nodes not read, or not visible to the caller);
   * `hidden`: some silent node's servers are outside the caller's grants.
   */
  affected?: AffectedSummary | undefined;
  /** "Open node(s)", a link; absent when the viewer may not read the node. */
  openNode?: ReactNode;
  /** The troubleshooting steps behind `details`; only for node readers. */
  steps?: ReactNode;
  /**
   * The nodes whose silence the page confirmed (`useConfirmedSilence`); the
   * others get the calm note. Without it every node is confirmed.
   */
  confirmed?: ReadonlySet<string> | undefined;
  className?: string;
}) {
  const now = useMinuteNow();
  if (nodes.length === 0) return null;
  const alarming = nodes.filter((node) => confirmed === undefined || confirmed.has(node.id));
  if (alarming.length === 0) {
    return (
      <CalmNote nodes={nodes} now={now} scope={scope} openNode={openNode} className={className} />
    );
  }
  const several = alarming.length > 1;
  const [single] = alarming;
  const compact = scope === "server";
  let description: ReactNode;
  if (scope === "server") {
    description =
      openNode !== undefined ? (
        <Trans>
          Until the node answers again, this server cannot be started, stopped or reached.
        </Trans>
      ) : (
        <Trans>
          Until the node answers again, this server cannot be started, stopped or reached. Please
          let the operator of this panel know.
        </Trans>
      );
  } else {
    const since = !several && single !== undefined ? single.since : null;
    description = (
      <span className="flex min-w-0 flex-col gap-1">
        {since !== null && (
          <span data-incident-meta="">
            <LastContact since={since} now={now} />
            {affected !== undefined && affected.total > 0 && (
              <>
                {" "}
                <Trans>
                  The servers on it are probably still running; the panel cannot reach them.
                </Trans>
              </>
            )}
          </span>
        )}
        {several && <NodeList nodes={alarming} now={now} />}
        {affected !== undefined && <AffectedServers {...affected} several={several} />}
        {since !== null && now - Date.parse(since) < OUTAGE_LINE_MAX_MS && (
          <OutageLine start={since} end={null} surface="danger" />
        )}
      </span>
    );
  }
  return (
    <Callout
      variant="destructive"
      className={className}
      data-incident={several ? "several" : "node"}
      icon={<IncidentMark nodes={alarming} calm={false} compact={compact} />}
      title={<OutageTitle nodes={alarming} now={now} />}
      description={description}
      actions={openNode}
      {...(steps !== undefined
        ? { detailsLabel: <Trans>How to fix this</Trans>, details: steps }
        : {})}
    />
  );
}

/**
 * AC-02b: a node silent for less than two minutes. No alarm colour, no
 * steps; it says what the panel knows and that it is waiting.
 */
function CalmNote({
  nodes,
  now,
  scope,
  openNode,
  className,
}: {
  nodes: readonly IncidentNode[];
  now: number;
  scope: "server" | "dashboard";
  openNode: ReactNode;
  className: string | undefined;
}) {
  const { t } = useLingui();
  const [node] = nodes;
  let title: ReactNode;
  if (nodes.length > 1 || node === undefined) {
    const count = nodes.length;
    title = t`${count} nodes are not reporting right now`;
  } else if (node.name === undefined) {
    title = <Trans>The node of this server is not reporting right now</Trans>;
  } else {
    const name = <NodeName>{node.name}</NodeName>;
    title = <Trans>Node {name} is not reporting right now</Trans>;
  }
  const since = nodes.length === 1 && node !== undefined ? node.since : null;
  return (
    <Callout
      className={className}
      data-incident="calm"
      icon={<IncidentMark nodes={nodes} calm compact={scope === "server"} />}
      title={title}
      description={
        <span>
          {since !== null && (
            <>
              <LastContact since={since} now={now} />{" "}
            </>
          )}
          <Trans>
            The panel is waiting for its next report; after a panel restart this takes up to a
            minute.
          </Trans>
        </span>
      }
      actions={openNode}
    />
  );
}

/** Where this browser remembers dismissed recovery lines (a viewer convenience). */
const DISMISSED_KEY = "halvo.dismissed-recoveries";
const DISMISSED_MAX = 50;

/** One outage: the node and the start of its silence (D36's `last_outage_started_at`). */
function recoveryKey(recovery: Recovery): string {
  return `${recovery.node.id}@${recovery.node.since ?? ""}`;
}

function readDismissed(): readonly string[] {
  try {
    const parsed: unknown = JSON.parse(window.localStorage.getItem(DISMISSED_KEY) ?? "[]");
    return Array.isArray(parsed) ? parsed.filter((entry) => typeof entry === "string") : [];
  } catch {
    return [];
  }
}

function writeDismissed(keys: readonly string[]): void {
  try {
    window.localStorage.setItem(DISMISSED_KEY, JSON.stringify(keys.slice(-DISMISSED_MAX)));
  } catch {
    // Storage blocked: the line stays dismissed until the page is left.
  }
}

/**
 * The end of the outage (AC-02): one line until it is dismissed or the page is
 * left. Announced once (`role="status"`); fades in, instantly under reduced
 * motion. TASK-0455: the node's terrain is back (two lit rings) and, for an
 * outage under a day, its line runs from the last contact to the return.
 */
export function RecoveryLine({
  recoveries,
  onDismiss,
  className,
}: {
  recoveries: readonly Recovery[];
  onDismiss: () => void;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const [first] = recoveries;
  if (first === undefined) return null;
  let text: ReactNode;
  if (recoveries.length > 1) {
    const count = recoveries.length;
    text = t`${count} nodes are reachable again`;
  } else if (first.node.since === null) {
    // Never reported before: no outage length to give.
    text =
      first.node.name === undefined ? (
        <Trans>The node of this server is reachable again</Trans>
      ) : (
        <Trans>
          <NodeName>{first.node.name}</NodeName> is reachable again
        </Trans>
      );
  } else {
    const duration = formatOutage(first.downMs, i18n.locale);
    text =
      first.node.name === undefined ? (
        <Trans>The node of this server is reachable again ({duration} outage)</Trans>
      ) : (
        <Trans>
          <NodeName>{first.node.name}</NodeName> is reachable again ({duration} outage)
        </Trans>
      );
  }
  const start = recoveries.length === 1 ? first.node.since : null;
  const end = first.endedAt ?? null;
  const line =
    start !== null && end !== null && outageMs(start, end) < OUTAGE_LINE_MAX_MS ? (
      <OutageLine start={start} end={end} surface="success" />
    ) : null;
  return (
    <div
      role="status"
      data-incident="recovered"
      className={cn(
        "grid min-w-0 grid-cols-[2rem_minmax(0,1fr)_auto] items-center gap-x-3 rounded-xl border border-success-solid/40 bg-success-soft py-2 ps-3 pe-2 text-sm sm:grid-cols-[2.5rem_minmax(0,1fr)_auto] sm:ps-3.5",
        "transition-opacity duration-200 ease-out starting:opacity-0 motion-reduce:transition-none",
        className,
      )}
    >
      <div aria-hidden="true" className="flex gap-0.5">
        {recoveries.slice(0, 2).map((recovery) => (
          <Relief
            key={recovery.node.id}
            seed={reliefSeed(recovery.node.id)}
            rings={2}
            className="min-w-0 flex-1"
          />
        ))}
      </div>
      <div className="min-w-0">
        <p className="min-w-0 font-medium break-words">{text}</p>
        {line}
      </div>
      <Button type="button" variant="ghost" size="sm" onClick={onDismiss}>
        <Trans>Dismiss</Trans>
      </Button>
    </div>
  );
}

/**
 * The recovery lines (AC-02): the finished outages the panel stored (D36,
 * `storedRecoveries`), except a node that is silent again and the ones
 * dismissed in this browser. Review B1: never made from the page's own
 * observation, so a panel restart, which the panel does not record as an
 * outage, leaves no line.
 */
export function useRecoveries(
  down: readonly IncidentNode[],
  stored: readonly Recovery[],
): { recoveries: readonly Recovery[]; dismiss: () => void } {
  const [dismissed, setDismissed] = useState<readonly string[]>(readDismissed);
  const open = stored.filter(
    (entry) =>
      !down.some((node) => node.id === entry.node.id) && !dismissed.includes(recoveryKey(entry)),
  );
  return {
    recoveries: open,
    dismiss: () => {
      const next = [...dismissed, ...open.map(recoveryKey)];
      setDismissed(next);
      writeDismissed(next);
    },
  };
}
