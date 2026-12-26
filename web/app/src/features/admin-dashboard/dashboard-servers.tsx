import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useSyncExternalStore } from "react";
import { LoadError } from "@/components/load-error";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import type { UsageValue } from "@/components/ui/usage-meter";
import type { QueryFrame } from "@/features/account/account-ui";
import { useNumber } from "@/features/admin/admin-ui";
import { serverMark } from "@/features/admin-dashboard/dashboard-incidents";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { AdminServerRowMenu } from "@/features/admin-servers/admin-server-list-page";
import { serverIconSrc } from "@/features/icons/icon-api";
import { formatPercent, isStale, share } from "@/features/resources/resource-model";
import { ServerAddress } from "@/features/servers/server-address";
import { formatUptime, runningSince } from "@/features/servers/server-overview-model";
import { filteredServerListQueryOptions } from "@/features/servers/server-queries";
import {
  QuickPowerStatus,
  ServerRowMenu,
  useQuickPower,
} from "@/features/servers/server-quick-actions";
import {
  phoneRow,
  ServerNameCell,
  ServerStateCell,
  ServerUptimeCell,
  ServerUsageCell,
  serverRowsContainer,
  type UsageReading,
} from "@/features/servers/server-row-cells";
import { useDeletionStateLabel, useServerState } from "@/features/servers/server-ui";
import { type ServerUsage, useServerUsage } from "@/features/servers/server-usage";
import { type AdminServerListItem, api, type Schemas, type Server, unwrap } from "@/lib/api";
import { formatBytes, formatDateTime, getUnitSystem, subscribeUnitSystem } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const ROW_LIMIT = 5;
const NAME_CELL = "py-3.5";
// The status column is as wide as "Status unbekannt" on one line; a rarer,
// longer state ("Löschen fehlgeschlagen") wraps in its pill. On a phone the row
// is the server lists' own (`phoneRow`) and memory is its one value.
const STATUS_COLUMN = "w-42 @min-[47rem]/servers:w-43";
const DISK_COLUMN = "@max-[40rem]/servers:hidden";
const CPU_COLUMN = "hidden @min-[42rem]/servers:table-cell";
const UPTIME_COLUMN = "hidden @min-[50rem]/servers:table-cell";

/** `uptime`: whether the list's API knows when a server started; the admin list's does not. */
function Rows({ uptime, children }: { uptime: boolean; children: ReactNode }) {
  const { t } = useLingui();
  return (
    <div className={serverRowsContainer}>
      <Table aria-label={t`Servers`} className={cn("table-fixed", phoneRow.table)}>
        <TableHeader className={phoneRow.head}>
          <TableRow>
            <TableHead className="w-[36%] @min-[42rem]/servers:w-[30%] @min-[47rem]/servers:w-[26%]">{t`Server`}</TableHead>
            <TableHead className={STATUS_COLUMN}>{t`Status`}</TableHead>
            <TableHead className={CPU_COLUMN}>{t`CPU`}</TableHead>
            <TableHead>{t`Memory`}</TableHead>
            <TableHead className={DISK_COLUMN}>{t`Disk`}</TableHead>
            {uptime && <TableHead className={UPTIME_COLUMN}>{t`Uptime`}</TableHead>}
            <TableHead className="w-12 @min-[47rem]/servers:w-16">
              <span className="sr-only">{t`Actions`}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={phoneRow.body}>{children}</TableBody>
      </Table>
    </div>
  );
}

const ADMIN_LIST_KEY = ["admin-servers", "dashboard", ROW_LIMIT] as const;
const HISTORY_RANGE = "1h";

