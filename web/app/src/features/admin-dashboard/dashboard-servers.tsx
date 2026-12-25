import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useSyncExternalStore } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import type { UsageValue } from "@/components/ui/usage-meter";
import { QueryFrame } from "@/features/account/account-ui";
import { useNumber } from "@/features/admin/admin-ui";
import { serverMark } from "@/features/admin-dashboard/dashboard-incidents";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { AdminServerRowMenu } from "@/features/admin-servers/admin-server-list-page";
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
const CPU_COLUMN = "hidden @min-[38rem]/servers:table-cell";
/** The shared name link has no width limit of its own, so a long word would run into the state. */
const NAME_CELL = "py-3.5 [&_a]:max-w-full";
const DISK_COLUMN = "hidden @min-[32rem]/servers:table-cell";
const UPTIME_COLUMN = "hidden @min-[47rem]/servers:table-cell";

/** `uptime`: whether the list's API knows when a server started; the admin list's does not. */
function Rows({ uptime, children }: { uptime: boolean; children: ReactNode }) {
  const { t } = useLingui();
  return (
    <div className={serverRowsContainer}>
      <Table
        aria-label={t`Servers`}
        className="table-fixed [--table-inset:12px] max-[580px]:[&_td:not(:first-child)]:px-1.5 max-[580px]:[&_th:not(:first-child)]:px-1.5 sm:[--table-inset:23px]"
      >
        <TableHeader>
          <TableRow>
            <TableHead className="w-[36%] @max-[20rem]/servers:w-[29%] @min-[47rem]/servers:w-[26%]">{t`Server`}</TableHead>
            <TableHead className="w-[29%] whitespace-normal @max-[20rem]/servers:w-[34%] @min-[32rem]/servers:w-[18%] @min-[47rem]/servers:w-[14%]">{t`Status`}</TableHead>
            <TableHead className={CPU_COLUMN}>{t`CPU`}</TableHead>
            <TableHead className="whitespace-normal">{t`Memory`}</TableHead>
            <TableHead className={DISK_COLUMN}>{t`Disk`}</TableHead>
            {uptime && <TableHead className={UPTIME_COLUMN}>{t`Uptime`}</TableHead>}
            <TableHead className="w-12 @max-[20rem]/servers:w-10 @min-[47rem]/servers:w-16">
              <span className="sr-only">{t`Actions`}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>{children}</TableBody>
      </Table>
    </div>
  );
}

const ADMIN_LIST_KEY = ["admin-servers", "dashboard", ROW_LIMIT] as const;
const HISTORY_RANGE = "1h";

export function DashboardServers({
  application,
  total,
  now,
  className,
}: {
  /** Every server the caller administers; otherwise their own and shared ones. */
  application: boolean;
  total: number | undefined;
  now: number;
  className?: string;
}) {
  const { t } = useLingui();
  const n = useNumber();
  return (
    <DashboardPanel
      title={application ? t`Servers` : t`Your servers`}
      count={total === undefined ? undefined : n(total)}
      action={
        <WidgetLink
          to={application ? "/admin/servers" : "/servers"}
          label={application ? t`View all servers` : t`View all your servers`}
        >
          <Trans>View all</Trans>
        </WidgetLink>
      }
      className={className}
      flush
    >
      {application ? <AdminRows now={now} /> : <ClientRows none={total === 0} now={now} />}
    </DashboardPanel>
  );
}

function AdminRows({ now }: { now: number }) {
  const list = useQuery({
    queryKey: ADMIN_LIST_KEY,
    queryFn: () =>
      unwrap(api.GET("/api/application/servers", { params: { query: { limit: ROW_LIMIT } } })),
    retry: false,
  });
  return (
    <ServerListStatus query={list} count={list.data?.data.length}>
      <Rows uptime={false}>
        {list.data?.data.slice(0, ROW_LIMIT).map((server) => (
          <AdminRow key={server.id} server={server} now={now} />
        ))}
      </Rows>
    </ServerListStatus>
  );
}

/** `none`: the counts already say that there is no server. */
function ClientRows({ none, now }: { none: boolean; now: number }) {
  const list = useInfiniteQuery(filteredServerListQueryOptions({ pageSize: ROW_LIMIT }));
  const rows = list.data?.pages[0]?.data;
  if (none || rows?.length === 0) {
    return (
      <p
        className="px-(--card-inset) py-4 text-sm text-muted-foreground"
        data-empty="client-servers"
      >
        <Trans>You have no servers yet. An admin can create one for you.</Trans>
      </p>
    );
  }
  return (
    <ServerListStatus query={list} count={rows?.length}>
      <Rows uptime>
        {rows?.slice(0, ROW_LIMIT).map((server) => (
          <ClientRow key={server.id} server={server} now={now} />
        ))}
      </Rows>
    </ServerListStatus>
  );
}

function ServerListStatus({
  query,
  count,
  children,
}: {
  query: Parameters<typeof QueryFrame>[0]["query"];
  count: number | undefined;
  children: ReactNode;
}) {
  const { t } = useLingui();
  if (!query.isPending && !query.isError) {
    return count === 0 ? (
      <p className="px-(--card-inset) py-4 text-sm text-muted-foreground">{t`No servers yet`}</p>
    ) : (
      children
    );
  }
  return (
    <div className="px-(--card-inset) py-4">
      <QueryFrame
        query={query}
        loadingLabel={t`Loading servers…`}
        errorTitle={t`The servers could not be loaded`}
      >
        {() => children}
      </QueryFrame>
    </div>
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

function AdminRow({ server, now }: { server: AdminServerListItem; now: number }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const deletionLabel = useDeletionStateLabel();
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
  const mark = serverMark(server);
  return (
    <TableRow className="relative" data-server-row={server.id}>
      <TableCell className={NAME_CELL}>
        <ServerNameCell serverId={server.id} name={server.name}>
          {server.primary_allocation !== null && (
            <ServerAddress
              className="mt-1 hidden @min-[38rem]/servers:flex"
              allocation={server.primary_allocation}
              serverName={server.name}
            />
          )}
        </ServerNameCell>
      </TableCell>
      <TableCell>
        <ServerStateCell
          state={server.deletion_state === null ? mark.state : "error"}
          label={
            server.deletion_state === null
              ? i18n._(SERVER_STATE[mark.label])
              : deletionLabel(server.deletion_state)
          }
        />
      </TableCell>
      <UsageCells usage={usage} pending={history.isLoading} failed={history.isError} />
      <TableCell className="px-1 text-right @min-[47rem]/servers:pr-4">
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
    <TableRow className="relative" data-server-row={server.id}>
      <TableCell className={NAME_CELL}>
        <ServerNameCell serverId={server.id} name={server.name} secondary={server.image_label}>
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
      <TableCell>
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
      <TableCell className="px-1 text-right @min-[47rem]/servers:pr-4">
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
    { key: "memory", reading: usage.reading, className: undefined },
    { key: "disk", reading: usage.diskReading, className: DISK_COLUMN },
  ] as const;
  return metrics.map(({ key, reading, className }) => (
    <TableCell key={key} className={cn("min-w-0", className)} aria-busy={pending || undefined}>
      {pending ? (
        <span>
          <Skeleton className="h-4 w-10 max-w-full" />
          <span className="sr-only">{t`Loading resource usage…`}</span>
        </span>
      ) : (
        <span title={failed ? t`Resource usage could not be loaded.` : undefined}>
          <ServerUsageCell
            metric={key}
            usage={usage[key]}
            limit={usage.limits?.[key]}
            reading={reading}
          />
        </span>
      )}
    </TableCell>
  ));
}
