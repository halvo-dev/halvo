// TASK-0280, Alpenglow: one node on /admin/nodes as an entry of the framed
// list. Name and state first, then CPU, memory and data disk as the usage
// meters of every other page (one colour per metric, amber from 85 %, red from
// 95 %), the CPU line of the last hour under the CPU meter (GET
// …/nodes/{node_id}/stats; a panel without the endpoint answers 501, which only
// hides the line) and one line of quiet facts: servers, ports, daemon version,
// last report. A node that is offline or waiting is a row like the others: one
// line with the reason, the steps behind a disclosure. The token action and the
// ways to its ports and settings are in the row's menu.
// The node page opens with the same meters (`NodeMeters`).
import { Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ClockIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  NetworkIcon,
  SettingsIcon,
  TriangleAlertIcon,
  WrenchIcon,
} from "lucide-react";
import { type ReactNode, useId, useRef, useSyncExternalStore } from "react";
import { polylineRuns } from "@/components/charts/chart-model";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenuItem,
  DropdownMenuLinkItem,
  DropdownMenuSeparator,
} from "@/components/ui/dropdown-menu";
import { RowMenu } from "@/components/ui/row-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { UsageMeter, type UsageValue } from "@/components/ui/usage-meter";
import { useNumber } from "@/features/admin/admin-ui";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { DiskQuotaLine } from "@/features/nodes/disk-quota-warning";
import { NodeAddress } from "@/features/nodes/node-address";
import { NodeAttentionLine } from "@/features/nodes/node-attention";
import { nodeKeys } from "@/features/nodes/node-queries";
import { NODE_STATS_POLL_MS, TagList } from "@/features/nodes/node-remainder";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import {
  cpuShareSeries,
  logicalCpus,
  nodeCpuPercent,
  nodeDiskUsage,
  nodeMemoryUsage,
  type Usage,
  usagePercent,
} from "@/features/nodes/node-usage";
import { formatPercent } from "@/features/resources/resource-model";
import { NodeSelfUpdateMark, runsAsImage } from "@/features/updates/node-self-update";
import { api, isApiError, type Node, unwrap } from "@/lib/api";
import {
  formatBytes,
  formatDateTime,
  formatListTime,
  getMinute,
  getUnitSystem,
  subscribeMinute,
  subscribeUnitSystem,
} from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** The operator guide's node section (docs/operator/troubleshooting.md). */
export const NODE_TROUBLESHOOTING_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/troubleshooting.md#nodes-and-servers";

/** The sparkline's window: the panel keeps one hour of samples. */
const SPARK_WINDOW_MS = 3_600_000;
/** One page of allocations counts up to this many (the API's page maximum). */
const ALLOCATION_COUNT_LIMIT = 500;

/** The node's samples of the last hour. The dashboard's key: one cache entry and one poll. */
export function nodeStatsQuery(node: Node) {
  return queryOptions({
    queryKey: [...nodeKeys.detail(node.id), "stats"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}/stats", {
          params: { path: { node_id: node.id } },
        }),
      ),
    refetchInterval: NODE_STATS_POLL_MS,
    retry: false,
  });
}

/** The samples for a list entry; only an online node reports any. */
function useNodeStats(node: Node) {
  return useQuery({ ...nodeStatsQuery(node), enabled: node.status === "online" });
}

/** Ports of the node: all of them and those held by a server, counted up to one page. */
function useAllocationCounts(node: Node) {
  const count = (assigned: boolean | undefined) => ({
    queryKey: [
      ...nodeKeys.detail(node.id),
      "allocation-count",
      assigned === undefined ? "all" : String(assigned),
    ] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}/allocations", {
          params: {
            path: { node_id: node.id },
            query: {
              limit: ALLOCATION_COUNT_LIMIT,
              ...(assigned !== undefined ? { assigned } : {}),
            },
          },
        }),
      ),
    retry: false,
  });
  const all = useQuery(count(undefined));
  const used = useQuery(count(true));
  return { all, used };
}

/** A fact of the entry: a quiet label and its value on one line. */
function Fact({
  label,
  children,
  className,
  ...props
}: {
  label: ReactNode;
  children: ReactNode;
  className?: string;
} & Record<`data-${string}`, string>) {
  return (
    <div className={cn("flex min-w-0 items-baseline gap-1.5", className)} {...props}>
      <dt className="shrink-0 text-muted-foreground">{label}</dt>
      <dd className="min-w-0 break-words tabular-nums">{children}</dd>
    </div>
  );
}