export function DashboardServers({
  application,
  total,
  counts,
  announced,
  now,
  className,
}: {
  /** Every server the caller administers; otherwise their own and shared ones. */
  application: boolean;
  total: number | undefined;
  /** The panel's own counts of the same servers. */
  counts: Schemas["ServerStateCounts"] | undefined;
  /** The banner already names the caller's own servers, so an empty list does not repeat it. */
  announced?: boolean;
  now: number;
  className?: string;
}) {
  const { t } = useLingui();
  const n = useNumber();
  const adminRow = useAdminRowState();
  const clientRow = useServerState();
  const admin = useQuery({
    queryKey: ADMIN_LIST_KEY,
    queryFn: () =>
      unwrap(api.GET("/api/application/servers", { params: { query: { limit: ROW_LIMIT } } })),
    enabled: application,
    retry: false,
  });
  const client = useInfiniteQuery({
    ...filteredServerListQueryOptions({ pageSize: ROW_LIMIT }),
    enabled: !application,
  });
  const adminServers = admin.data?.data;
  const clientServers = client.data?.pages[0]?.data;
  const title = application ? t`Servers` : t`Your servers`;
  // With every server in the table the head counts what the rows say. The
  // admin list has no install state, so the panel's own counts could name a
  // state that no row shows; they stand in only where the table is an excerpt.
  const rows = application ? adminServers?.map(adminRow) : clientServers?.map(clientRow);
  const complete = rows !== undefined && total !== undefined && rows.length >= total;
  const failed = application ? admin.isError : client.isError;
  // Until the rows are there, a short list could still turn out complete.
  const excerpt = rows !== undefined || failed || (total ?? 0) > ROW_LIMIT;
  return (
    <DashboardPanel
      title={title}
      count={total === undefined ? undefined : n(total)}
      facts={
        total === 0 || rows?.length === 0 ? undefined : (
          <StateSummary
            label={t`Server states`}
            rows={complete ? rows : undefined}
            counts={excerpt ? counts : undefined}
          />
        )
      }
      action={
        <WidgetLink to={application ? "/admin/servers" : "/servers"} label={t`View all: ${title}`}>
          <Trans>View all</Trans>
        </WidgetLink>
      }
      className={className}
      flush
    >
      {application ? (
        <ServerListStatus query={admin} count={adminServers?.length} total={total}>
          <Rows uptime={false}>
            {adminServers?.slice(0, ROW_LIMIT).map((server) => (
              <AdminRow key={server.id} server={server} now={now} />
            ))}
          </Rows>
        </ServerListStatus>
      ) : // The counts may already say that there is no server.
      total === 0 || clientServers?.length === 0 ? (
        <p
          className="px-(--card-inset) py-4 text-sm text-muted-foreground"
          data-empty="client-servers"
        >
          {announced === true ? (
            <Trans>An admin can create one for you.</Trans>
          ) : (
            <Trans>You have no servers yet. An admin can create one for you.</Trans>
          )}
        </p>
      ) : (
        <ServerListStatus query={client} count={clientServers?.length} total={total} uptime>
          <Rows uptime>
            {clientServers?.slice(0, ROW_LIMIT).map((server) => (
              <ClientRow key={server.id} server={server} now={now} />
            ))}
          </Rows>
        </ServerListStatus>
      )}
    </DashboardPanel>
  );
}

const STATE_ORDER: readonly MapState[] = ["running", "starting", "installing", "error", "offline"];

/** The states above zero beside the panel's title; its line is kept while they load. */
function StateSummary({
  label,
  rows,
  counts,
}: {
  label: string;
  rows: readonly { state: MapState; label: string }[] | undefined;
  counts: Schemas["ServerStateCounts"] | undefined;
}) {
  const { t } = useLingui();
  const n = useNumber();
  const entries = new Map<string, { state: MapState; label: string; value: number }>();
  const add = (state: MapState, name: string, value: number) => {
    const before = entries.get(name)?.value ?? 0;
    if (value > 0) entries.set(name, { state, label: name, value: before + value });
  };
  if (rows !== undefined) for (const row of rows) add(row.state, row.label, 1);
  else if (counts !== undefined) {
    add("running", t`Running`, counts.running);
    add("starting", t`Starting or stopping`, counts.starting + counts.stopping);
    add("installing", t`Installing`, counts.installing);
    add("error", t`Suspended`, counts.suspended);
    add("offline", t`Offline`, counts.offline);
    add("offline", t`State unknown`, counts.unknown);
  }
  const shown = [...entries.values()].sort(
    (a, b) => STATE_ORDER.indexOf(a.state) - STATE_ORDER.indexOf(b.state),
  );
  if (shown.length === 0) return <StateSummarySpace />;
  return (
    <ul
      aria-label={label}
      data-widget="servers"
      className="flex min-h-5 min-w-0 flex-wrap gap-x-4 gap-y-1"
    >
      {shown.map((entry) => (
        <li key={entry.label} data-count={entry.state} className="flex items-baseline gap-1.5">
          <StateLabel state={entry.state} pulse={false} className="text-muted-foreground">
            {entry.label}
          </StateLabel>
          <span className="text-[13px] font-[650] tabular-nums">{n(entry.value)}</span>
        </li>
      ))}
    </ul>
  );
}

