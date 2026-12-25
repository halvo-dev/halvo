// TASK-0280, Alpenglow: one node on /admin/nodes as a panel. State and name
// first, then CPU, memory and data disk as the usage meters of every other
// page (one colour per metric, amber from 85 %, red from 95 %), the CPU line of
// the last hour (GET …/nodes/{node_id}/stats; a panel without the endpoint
// answers 501, which only hides the line), what an offline node needs, and
// the quiet facts: servers, ports, daemon version, last report. The node page
// opens with the same meters (`NodeMeters`).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ExternalLinkIcon, KeyRoundIcon, WrenchIcon } from "lucide-react";
import { type ReactNode, useId, useSyncExternalStore } from "react";
import { polylineRuns } from "@/components/charts/chart-model";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { UsageMeter, type UsageValue } from "@/components/ui/usage-meter";
import { useNumber } from "@/features/admin/admin-ui";
import {
  cpuShareSeries,
  logicalCpus,
  nodeCpuPercent,
  nodeDiskUsage,
  nodeMemoryUsage,
  type Usage,
  usagePercent,
} from "@/features/admin-dashboard/relief-model";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { DiskQuotaWarning } from "@/features/nodes/disk-quota-warning";
import { nodeKeys } from "@/features/nodes/node-queries";
import { NODE_STATS_POLL_MS, TagList } from "@/features/nodes/node-remainder";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import { formatPercent } from "@/features/resources/resource-model";
import { NodeSelfUpdateMark } from "@/features/updates/node-self-update";
import { api, isApiError, type Node, unwrap } from "@/lib/api";
import { formatBytes, formatDateTime, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** The operator guide's node section (docs/operator/troubleshooting.md). */
export const NODE_TROUBLESHOOTING_URL =
  "https://github.com/halvo/halvo/blob/main/docs/operator/troubleshooting.md#nodes-and-servers";

/** The sparkline's window: the panel keeps one hour of samples. */
const SPARK_WINDOW_MS = 3_600_000;
/** One page of allocations counts up to this many (the API's page maximum). */
const ALLOCATION_COUNT_LIMIT = 500;

/** The samples of the last hour; only an online node reports any. */
export function useNodeStats(node: Node, allowed = true) {
  return useQuery({
    // The dashboard's key: both share one cache entry and one poll.
    queryKey: [...nodeKeys.detail(node.id), "stats"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/nodes/{node_id}/stats", {
          params: { path: { node_id: node.id } },
        }),
      ),
    enabled: allowed && node.status === "online",
    refetchInterval: NODE_STATS_POLL_MS,
    retry: false,
  });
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

/** A fact of the card: a quiet label over its value. */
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
    <div className={cn("flex min-w-0 flex-col gap-0.5", className)} {...props}>
      <dt className="text-xs break-words text-muted-foreground">{label}</dt>
      <dd className="min-w-0 text-sm break-words tabular-nums">{children}</dd>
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
export const meterColumns = "@3xl:grid-cols-[3fr_5fr_5fr]";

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
  const waiting = loading ? <Skeleton className="ml-auto h-4 w-20" /> : undefined;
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
      />
      <UsageMeter
        id="memory"
        term={t`Memory`}
        metric="memory"
        usage={bytes(nodeMemoryUsage(node, samples))}
        empty={waiting}
      />
      <UsageMeter
        id="disk"
        term={t`Data disk`}
        metric="disk"
        usage={bytes(nodeDiskUsage(node, samples))}
        empty={waiting}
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
 * The CPU line of the last hour, 0–100 % of the node's capacity; gaps over
 * 25 s break the line. Its text names the newest value and the peak.
 */
function CpuSparkline({ node, stats }: { node: Node; stats: ReturnType<typeof useNodeStats> }) {
  const { t, i18n } = useLingui();
  const id = useId();
  if (node.status !== "online") return null;
  const label = <span className="text-xs text-muted-foreground">{t`CPU, last hour`}</span>;
  if (stats.isPending) {
    return (
      <div className="flex flex-col gap-1.5" data-sparkline="loading">
        {label}
        <Skeleton className="h-10 w-full" />
      </div>
    );
  }
  if (stats.isError && stats.data === undefined) {
    return (
      <div className="flex flex-col gap-1" data-sparkline="unavailable">
        {label}
        <p className="text-sm break-words text-muted-foreground">
          {isApiError(stats.error, "not_implemented")
            ? t`This panel keeps no usage history.`
            : t`The usage history could not be loaded.`}
        </p>
      </div>
    );
  }
  const series = cpuShareSeries(node, stats.data?.samples);
  const last = series[series.length - 1];
  if (last === undefined) {
    return (
      <div className="flex flex-col gap-1" data-sparkline="empty">
        {label}
        <p className="text-sm break-words text-muted-foreground">
          {t`No samples yet. They start when the node reports and after a panel restart.`}
        </p>
      </div>
    );
  }
  const peak = series.reduce((max, point) => Math.max(max, point.value), 0);
  const current = formatPercent(last.value, i18n.locale, 0);
  const highest = formatPercent(peak, i18n.locale, 0);
  const runs = polylineRuns(series, last.at, SPARK_WINDOW_MS, 100);
  return (
    <figure className="m-0 flex min-w-0 flex-col gap-1.5" data-sparkline="">
      <figcaption
        id={`${id}-caption`}
        className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5"
      >
        {label}
        <span className="text-xs text-muted-foreground tabular-nums">
          {t`now ${current} · peak ${highest}`}
        </span>
      </figcaption>
      <svg
        viewBox="0 0 300 80"
        preserveAspectRatio="none"
        aria-hidden="true"
        focusable="false"
        className="block h-9 w-full overflow-visible border-b"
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
    </figure>
  );
}