function NoData() {
  const { t } = useLingui();
  return (
    <>
      <span aria-hidden="true" className="text-muted-foreground">
        —
      </span>
      <span className="sr-only">{t`No data`}</span>
    </>
  );
}

/** One meter per line, or side by side where "200.2 GiB / 465.7 GiB · 43%" fits next to its name. */
export const meterColumns = "@3xl:grid-cols-[12fr_19fr_19fr]";

/** Whether there is a reading to draw: a node that never reported has none. */
export function hasReading(node: Node): boolean {
  return (
    node.status === "online" ||
    nodeCpuPercent(node, undefined) !== undefined ||
    nodeMemoryUsage(node, undefined) !== undefined ||
    nodeDiskUsage(node, undefined) !== undefined
  );
}

/**
 * CPU, memory and data disk of a node as the usage meters of the app: from
 * the newest sample, else memory and disk from the node's last report. A node
 * without a value says so and draws no bar.
 */
export function NodeMeters({
  node,
  stats,
  className,
}: {
  node: Node;
  stats: Pick<ReturnType<typeof useNodeStats>, "data" | "isLoading">;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const online = node.status === "online";
  const loading = online && stats.isLoading;
  const samples = online ? stats.data?.samples : undefined;
  const cpu = nodeCpuPercent(node, samples);
  const cores = logicalCpus(node);
  const percent = (value: number) => formatPercent(value, i18n.locale, 0);
  const bytes = (usage: Usage | undefined): UsageValue | undefined => {
    if (usage === undefined) return undefined;
    const share = usagePercent(usage);
    return {
      value: formatBytes(usage.used, i18n.locale, units),
      limit: `/ ${formatBytes(usage.total, i18n.locale, units)} · ${percent(share)}`,
      share,
    };
  };
  const waiting = loading ? <Skeleton className="ms-auto h-4 w-20" /> : undefined;
  return (
    <dl className={cn("grid min-w-0 grid-cols-1 gap-x-6 gap-y-3.5", className)} data-node-meters="">
      <UsageMeter
        id="cpu"
        term={t`CPU`}
        metric="cpu"
        usage={
          cpu === undefined
            ? undefined
            : {
                value: percent(cpu),
                limit: cores === 1 ? t`of 1 core` : t`of ${cores} cores`,
                share: cpu,
              }
        }
        empty={waiting ?? <span className="text-muted-foreground">{t`No CPU data`}</span>}
        loading={loading}
      />
      <UsageMeter
        id="memory"
        term={t`Memory`}
        metric="memory"
        usage={bytes(nodeMemoryUsage(node, samples))}
        empty={waiting}
        loading={loading}
      />
      <UsageMeter
        id="disk"
        term={t`Data disk`}
        metric="disk"
        usage={bytes(nodeDiskUsage(node, samples))}
        empty={waiting}
        loading={loading}
      />
    </dl>
  );
}

/** "3" or "≥ 50" when the first page is full (a count beyond one page is not loaded). */
function useCount() {
  const n = useNumber();
  return (count: number, more: boolean) => (more ? `≥ ${n(count)}` : n(count));
}

function ServerCountFact({ node }: { node: Node }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.servers.read", { nodeId: node.id });
  const servers = useInfiniteQuery({
    ...adminServerListQueryOptions("", node.id),
    enabled: allowed,
  });
  const count = useCount();
  if (!allowed) return null;
  const page = servers.data?.pages[0];
  return (
    <Fact label={t`Servers`} data-fact="servers">
      {page !== undefined ? (
        <span className="font-medium">{count(page.data.length, servers.hasNextPage)}</span>
      ) : servers.isPending ? (
        <Skeleton className="h-4 w-8" />
      ) : (
        <NoData />
      )}
    </Fact>
  );
}

function AllocationFact({ node }: { node: Node }) {
  const { t } = useLingui();
  const { all, used } = useAllocationCounts(node);
  const count = useCount();
  const total = all.data;
  const held = used.data;
  return (
    <Fact label={t`Ports assigned`} data-fact="allocations">
      {total !== undefined && held !== undefined ? (
        total.data.length === 0 ? (
          <Link
            to="/admin/nodes/$nodeId/allocations"
            params={{ nodeId: node.id }}
            className="rounded-sm text-muted-foreground hover:text-primary hover:underline hover:underline-offset-4"
          >
            {t`None yet`}
          </Link>
        ) : (
          <Link
            to="/admin/nodes/$nodeId/allocations"
            params={{ nodeId: node.id }}
            className="rounded-sm font-medium hover:text-primary hover:underline hover:underline-offset-4"
          >
            {t`${count(held.data.length, held.next_cursor !== null)} of ${count(total.data.length, total.next_cursor !== null)}`}
          </Link>
        )
      ) : all.isPending || used.isPending ? (
        <Skeleton className="h-4 w-14" />
      ) : (
        <NoData />
      )}
    </Fact>
  );
}

/**
 * The CPU line of the last hour, 0–100 % of the node's capacity, right under
 * the CPU meter; gaps over 25 s break the line. Its text names the peak; the
 * newest value is the meter's.
 */
function CpuSparkline({ node, stats }: { node: Node; stats: ReturnType<typeof useNodeStats> }) {
  const { t, i18n } = useLingui();
  if (node.status !== "online") return null;
  if (stats.isPending) return <Skeleton className="h-6 w-full" data-sparkline="loading" />;
  const note = (state: string, text: string) => (
    <p className="text-xs break-words text-muted-foreground" data-sparkline={state}>
      {text}
    </p>
  );
  if (stats.isError && stats.data === undefined) {
    return note(
      "unavailable",
      isApiError(stats.error, "not_implemented")
        ? t`This panel keeps no usage history.`
        : t`The usage history could not be loaded.`,
    );
  }
  const series = cpuShareSeries(node, stats.data?.samples);
  const last = series[series.length - 1];
  if (last === undefined) {
    return note(
      "empty",
      t`No samples yet. They start when the node reports and after a panel restart.`,
    );
  }
  const peak = series.reduce((max, point) => Math.max(max, point.value), 0);
  const highest = formatPercent(peak, i18n.locale, 0);
  const runs = polylineRuns(series, last.at, SPARK_WINDOW_MS, 100);
  return (
    <figure className="m-0 flex min-w-0 items-end gap-2" data-sparkline="">
      <svg
        viewBox="0 0 300 80"
        preserveAspectRatio="none"
        aria-hidden="true"
        focusable="false"
        className="block h-6 min-w-8 flex-1 overflow-visible border-b"
      >
        {runs.map((points) => (
          <polyline
            key={points}
            points={points}
            className="fill-none stroke-chart-1 [stroke-linejoin:round] [stroke-width:1.5]"
            vectorEffect="non-scaling-stroke"
          />
        ))}
      </svg>
      <figcaption className="shrink-0 text-xs leading-none text-muted-foreground tabular-nums">
        <span className="sr-only">{t`CPU, last hour`}: </span>
        {t`1 h: peak ${highest}`}
      </figcaption>
    </figure>
  );
}

/**
 * Why an offline or waiting node is not there, as one line; the steps and the
 * way back in open below it.
 */
function NodeAttention({ node, action }: { node: Node; action: ReactNode }) {
  const { t, i18n } = useLingui();
  const now = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  if (node.status === "online") return null;
  if (node.status === "pending_enrollment") {
    return (
      <NodeAttentionLine
        tone="neutral"
        icon={<ClockIcon />}
        data-attention="pending"
        reason={<Trans>The daemon has not connected yet.</Trans>}
        label={<Trans>How to connect it</Trans>}
      >
        <p className="break-words text-muted-foreground">
          <Trans>
            Run the enrollment command on the node; a new token gives you a fresh command.
          </Trans>
        </p>
        {action}
      </NodeAttentionLine>
    );
  }
  const seen = node.last_seen_at;
  const since = seen !== null ? formatDateTime(seen, i18n.locale) : undefined;
  return (
    <NodeAttentionLine
      tone="danger"
      icon={<TriangleAlertIcon />}
      data-attention="offline"
      reason={
        <>
          <span className="font-semibold">
            {since !== undefined
              ? t`No connection since ${since}`
              : t`The daemon has never connected`}
          </span>
          {seen !== null && (
            <span className="whitespace-nowrap text-muted-foreground" data-fact="seen">
              {" · "}
              <time dateTime={seen}>{formatListTime(seen, i18n.locale, now)}</time>
            </span>
          )}
        </>
      }
      label={<Trans>How to fix this</Trans>}
    >
      <NodeTroubleshootingSteps>{action}</NodeTroubleshootingSteps>
    </NodeAttentionLine>
  );
}

/**
 * What to check on a node that does not report (TASK-0434: the one copy of
 * these steps, shared by the node list and the node page).
 */
export function NodeTroubleshootingSteps({ children }: { children?: ReactNode }) {
  const { t } = useLingui();
  return (
    <>
      <p className="break-words text-foreground">
        <Trans>
          On the node, check the service with{" "}
          <code translate="no" className="font-mono text-[0.8125rem] break-words">
            systemctl status halvod
          </code>{" "}
          and its log with{" "}
          <code translate="no" className="font-mono text-[0.8125rem] break-words">
            journalctl -u halvod.service
          </code>
          . The node must reach the panel's HTTPS port.
        </Trans>
      </p>
      <div className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-2">
        <a
          href={NODE_TROUBLESHOOTING_URL}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex min-h-6 max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4 pointer-coarse:min-h-11"
        >
          {t`Troubleshooting nodes`}
          <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
          <span className="sr-only">{t`(opens in a new tab)`}</span>
        </a>
        {children}
      </div>
    </>
  );
}

/** When an online node last reported (the others say it in their reason); the full stamp is in the title. */
function SeenFact({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const now = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  const seen = node.last_seen_at;
  if (node.status !== "online") return null;
  return (
    <Fact label={t`Last report`} data-fact="seen">
      {seen !== null ? (
        <time dateTime={seen} title={formatDateTime(seen, i18n.locale)}>
          {formatListTime(seen, i18n.locale, now)}
        </time>
      ) : (
        <NoData />
      )}
    </Fact>
  );
}

/** Name block, readings and the menu; one line of the list from 1024 px. */
const entryColumns = "@5xl:grid-cols-[minmax(14rem,1fr)_minmax(0,3.5fr)_2.125rem]";

export function NodeCard({
  node,
  issuing,
  onNewToken,
}: {
  node: Node;
  /** A token request for some node is running (all token buttons wait). */
  issuing: boolean;
  /** Missing when the viewer may not issue enrollment tokens. */
  onNewToken: ((node: Node, trigger: HTMLButtonElement) => void) | undefined;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const menuRef = useRef<HTMLButtonElement>(null);
  const stats = useNodeStats(node);
  const nodeName = node.name;
  const online = node.status === "online";

  return (
    <article
      aria-labelledby={headingId}
      data-node={node.id}
      data-node-status={node.status}
      className={cn(
        "@container min-w-0 px-4 py-3.5 sm:px-[23px]",
        node.status === "offline" && "bg-danger-soft",
      )}
    >
      <div
        className={cn(
          "grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-x-3 gap-y-3.5 @5xl:gap-x-6",
          entryColumns,
        )}
      >
        <header className="flex min-w-0 flex-col gap-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5">
            <h3 id={headingId} className="min-w-0 text-base leading-6 font-semibold">
              <Link
                to="/admin/nodes/$nodeId"
                params={{ nodeId: node.id }}
                translate="no"
                className="rounded-sm break-words hyphens-none underline-offset-4 hover:text-primary hover:underline"
              >
                {node.name}
              </Link>
            </h3>
            <NodeStatusBadge status={node.status} />
            {node.maintenance_mode === true && <MaintenanceBadge />}
          </div>
          <p className="text-[13px] leading-5 text-muted-foreground">
            <NodeAddress address={node.public_url} />
          </p>
          {(node.tags?.length ?? 0) > 0 && (
            <div className="mt-1">
              <TagList tags={node.tags ?? []} />
            </div>
          )}
        </header>
        <div className="-mt-1.5 -me-2 @5xl:col-start-3">
          <RowMenu label={t`Actions for ${nodeName}`} triggerRef={menuRef}>
            <DropdownMenuLinkItem
              render={<Link to="/admin/nodes/$nodeId/allocations" params={{ nodeId: node.id }} />}
            >
              <NetworkIcon aria-hidden="true" />
              <Trans>Ports</Trans>
            </DropdownMenuLinkItem>
            <DropdownMenuLinkItem
              render={
                <Link
                  to="/admin/nodes/$nodeId"
                  params={{ nodeId: node.id }}
                  search={{ tab: "settings" }}
                />
              }
            >
              <SettingsIcon aria-hidden="true" />
              <Trans>Settings</Trans>
            </DropdownMenuLinkItem>
            {onNewToken !== undefined && (
              <>
                <DropdownMenuSeparator />
                {/* The dialog gives the focus back to the menu button. */}
                <DropdownMenuItem
                  disabled={issuing}
                  onClick={() => {
                    if (menuRef.current !== null) onNewToken(node, menuRef.current);
                  }}
                >
                  <KeyRoundIcon aria-hidden="true" />
                  <Trans>New enrollment token</Trans>
                </DropdownMenuItem>
              </>
            )}
          </RowMenu>
        </div>

        <div className="col-span-2 flex min-w-0 flex-col gap-3 @5xl:col-span-1 @5xl:col-start-2 @5xl:row-start-1">
          <NodeAttention
            node={node}
            action={
              onNewToken !== undefined && (
                <Button
                  variant="outline"
                  size="wrap"
                  className="keeps-label"
                  aria-disabled={issuing}
                  aria-label={t`New enrollment token for ${nodeName}`}
                  onClick={(event) => {
                    if (!issuing) onNewToken(node, event.currentTarget);
                  }}
                >
                  <KeyRoundIcon aria-hidden="true" />
                  <Trans>New enrollment token</Trans>
                </Button>
              )
            }
          />
          {hasReading(node) && <NodeMeters node={node} stats={stats} className={meterColumns} />}
          <div
            className={cn(
              "grid min-w-0 grid-cols-1 items-end gap-x-6 gap-y-3",
              online && meterColumns,
            )}
          >
            <CpuSparkline node={node} stats={stats} />
            <dl
              className={cn(
                "flex min-w-0 flex-wrap gap-x-5 gap-y-1 text-[13px] leading-5",
                online && "@3xl:col-span-2",
              )}
            >
              <ServerCountFact node={node} />
              <AllocationFact node={node} />
              <Fact label={t`Daemon`} data-fact="daemon">
                {node.daemon_version !== null ? (
                  <span translate="no" className="break-all">
                    {node.daemon_version}
                  </span>
                ) : (
                  <NoData />
                )}
              </Fact>
              <SeenFact node={node} />
              {/* The remapped default and "unknown" are on the node page only. */}
              {node.userns_remap === false && (
                <Fact label={t`User namespaces`} data-fact="userns">
                  {t`Not remapped`}
                </Fact>
              )}
            </dl>
          </div>
          <DiskQuotaLine node={node} />
          {/* A node in a container never updates itself; its page says how to (TASK-0685). */}
          {!runsAsImage(node) && <NodeSelfUpdateMark nodeId={node.id} />}
        </div>
      </div>
    </article>
  );
}

/** The node takes no actions right now; the same badge on the card and the node page. */
export function MaintenanceBadge() {
  const { t } = useLingui();
  return (
    <Badge tone="warning" data-badge="maintenance">
      <WrenchIcon aria-hidden="true" className="size-3" />
      {t`Maintenance`}
    </Badge>
  );
}

/** An entry-shaped placeholder while the list loads. */
export function NodeCardSkeleton() {
  return (
    <div className="@container min-w-0 px-4 py-3.5 sm:px-[23px]">
      <div className={cn("grid min-w-0 grid-cols-1 gap-x-6 gap-y-3.5", entryColumns)}>
        <div className="flex flex-col gap-2">
          <Skeleton className="h-5 w-40 max-w-full" />
          <Skeleton className="h-3.5 w-56 max-w-full" />
        </div>
        <div className="flex min-w-0 flex-col gap-3">
          <div className={cn("grid grid-cols-1 gap-x-6 gap-y-3.5", meterColumns)}>
            {["cpu", "memory", "disk"].map((key) => (
              <div key={key} className="flex flex-col gap-2">
                <Skeleton className="h-4 w-full" />
                <Skeleton className="h-[5px] w-full rounded-full" />
              </div>
            ))}
          </div>
          <Skeleton className="h-6" />
        </div>
      </div>
    </div>
  );
}