/** Keeps the line of the states on a phone, so the rows do not move when they arrive. */
export function StateSummarySpace() {
  return <span aria-hidden="true" className="block h-5" />;
}

function ServerListStatus({
  query,
  count,
  total,
  uptime,
  children,
}: {
  query: Parameters<typeof QueryFrame>[0]["query"];
  count: number | undefined;
  /** What the counts say, for as many placeholder rows. */
  total: number | undefined;
  uptime?: boolean;
  children: ReactNode;
}) {
  const { t } = useLingui();
  if (query.isError) {
    return (
      <div className="px-(--card-inset) py-4">
        <LoadError
          title={t`The servers could not be loaded`}
          error={query.error}
          onRetry={() => query.refetch()}
        />
      </div>
    );
  }
  if ((query.isPending ? total : count) === 0) {
    return (
      <p className="px-(--card-inset) py-4 text-sm text-muted-foreground">{t`No servers yet`}</p>
    );
  }
  if (!query.isPending) return children;
  return (
    <div aria-busy="true">
      <p role="status" className="sr-only">{t`Loading servers…`}</p>
      <div aria-hidden="true">
        <ServerRowsSkeleton
          rows={Math.min(total ?? placeholderRows(uptime !== true), ROW_LIMIT)}
          uptime={uptime === true}
        />
      </div>
    </div>
  );
}

/** How many rows to keep free before the counts are known: a network has several, a player often one. */
export function placeholderRows(application: boolean): number {
  return application ? 3 : 1;
}

/**
 * The table with empty rows, as high as rows with a one-line name and an
 * address. The client list (`uptime`) also has a line for the software.
 */
export function ServerRowsSkeleton({ rows, uptime }: { rows: number; uptime: boolean }) {
  return (
    <Rows uptime={uptime}>
      {[0, 1, 2, 3, 4].slice(0, rows).map((key) => (
        <TableRow key={key} className={phoneRow.row}>
          <TableCell className={cn(NAME_CELL, phoneRow.server)}>
            <div className="flex items-start gap-3">
              <Skeleton className="size-[38px] shrink-0 rounded-lg @max-[46rem]/servers:hidden" />
              <div
                className={cn(
                  "flex min-w-0 flex-1 flex-col gap-2.5",
                  uptime ? "h-[38px] @min-[38rem]/servers:h-[66px]" : "@min-[38rem]/servers:h-12",
                )}
              >
                <Skeleton className="my-0.5 h-4 w-3/4" />
                <Skeleton
                  className={cn("h-3 w-1/2", !uptime && "hidden @min-[38rem]/servers:block")}
                />
              </div>
            </div>
          </TableCell>
          <TableCell className={phoneRow.state}>
            <Skeleton className="h-6 w-20 max-w-full rounded-full" />
          </TableCell>
          {[CPU_COLUMN, phoneRow.usage, DISK_COLUMN].map((column) => (
            <TableCell key={column} className={column}>
              <UsageCellSkeleton />
            </TableCell>
          ))}
          {uptime && (
            <TableCell className={UPTIME_COLUMN}>
              <Skeleton className="h-4 w-12 max-w-full" />
            </TableCell>
          )}
          <TableCell className={phoneRow.menu}>
            <span className="block h-[34px] w-[34px] pointer-coarse:size-11" />
          </TableCell>
        </TableRow>
      ))}
    </Rows>
  );
}