/** What an offline or waiting node needs, with where to look. */
function NodeAttention({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  if (node.status === "online") return null;
  if (node.status === "pending_enrollment") {
    return (
      <p
        className="rounded-lg border border-dashed border-border-strong px-3.5 py-2.5 text-sm break-words text-muted-foreground"
        data-attention="pending"
      >
        <Trans>
          The daemon has not connected yet. Run the enrollment command on the node; a new token
          gives you a fresh command.
        </Trans>
      </p>
    );
  }
  const since =
    node.last_seen_at !== null ? formatDateTime(node.last_seen_at, i18n.locale) : undefined;
  return (
    <div
      className="flex min-w-0 flex-col gap-2 rounded-lg border border-danger-line bg-danger-soft px-3.5 py-3 text-sm"
      data-attention="offline"
    >
      <p className="font-semibold break-words text-foreground">
        {since !== undefined ? t`No connection since ${since}` : t`The daemon has never connected`}
      </p>
      <NodeTroubleshootingSteps />
    </div>
  );
}

/**
 * What to check on a node that does not report (TASK-0434: the one copy of
 * these steps, shared by the node card and the incident callout).
 */
export function NodeTroubleshootingSteps() {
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
      <a
        href={NODE_TROUBLESHOOTING_URL}
        target="_blank"
        rel="noopener noreferrer"
        className="inline-flex max-w-full items-center gap-1.5 self-start rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
      >
        {t`Troubleshooting nodes`}
        <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
        <span className="sr-only">{t`(opens in a new tab)`}</span>
      </a>
    </>
  );
}

/** When the node last reported, or since when it is gone. */
function SeenFact({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const seen =
    node.last_seen_at !== null ? formatDateTime(node.last_seen_at, i18n.locale) : undefined;
  if (node.status === "online") {
    return (
      <Fact label={t`Last report`} data-fact="seen">
        {seen !== undefined ? (
          <time dateTime={node.last_seen_at ?? undefined}>{seen}</time>
        ) : (
          <NoData />
        )}
      </Fact>
    );
  }
  return (
    <Fact label={node.status === "offline" ? t`Offline since` : t`Last report`} data-fact="seen">
      {seen !== undefined ? (
        <time dateTime={node.last_seen_at ?? undefined}>{seen}</time>
      ) : (
        <span className="text-muted-foreground">{t`Never connected`}</span>
      )}
    </Fact>
  );
}

export function NodeCard({
  node,
  issuing,
  onNewToken,
}: {
  node: Node;
  /** A token request for some node is running (all token buttons wait). */
  issuing: boolean;
  onNewToken: (node: Node, trigger: HTMLButtonElement) => void;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const stats = useNodeStats(node);
  const nodeName = node.name;

  return (
    <article
      aria-labelledby={headingId}
      data-node={node.id}
      data-node-status={node.status}
      className="@container flex h-full min-w-0 flex-col gap-4 rounded-xl border bg-card px-4 py-4 sm:px-[23px] sm:pt-5"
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
        <p translate="no" className="text-[13px] leading-5 break-all text-muted-foreground">
          {node.public_url}
        </p>
        {(node.tags?.length ?? 0) > 0 && (
          <div className="mt-1">
            <TagList tags={node.tags ?? []} />
          </div>
        )}
      </header>

      <NodeAttention node={node} />
      <NodeMeters node={node} stats={stats} className={meterColumns} />
      <CpuSparkline node={node} stats={stats} />
      <DiskQuotaWarning node={node} />
      <NodeSelfUpdateMark nodeId={node.id} />

      <dl className="mt-auto grid min-w-0 grid-cols-[2fr_3fr] gap-x-5 gap-y-3 border-t pt-3.5 @xl:grid-cols-[1fr_1fr_1fr_1.8fr]">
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
      </dl>
      <footer className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <p
          className="min-w-0 text-xs break-words text-muted-foreground"
          data-userns={String(node.userns_remap ?? "unknown")}
        >
          {node.userns_remap === true
            ? t`User namespaces: remapped`
            : node.userns_remap === false
              ? t`User namespaces: not remapped`
              : t`User namespaces: unknown until the daemon connects`}
        </p>
        <Button
          variant="ghost"
          size="sm"
          className="-mx-2.5 text-muted-foreground hover:text-foreground pointer-coarse:min-h-11"
          disabled={issuing}
          onClick={(event) => onNewToken(node, event.currentTarget)}
          aria-label={t`New enrollment token for ${nodeName}`}
        >
          <KeyRoundIcon aria-hidden="true" />
          <Trans>New enrollment token</Trans>
        </Button>
      </footer>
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

/** A card-shaped placeholder while the list loads. */
export function NodeCardSkeleton() {
  return (
    <div className="@container flex min-w-0 flex-col gap-4 rounded-xl border bg-card px-4 py-4 sm:px-[23px] sm:py-5">
      <div className="flex flex-col gap-2">
        <Skeleton className="h-5 w-40 max-w-full" />
        <Skeleton className="h-3.5 w-56 max-w-full" />
      </div>
      <div className="grid grid-cols-1 gap-x-6 gap-y-3.5 @3xl:grid-cols-[3fr_5fr_5fr]">
        {["cpu", "memory", "disk"].map((key) => (
          <div key={key} className="flex flex-col gap-2">
            <Skeleton className="h-4 w-full" />
            <Skeleton className="h-[5px] w-full rounded-full" />
          </div>
        ))}
      </div>
      <Skeleton className="h-9" />
      <div className="grid grid-cols-2 gap-3 border-t pt-3.5 @xl:grid-cols-4">
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
      </div>
    </div>
  );
}