/** As high as a value with its bar. */
function UsageCellSkeleton() {
  return (
    <span className="flex h-[29px] flex-col justify-between py-0.5">
      <Skeleton className="h-3.5 w-14 max-w-full" />
      <Skeleton className="h-[5px] w-full max-w-[110px]" />
    </span>
  );
}

const SERVER_STATE = {
  running: msg`Running`,
  starting: msg`Starting`,
  stopping: msg`Stopping`,
  offline: msg`Offline`,
  unknown: msg`State unknown`,
  suspended: msg`Suspended`,
};

/** What a row of the admin list says about its server. */
function useAdminRowState(): (server: AdminServerListItem) => { state: MapState; label: string } {
  const { i18n } = useLingui();
  const deletionLabel = useDeletionStateLabel();
  return (server) => {
    if (server.deletion_state !== null) {
      return { state: "error", label: deletionLabel(server.deletion_state) };
    }
    const mark = serverMark(server);
    return { state: mark.state, label: i18n._(SERVER_STATE[mark.label]) };
  };
}

function AdminRow({ server, now }: { server: AdminServerListItem; now: number }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const state = useAdminRowState()(server);
  const canRead = canPerform(user, "admin.servers.read", { nodeId: server.node_id });
  const history = useQuery({
    queryKey: ["admin-servers", "history", server.id, server.node_id, HISTORY_RANGE] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/servers/{server_id}/resources/history", {
          params: { path: { server_id: server.id }, query: { range: HISTORY_RANGE } },
        }),
      ),
    enabled: canRead,
    retry: false,
  });
  const running =
    server.runtime_state === "running" && !server.suspended && server.deletion_state === null;
  const usage = useHistoryUsage(
    canRead && history.isSuccess ? history.data : undefined,
    running,
    now,
  );
  return (
    <TableRow className={cn("relative", phoneRow.row)} data-server-row={server.id}>
      <TableCell className={cn(NAME_CELL, phoneRow.server)}>
        <ServerNameCell serverId={server.id} name={server.name} picture={serverIconSrc(server)}>
          {server.primary_allocation !== null && (
            <ServerAddress
              className="mt-1 hidden @min-[38rem]/servers:flex"
              allocation={server.primary_allocation}
              serverName={server.name}
            />
          )}
        </ServerNameCell>
      </TableCell>
      <TableCell className={phoneRow.state}>
        <ServerStateCell {...state} />
      </TableCell>
      <UsageCells usage={usage} pending={history.isLoading} failed={history.isError} />
      <TableCell className={cn("px-1 text-right @min-[47rem]/servers:pr-4", phoneRow.menu)}>
        <div className="relative z-10 inline-flex">
          <AdminServerRowMenu server={server} />
        </div>
        {history.isError && (
          <span className="sr-only">{t`Resource usage could not be loaded.`}</span>
        )}
      </TableCell>
    </TableRow>
  );
}

function ClientRow({ server, now }: { server: Server; now: number }) {
  const { t, i18n } = useLingui();
  const state = useServerState()(server);
  const usage = useServerUsage(server, now);
  const power = useQuickPower(server);
  const since = runningSince(server);
  const diskAt = server.resources?.disk_measured_at ?? undefined;
  const diskAge = diskAt !== undefined ? formatUptime(diskAt, now, i18n.locale) : undefined;
  return (
    <TableRow className={cn("relative", phoneRow.row)} data-server-row={server.id}>
      <TableCell className={cn(NAME_CELL, phoneRow.server)}>
        <ServerNameCell
          serverId={server.id}
          name={server.name}
          picture={serverIconSrc(server)}
          secondary={server.image_label}
        >
          {server.primary_allocation !== null && (
            <ServerAddress
              className="mt-1 hidden @min-[38rem]/servers:flex"
              allocation={server.primary_allocation}
              serverName={server.name}
            />
          )}
          <QuickPowerStatus server={server} phase={power.phase} />
        </ServerNameCell>
      </TableCell>
      <TableCell className={phoneRow.state}>
        <ServerStateCell {...state} />
      </TableCell>
      <UsageCells
        usage={{
          ...usage,
          diskReading:
            diskAt !== undefined && diskAge !== undefined && isStale(diskAt, now)
              ? { kind: "stale", age: diskAge }
              : usage.diskReading,
        }}
      />
      <TableCell className={UPTIME_COLUMN}>
        <ServerUptimeCell
          since={since}
          text={since === undefined ? undefined : formatUptime(since, now, i18n.locale)}
          title={since === undefined ? undefined : formatDateTime(since, i18n.locale)}
          offline={server.runtime_state === "offline"}
        />
      </TableCell>
      <TableCell className={cn("px-1 text-right @min-[47rem]/servers:pr-4", phoneRow.menu)}>
        <div className="relative z-10 inline-flex">
          <ServerRowMenu server={server} power={power} label={t`Actions for ${server.name}`} />
        </div>
      </TableCell>
    </TableRow>
  );
}

type Usage = Omit<ServerUsage, "limits"> & { limits?: ServerUsage["limits"] };

function useHistoryUsage(
  history: Schemas["ResourceHistory"] | undefined,
  running: boolean,
  now: number,
): Usage {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const point = history?.points.at(-1);
  const diskPoint = history?.points.findLast((entry) => entry.disk_bytes !== null);
  const limits = history?.limits;
  const percent = (number: number) => formatPercent(number, i18n.locale, 0);
  const bytes = (number: number) => formatBytes(number, i18n.locale, units);
  const limitLabel = (limit: number | null, format: (number: number) => string) =>
    limit === null ? t`no limit` : `/ ${format(limit)}`;
  const timeState = (time: string): UsageReading => {
    const age = formatUptime(time, now, i18n.locale);
    if (age === undefined) return { kind: "unknown" };
    return isStale(time, now) ? { kind: "stale", age } : { kind: "live" };
  };
  const make = (
    measurement: number | null | undefined,
    limit: number | null,
    format: (number: number) => string,
  ): UsageValue | undefined =>
    measurement == null
      ? undefined
      : {
          value: format(measurement),
          limit: limitLabel(limit, format),
          share: limit === null || limit <= 0 ? undefined : share(measurement, limit),
        };
  return {
    cpu:
      running && limits !== undefined
        ? make(point?.cpu_percent, limits.cpu_percent, percent)
        : undefined,
    memory:
      running && limits !== undefined
        ? make(point?.memory_bytes, limits.memory_bytes, bytes)
        : undefined,
    disk: limits !== undefined ? make(diskPoint?.disk_bytes, limits.disk_bytes, bytes) : undefined,
    reading: !running
      ? { kind: "offline" }
      : point === undefined
        ? { kind: "unknown" }
        : timeState(point.t),
    diskReading: diskPoint === undefined ? { kind: "unknown" } : timeState(diskPoint.t),
    ...(limits === undefined
      ? {}
      : {
          limits: {
            cpu: limitLabel(limits.cpu_percent, percent),
            memory: limitLabel(limits.memory_bytes, bytes),
            disk: limitLabel(limits.disk_bytes, bytes),
          },
        }),
  };
}

function UsageCells({
  usage,
  pending,
  failed,
}: {
  usage: Usage;
  pending?: boolean;
  failed?: boolean;
}) {
  const { t } = useLingui();
  const metrics = [
    { key: "cpu", reading: usage.reading, className: CPU_COLUMN },
    { key: "memory", reading: usage.reading, className: phoneRow.usage },
    { key: "disk", reading: usage.diskReading, className: DISK_COLUMN },
  ] as const;
  return metrics.map(({ key, reading, className }) => (
    <TableCell key={key} className={cn("min-w-0", className)} aria-busy={pending || undefined}>
      {pending ? (
        <span>
          <UsageCellSkeleton />
          <span className="sr-only">{t`Loading resource usage…`}</span>
        </span>
      ) : (
        <span title={failed ? t`Resource usage could not be loaded.` : undefined}>
          <ServerUsageCell
            metric={key}
            phoneLabel={key === "memory" ? t`Memory` : undefined}
            usage={usage[key]}
            limit={usage.limits?.[key]}
            reading={reading}
          />
        </span>
      )}
    </TableCell>
  ));
}
