import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, WrenchIcon, XIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef, useSyncExternalStore } from "react";
import { CategoryGlyph } from "@/components/category-glyph";
import type { CategoryKind } from "@/components/category-model";
import { LoadError, RetryingNote } from "@/components/load-error";
import { FirstLightSweep, useFirstLight } from "@/components/state-transition";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { UsageText } from "@/components/ui/usage-meter";
import { dropStart } from "@/features/console/power-intent";
import { eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import { useAllNodes } from "@/features/nodes/node-queries";
import { useInstallStateLabel } from "@/features/servers/install-state-badge";
import {
  type CardMeter,
  ServerCard,
  ServerCardGrid,
  ServerCardGridSkeleton,
} from "@/features/servers/server-cards";
import {
  type ServerListLayout as ServerListView,
  useServerListPreferences,
} from "@/features/servers/server-list-preferences";
import {
  compactServerListSearch,
  isServerListFiltered,
  type ServerListSearch,
} from "@/features/servers/server-list-search";
import { ServerListToolbar } from "@/features/servers/server-list-toolbar";
import {
  type EggHint,
  eggCategory,
  formatUptime,
  ROOMY_LIMIT,
  runningSince,
  serverTone,
  setsLimits,
  summarize,
} from "@/features/servers/server-overview-model";
import { filteredServerListQueryOptions } from "@/features/servers/server-queries";
import {
  QuickPowerStatus,
  ServerQuickActions,
  ServerRowMenu,
  startCommandId,
  useQuickPower,
} from "@/features/servers/server-quick-actions";
import { ServerSummaryStrip } from "@/features/servers/server-summary-strip";
import {
  AdvisoryLine,
  formatAddress,
  type ServerAdvisory,
  useAccessText,
  useServerAdvisories,
} from "@/features/servers/server-ui";
import { Meter, type UsageValue, useServerUsage } from "@/features/servers/server-usage";
import { ServersRail } from "@/features/servers/servers-rail";
import { isApiError, type Server } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// TASK-0267 (Nachtrelief, mockup C `servers.html`): one framed table, state
// first as a map symbol with its label, the name with its egg and node below,
// the address in mono, usage right-aligned in tabular figures with a thin
// meter.
//
// TASK-0432 AC-01: ONE layout for any number of servers (TASK-0278's cards for
// one to three servers are gone). With few servers the rows are roomier and
// also show the uptime and the disk; columns and order stay the same. On a
// phone the same row stacks: state, name, one meter, the row menu. The
// skeleton draws exactly this table, so nothing jumps when the data arrives.
// AC-06: `/admin/servers` renders the same `ServerTable`; only the trailing
// columns differ (node and owner instead of CPU and memory).

/** A trailing column of the server table (client: CPU, memory; admin: node, owner). */
export interface ServerTableColumn<T> {
  key: string;
  header: string;
  numeric?: boolean;
  /** Where the column shows, for its head and cells (e.g. "max-md:hidden"). */
  className?: string;
  cell: (item: T) => ReactNode;
  /** The column's fixed width (`table-fixed`), e.g. "w-36". */
  width: string;
  /** The placeholder width in the skeleton. */
  skeleton?: string;
}

/** What one row shows; the table decides where. */
export interface ServerRowParts {
  id: string;
  name: string;
  /** The state as a map symbol with its label (`StateLabel`). */
  state: ReactNode;
  glyph?: CategoryKind | undefined;
  /** Muted facts after the name: egg · node. */
  meta: readonly string[];
  /**
   * How the viewer reaches the server (D22), the last fact of the meta line,
   * in its own element (`data-row-access`) so tests find it apart from the
   * egg and node names. Only when the list mixes access kinds (TASK-0432).
   */
  access?: { kind: NonNullable<Server["access"]>; text: string } | undefined;
  /** A muted line in mono instead of the facts (the admin list's server ID). */
  metaMono?: string | undefined;
  address?: string | undefined;
  advisories?: readonly ServerAdvisory[] | undefined;
  /** Extra muted lines of a roomy row or the admin row (uptime, disk, external ID). */
  note?: ReactNode;
  /** The one meter of the stacked phone row. */
  phoneMeter?: ReactNode;
  /**
   * TASK-0442: the one-time hairline on the row's top edge (`FirstLightSweep`);
   * absolutely placed, it takes no space.
   */
  sweep?: ReactNode;
  /** The row's `role="status"` line (power feedback). */
  status?: ReactNode;
  /** The quick actions group (shown on hover and focus; always on touch). */
  quickActions?: ReactNode;
  /** The row menu, always visible. */
  menu: ReactNode;
}

const cellY = { compact: "py-1.5", roomy: "py-3.5" } as const;

/**
 * Fixed column widths (`table-fixed`): the loading table and the loaded one
 * share every column edge, and a long name wraps instead of pushing columns.
 * The server column takes the rest.
 */
const col = {
  state: "w-36 pl-4 max-sm:hidden",
  server: "max-sm:pl-4",
  address: "w-56 max-xl:hidden",
  actions: "w-14 pr-2",
} as const;

/** True on a touch screen (`pointer: coarse`), where nothing hides behind hover. */
function useCoarsePointer(): boolean {
  return useSyncExternalStore(subscribeCoarse, coarseNow, () => false);
}

const COARSE = "(pointer: coarse)";

function subscribeCoarse(onChange: () => void): () => void {
  if (typeof window.matchMedia !== "function") return () => undefined;
  const query = window.matchMedia(COARSE);
  query.addEventListener("change", onChange);
  return () => query.removeEventListener("change", onChange);
}

function coarseNow(): boolean {
  return typeof window.matchMedia === "function" && window.matchMedia(COARSE).matches;
}

export function ServerTable<T>({
  columns,
  roomy,
  loading,
  children,
}: {
  columns: readonly ServerTableColumn<T>[];
  /** Few servers: roomier rows with the note lines (AC-01). */
  roomy?: boolean;
  /** The loading table (placeholder rows, hidden from assistive technology). */
  loading?: boolean;
  /** `ServerTableRow`s or `ServerTableSkeletonRow`s. */
  children: ReactNode;
}) {
  const { t } = useLingui();
  const pending = loading === true;
  return (
    <TableFrame aria-label={pending ? undefined : t`Servers`} aria-hidden={pending || undefined}>
      <Table
        aria-label={pending ? undefined : t`Servers`}
        className="table-fixed"
        data-server-table={pending ? "skeleton" : roomy === true ? "roomy" : "compact"}
      >
        <ServerTableHead columns={columns} />
        <TableBody>{children}</TableBody>
      </Table>
    </TableFrame>
  );
}

function ServerTableHead<T>({ columns }: { columns: readonly ServerTableColumn<T>[] }) {
  const { t } = useLingui();
  return (
    <TableHeader sticky>
      <TableRow className="hover:bg-transparent">
        <TableHead className={col.state}>{t`State`}</TableHead>
        <TableHead className={col.server}>{t`Server`}</TableHead>
        <TableHead className={col.address}>{t`Address`}</TableHead>
        {columns.map((column) => (
          <TableHead
            key={column.key}
            numeric={column.numeric === true}
            className={cn(column.width, column.className)}
          >
            {column.header}
          </TableHead>
        ))}
        <TableHead className={col.actions}>
          <span className="sr-only">{t`Actions`}</span>
        </TableHead>
      </TableRow>
    </TableHeader>
  );
}

const nameLinkClass =
  "min-w-0 rounded-sm font-semibold break-words text-foreground after:absolute after:inset-0 after:content-[''] hover:underline hover:underline-offset-4";

/**
 * The cells of a row, shared by the loaded and the loading table so both
 * have the same structure, line heights and padding (AC-01).
 */
function RowCells<T>({
  state,
  glyph,
  lines,
  address,
  columns,
  cell,
  actions,
  roomy,
}: {
  state: ReactNode;
  glyph: ReactNode;
  /** The stacked lines of the server cell. */
  lines: ReactNode;
  address: ReactNode;
  columns: readonly ServerTableColumn<T>[];
  cell: (column: ServerTableColumn<T>) => ReactNode;
  actions: ReactNode;
  roomy: boolean;
}) {
  const y = cellY[roomy ? "roomy" : "compact"];
  return (
    <>
      <TableCell className={cn("align-middle", col.state, y)}>{state}</TableCell>
      <TableCell className={cn("min-w-0 align-middle", col.server, y)}>
        <div className="flex min-w-0 items-start gap-2.5">
          {glyph}
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            {/* The stacked phone row: the state leads, above the name. */}
            <span className="mb-1 flex min-h-5 items-center sm:hidden">{state}</span>
            {lines}
          </div>
        </div>
      </TableCell>
      <TableCell className={cn("align-middle", col.address, y)}>{address}</TableCell>
      {columns.map((column) => (
        <TableCell
          key={column.key}
          numeric={column.numeric === true}
          className={cn("align-middle", y, column.width, column.className)}
        >
          {cell(column)}
        </TableCell>
      ))}
      <TableCell className={cn("align-middle", col.actions, roomy ? "py-2" : "py-1")}>
        <div className="flex items-center justify-end gap-0.5">{actions}</div>
      </TableCell>
    </>
  );
}

/** One server row; the caller computes its parts (it may use hooks for them). */
export function ServerTableRow<T>({
  item,
  parts,
  columns,
  admin: adminProp,
  roomy: roomyProp,
}: {
  item: T;
  parts: ServerRowParts;
  columns: readonly ServerTableColumn<T>[];
  /** The name leads to the admin page instead of the server page. */
  admin?: boolean;
  roomy?: boolean;
}) {
  const { t } = useLingui();
  const coarse = useCoarsePointer();
  const admin = adminProp ?? false;
  const roomy = roomyProp ?? false;
  const advisories = parts.advisories ?? [];
  const name = parts.name;
  return (
    // `relative` on the row and the link's ::after make the whole row
    // clickable; the accessible name stays the server name. Controls in the
    // row sit above the overlay (z-10).
    <TableRow className="group/row relative" data-server-row={parts.id}>
      <RowCells
        roomy={roomy}
        columns={columns}
        state={parts.state}
        glyph={
          parts.glyph !== undefined && (
            <CategoryGlyph
              kind={parts.glyph}
              className="mt-0.5 size-[1.125rem] shrink-0 text-muted-foreground max-sm:hidden"
            />
          )
        }
        lines={
          <>
            {parts.sweep}
            {admin ? (
              <Link
                to="/admin/servers/$serverId"
                params={{ serverId: parts.id }}
                className={nameLinkClass}
              >
                {name}
              </Link>
            ) : (
              <Link
                to="/servers/$serverId"
                params={{ serverId: parts.id }}
                className={nameLinkClass}
              >
                {name}
              </Link>
            )}
            {parts.metaMono !== undefined ? (
              <span translate="no" className="font-mono text-xs break-all text-muted-foreground">
                {parts.metaMono}
              </span>
            ) : (
              (parts.meta.length > 0 || parts.access !== undefined) && (
                <span className="text-xs break-words text-muted-foreground" data-row-meta="">
                  {parts.meta.join(" · ")}
                  {parts.access !== undefined && (
                    <>
                      {parts.meta.length > 0 && " · "}
                      <span data-row-access={parts.access.kind}>{parts.access.text}</span>
                    </>
                  )}
                </span>
              )
            )}
            {parts.address !== undefined && (
              // Below xl the address column folds in here, still copyable.
              <span className="flex min-h-5 min-w-0 items-center gap-1 xl:hidden">
                <span translate="no" className="font-mono text-xs break-all text-muted-foreground">
                  {parts.address}
                </span>
                <span className="relative z-10 -my-1.5">
                  <CopyButton
                    value={parts.address}
                    label={t`Copy the address of ${name}`}
                    iconOnly
                  />
                </span>
              </span>
            )}
            <AdvisoryLine advisories={advisories} />
            {parts.note}
            {parts.phoneMeter !== undefined && (
              <div className="mt-1 lg:hidden">{parts.phoneMeter}</div>
            )}
            {/* Touch screens: the quick actions stay visible, as a line of the row. */}
            {coarse && parts.quickActions !== undefined && (
              <div className="mt-1" data-quick-actions-place="row">
                {parts.quickActions}
              </div>
            )}
            {parts.status}
          </>
        }
        address={
          parts.address !== undefined ? (
            <span className="flex min-w-0 items-center gap-1">
              <span translate="no" className="min-w-0 font-mono text-[0.8125rem] break-all">
                {parts.address}
              </span>
              <span className="relative z-10 shrink-0">
                <CopyButton value={parts.address} label={t`Copy the address of ${name}`} iconOnly />
              </span>
            </span>
          ) : (
            <span className="text-faint-foreground">
              <span aria-hidden="true">—</span>
              <span className="sr-only">{t`No address`}</span>
            </span>
          )
        }
        cell={(column) => column.cell(item)}
        actions={
          <>
            {!coarse && parts.quickActions !== undefined && (
              // A fine pointer: the group floats left of the menu, over the
              // row's end, and shows on row hover or focus; hidden it takes
              // no column width. Below sm (the stacked row, 400 % zoom) it
              // would cover the folded address; the row menu has the same
              // actions there (TASK-0442, WCAG 2.5.8).
              <div
                data-quick-actions-place="float"
                className="pointer-events-none absolute max-sm:hidden top-1/2 right-14 z-10 -translate-y-1/2 rounded-lg border bg-card p-0.5 opacity-0 shadow-sm transition-opacity duration-150 group-focus-within/row:pointer-events-auto group-focus-within/row:opacity-100 group-hover/row:pointer-events-auto group-hover/row:opacity-100 motion-reduce:transition-none"
              >
                {parts.quickActions}
              </div>
            )}
            <div className="relative z-10">{parts.menu}</div>
          </>
        }
      />
    </TableRow>
  );
}

/** A placeholder line of the given text height, so the skeleton keeps line heights. */
function Bar({ line, width }: { line: string; width: string }) {
  return (
    <span className={cn("flex items-center", line)}>
      <Skeleton className={cn("h-3 max-w-full", width)} />
    </span>
  );
}

/**
 * One loading row: the same cells and lines as a loaded row without notices
 * (name, facts, the folded address below xl, the phone meter below lg, the
 * roomy lines, the touch actions), with placeholders of the same heights.
 */
function ServerTableSkeletonRow<T>({
  columns,
  roomy,
  index,
  variant,
}: {
  columns: readonly ServerTableColumn<T>[];
  roomy: boolean;
  index: number;
  variant: SkeletonVariant;
}) {
  const admin = variant === "admin";
  const coarse = useCoarsePointer();
  return (
    <TableRow className="hover:bg-transparent" data-skeleton-row="">
      <RowCells
        roomy={roomy}
        columns={columns}
        state={<Bar line="h-5" width="w-16" />}
        glyph={admin ? null : <span className="mt-0.5 size-[1.125rem] shrink-0 max-sm:hidden" />}
        lines={
          <>
            <Bar line="h-5" width={["w-40", "w-52", "w-32", "w-44"][index % 4] ?? "w-40"} />
            <Bar line="h-4" width="w-28" />
            <Bar line="h-5 xl:hidden" width="w-32" />
            {/* The admin row's node line below md (its trailing column above). */}
            {admin && <Bar line="h-4 md:hidden" width="w-20" />}
            {roomy && (
              <span className="mt-1 flex flex-col gap-1">
                <Bar line="h-4" width="w-24" />
                <Bar line="h-4" width="w-40" />
              </span>
            )}
            {!admin && (
              <span className="mt-1 lg:hidden">
                <Bar line="h-4" width="w-36" />
              </span>
            )}
            {coarse && !admin && (
              <span className="mt-1 flex h-11 items-center">
                <Skeleton className="h-6 w-28" />
              </span>
            )}
          </>
        }
        address={<Bar line="h-5" width="w-32" />}
        cell={(column) =>
          column.numeric === true ? (
            <span className="flex flex-col items-end gap-1.5">
              <Bar line="h-5" width={column.skeleton ?? "w-20"} />
              <Skeleton className="h-1 w-[4.5rem]" />
            </span>
          ) : (
            <Bar line="h-5" width={column.skeleton ?? "w-20"} />
          )
        }
        actions={
          <span className="flex size-10 items-center justify-center pointer-coarse:size-11">
            <Skeleton className="h-4 w-1.5" />
          </span>
        }
      />
    </TableRow>
  );
}

/** Which row the skeleton imitates: the client row or the admin row (no glyph, meter or touch line). */
export type SkeletonVariant = "client" | "admin";

/** The loading table: `ServerTable` with placeholder rows (AC-01). */
export function ServerTableSkeleton<T>({
  columns,
  rows,
  roomy,
  variant,
}: {
  columns: readonly ServerTableColumn<T>[];
  rows: number;
  roomy: boolean;
  variant: SkeletonVariant;
}) {
  return (
    <ServerTable columns={columns} roomy={roomy} loading>
      {Array.from({ length: rows }, (_, index) => `row-${index}`).map((key, index) => (
        <ServerTableSkeletonRow
          key={key}
          columns={columns}
          roomy={roomy}
          index={index}
          variant={variant}
        />
      ))}
    </ServerTable>
  );
}

/**
 * The names and tags of the eggs, by egg ID, for callers who may read the
 * egg list (admin.eggs.read); they pick the glyph. Everyone else gets an
 * empty map and the glyph comes from the image and startup labels.
 */
export function useEggHints(): ReadonlyMap<string, EggHint> {
  const user = useCurrentUser();
  const eggs = useInfiniteQuery({
    ...eggOptionsQueryOptions,
    enabled: canPerform(user, "admin.eggs.read"),
  });
  return new Map<string, EggHint>(
    (eggs.data?.pages ?? []).flatMap((page) =>
      page.data.map((egg) => [egg.id, { name: egg.name, tags: egg.tags }] as const),
    ),
  );
}

/** One usage value with its bar against the limit; a dash without data. */
function UsageCellContent({
  usage,
  missing,
  id,
}: {
  usage: UsageValue | undefined;
  missing: string;
  /** A stable name for tests (`data-usage`), as on `UsageMeter`. */
  id: string;
}) {
  return (
    <span className="flex flex-col items-end gap-1.5" data-usage={id}>
      <UsageText usage={usage} empty={<NoLive label={missing} />} />
      <Meter value={usage?.share} />
    </span>
  );
}

function NoLive({ label }: { label: string }) {
  return (
    <span className="text-faint-foreground">
      <span aria-hidden="true">—</span>
      <span className="sr-only">{label}</span>
    </span>
  );
}

/** The client list's trailing columns: CPU and memory against the limits. */
function useClientColumns(now: number): ServerTableColumn<Server>[] {
  const { t } = useLingui();
  return [
    {
      key: "cpu",
      header: t`CPU`,
      numeric: true,
      width: "w-28",
      className: "max-lg:hidden",
      skeleton: "w-14",
      cell: (server) => (
        <UsageCell server={server} now={now} metric="cpu" missing={t`No live values`} />
      ),
    },
    {
      key: "memory",
      header: t`Memory`,
      numeric: true,
      width: "w-36",
      className: "max-lg:hidden",
      skeleton: "w-24",
      cell: (server) => (
        <UsageCell server={server} now={now} metric="memory" missing={t`No live values`} />
      ),
    },
  ];
}

function UsageCell({
  server,
  now,
  metric,
  missing,
}: {
  server: Server;
  now: number;
  metric: "cpu" | "memory";
  missing: string;
}) {
  const usage = useServerUsage(server, now);
  return <UsageCellContent usage={usage[metric]} missing={missing} id={metric} />;
}

/**
 * TASK-0587: `/servers` with its toolbar (ownership tabs and search from the
 * URL, the layout toggle from the account), in the account's layout (table or
 * cards) and page size. The list waits for the account so it asks the panel
 * once, with the right page size.
 */
export function ServerList({
  search,
  onSearch,
}: {
  /** The applied tab and search from the URL. */
  search: ServerListSearch;
  onSearch: (search: ServerListSearch) => void;
}) {
  const user = useCurrentUser();
  const preferences = useServerListPreferences();
  const query = useInfiniteQuery({
    ...filteredServerListQueryOptions({
      ownership: search.ownership,
      search: search.q,
      pageSize: preferences.pageSize,
    }),
    enabled: preferences.ready,
  });
  const eggs = useEggHints();
  const nodes = useAllNodes();
  const now = Date.now();
  const columns = useClientColumns(now);
  const toolbarRef = useRef<HTMLDivElement>(null);
  const filtered = isServerListFiltered(search);
  const layout = preferences.layout;

  // The unfiltered list keeps its TASK-0432 hint; each filter remembers its own shape.
  const shapeKey = `servers:${user?.id ?? ""}${
    filtered ? `:${JSON.stringify(compactServerListSearch(search))}` : ""
  }`;
  const toolbar = (
    <div ref={toolbarRef} className="min-w-0">
      <ServerListToolbar
        search={search}
        onSearch={onSearch}
        layout={layout}
        onLayout={preferences.setLayout}
        layoutError={preferences.error}
      />
    </div>
  );
  const reset = () => {
    onSearch({});
    // The reset button goes away with the filters: the search takes the focus.
    toolbarRef.current?.querySelector<HTMLInputElement>("input[type=search]")?.focus();
  };

  if (query.isPending) {
    return (
      <ServerListFrame
        lead={<ServerSummaryStrip loading loadingUsage={readListShape(shapeKey, true).usage} />}
        toolbar={toolbar}
      >
        <ServerListSkeleton
          columns={columns}
          shape={readListShape(shapeKey, true)}
          failureCount={query.failureCount}
          cards={layout === "grid"}
          strip={false}
        />
      </ServerListFrame>
    );
  }

  // §3.5 (TASK-0298): during a panel update the maintenance notice above
  // already says why; the list says it waits instead of blaming the connection.
  if (query.isError && isApiError(query.error, "maintenance")) {
    return (
      <Alert data-list-error="maintenance">
        <WrenchIcon aria-hidden="true" />
        <AlertTitle>
          <Trans>The server list is back after the update</Trans>
        </AlertTitle>
        <AlertDescription>
          <p>
            <Trans>
              Halvo is being updated and loads the list again by itself. Your servers keep running
              independently of the panel.
            </Trans>
          </p>
        </AlertDescription>
      </Alert>
    );
  }

  if (query.isError) {
    return (
      <ServerListFrame
        lead={
          <LoadError
            title={<Trans>Servers could not be loaded</Trans>}
            description={
              <Trans>
                Check your connection and try again. Your servers keep running independently of the
                panel.
              </Trans>
            }
            onRetry={() => query.refetch()}
          />
        }
        toolbar={filtered ? toolbar : undefined}
      >
        {null}
      </ServerListFrame>
    );
  }

  const servers = query.data.pages.flatMap((page) => page.data);
  if (servers.length === 0 && !filtered) return <ServerListEmpty />;

  const summary = summarize(servers, now);
  const limits = setsLimits(servers);
  const roomy = servers.length <= ROOMY_LIMIT && !query.hasNextPage;
  const nodeNames = new Map(nodes.nodes.map((node) => [node.id, node.name]));
  // D22: how the viewer reaches each server, as muted text; when every row
  // is the viewer's own the word is noise and stays out (rule 8).
  const showAccess = servers.some((server) => server.access !== "owner");
  const rows = servers.map((server) => (
    <ClientServerRow
      key={server.id}
      server={server}
      egg={server.egg_id !== undefined ? eggs.get(server.egg_id) : undefined}
      node={nodeNames.get(server.node_id)}
      columns={columns}
      now={now}
      roomy={roomy}
      showAccess={showAccess}
      layout={layout}
    />
  ));

  return (
    <ServerListFrame
      lead={
        // Also for an empty filter result: zero counts, and switching tabs keeps the strip.
        <ServerSummaryStrip
          counts={summary.counts}
          memory={limits ? summary.memory : undefined}
          disk={limits ? summary.disk : undefined}
        />
      }
      toolbar={toolbar}
    >
      <ServerListLayout rail={<ServersRail servers={servers} />}>
        <RememberListShape
          storeKey={shapeKey}
          shape={{ rows: Math.max(servers.length, 1), roomy, usage: limits }}
        />
        {servers.length === 0 ? (
          <>
            <ResultLine count={0} search={search} more={false} onReset={reset} />
            <FilteredEmpty search={search} onReset={reset} />
          </>
        ) : (
          <>
            <ResultLine
              count={servers.length}
              search={search}
              more={query.hasNextPage}
              onReset={reset}
            />
            {layout === "grid" ? (
              <ServerCardGrid>{rows}</ServerCardGrid>
            ) : (
              <ServerTable columns={columns} roomy={roomy}>
                {rows}
              </ServerTable>
            )}
          </>
        )}
        {query.hasNextPage && (
          <div>
            <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
              <Trans>Load more servers</Trans>
            </LoadMoreButton>
          </div>
        )}
        {query.isFetchNextPageError && (
          <p role="alert" className="text-sm text-destructive">
            <Trans>More servers could not be loaded. Try again.</Trans>
          </p>
        )}
      </ServerListLayout>
    </ServerListFrame>
  );
}

/**
 * The summary strip (or the load error), then the toolbar, then the list, in
 * every state. The toolbar keeps its place in the tree, so a tab or search
 * change (a new query, loading again) keeps its focus and draft. The strip
 * leads because it holds no target: on a phone the header's popups (the
 * colour scheme menu reaches about 240 px down at 320 px) open over it, never
 * over part of the search field (axe target-size, TASK-0445). gap-3: seven
 * German rows still fit at 1280x800 (TASK-0432 density).
 */
function ServerListFrame({
  lead,
  toolbar,
  children,
}: {
  lead: ReactNode;
  toolbar: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {lead}
      {toolbar}
      {children}
    </div>
  );
}

/**
 * The one result line (`role="status"`), read once per tab or search change.
 * Unfiltered it is for assistive technology only, so the list looks as before;
 * filtered it shows with "Reset filters" (patterns.md "Filters and search").
 */
function ResultLine({
  count,
  search,
  more,
  onReset,
}: {
  count: number;
  search: ServerListSearch;
  more: boolean;
  onReset: () => void;
}) {
  const filtered = isServerListFiltered(search);
  const onlyText = search.ownership === undefined && search.q !== undefined;
  let text: ReactNode;
  if (count === 0) text = <FilteredEmptyTitle search={search} />;
  else if (!filtered) {
    text = more ? (
      <Plural
        value={count}
        one="# server shown, more available."
        other="# servers shown, more available."
      />
    ) : (
      <Plural value={count} one="# server shown." other="# servers shown." />
    );
  } else if (more) {
    text = (
      <Plural
        value={count}
        one="# server matches, more available."
        other="# servers match, more available."
      />
    );
  } else if (onlyText) {
    text = (
      <Plural
        value={count}
        one="# server matches the search."
        other="# servers match the search."
      />
    );
  } else {
    text = (
      <Plural
        value={count}
        one="# server matches the filters."
        other="# servers match the filters."
      />
    );
  }
  const visible = filtered && count > 0;
  return (
    <div
      className={cn(
        "flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1",
        visible ? "min-h-9" : "contents",
      )}
    >
      <p role="status" className={visible ? "text-sm text-muted-foreground" : "sr-only"}>
        {text}
      </p>
      {visible && (
        <Button variant="ghost" onClick={onReset}>
          <XIcon aria-hidden="true" />
          <Trans>Reset filters</Trans>
        </Button>
      )}
    </div>
  );
}

/** What the empty filter result says: the tab alone, the text alone, or both. */
function FilteredEmptyTitle({ search }: { search: ServerListSearch }) {
  const text = search.q;
  if (text === undefined) {
    if (search.ownership === "owner") return <Trans>You do not own any server.</Trans>;
    if (search.ownership === "others") return <Trans>No server is shared with you.</Trans>;
  }
  if (search.ownership === undefined && text !== undefined) {
    return <Trans>No server matches “{text}”.</Trans>;
  }
  return <Trans>No server matches these filters.</Trans>;
}

function FilteredEmpty({ search, onReset }: { search: ServerListSearch; onReset: () => void }) {
  return (
    <EmptyState
      data-empty="servers"
      vignette="search"
      title={<FilteredEmptyTitle search={search} />}
      {...(search.q !== undefined
        ? {
            description: (
              <Trans>
                The server ID and the address only find your own servers; shared servers are found
                by name.
              </Trans>
            ),
          }
        : {})}
      action={
        <Button variant="ghost" onClick={onReset}>
          <XIcon aria-hidden="true" />
          <Trans>Reset filters</Trans>
        </Button>
      }
    />
  );
}

/**
 * The list beside its rail. TASK-0432 (density rule 1 before rule 3): the rail
 * sits beside the list from 2xl; below it follows the list, so at 1280 px the
 * table has room for its address column and eight compact rows show.
 * Shared with the admin list.
 */
export function ServerListLayout({ rail, children }: { rail: ReactNode; children: ReactNode }) {
  return (
    <div className="grid min-w-0 items-start gap-5 2xl:grid-cols-[minmax(0,1fr)_20rem]">
      <div className="flex min-w-0 flex-col gap-4">{children}</div>
      {rail}
    </div>
  );
}

/** The map state of a server row: install and provisioning first, then the runtime. */
function ClientState({ server }: { server: Server }) {
  const { t } = useLingui();
  const installLabel = useInstallStateLabel();
  const tone: MapState = serverTone(server);
  let label: string;
  if (server.provisioning === "pending") label = t`Setting up`;
  else if (server.provisioning === "failed") label = t`Setup failed`;
  else if (server.install_state === "pending" || server.install_state === "running") {
    label = installLabel(server.install_state);
  } else if (server.install_state === "failed") label = installLabel("failed");
  else {
    switch (server.runtime_state) {
      case "running":
        label = t`Running`;
        break;
      case "starting":
        label = t`Starting`;
        break;
      case "stopping":
        label = t`Stopping`;
        break;
      case "offline":
        label = t`Offline`;
        break;
      case "unknown":
        label = t`State unknown`;
        break;
    }
  }
  return (
    // The mark settles in when its state changes on screen, never on the
    // first render (StateMark, DESIGN.md motion; TASK-0442 AC-01).
    <StateLabel
      state={tone}
      data-state={server.provisioning === "ready" ? server.runtime_state : server.provisioning}
    >
      {label}
    </StateLabel>
  );
}

function ClientServerRow({
  server,
  egg,
  node,
  columns,
  now,
  roomy,
  showAccess,
  layout,
}: {
  server: Server;
  egg: EggHint | undefined;
  node: string | undefined;
  columns: readonly ServerTableColumn<Server>[];
  now: number;
  roomy: boolean;
  /** False when every listed server is the viewer's own. */
  showAccess: boolean;
  /** TASK-0587: a table row or a card, from the same parts. */
  layout: ServerListView;
}) {
  const { t, i18n } = useLingui();
  const power = useQuickPower(server);
  const advisories = useServerAdvisories()(server);
  const accessText = useAccessText();
  const accessLabel = showAccess ? accessText(server.access) : undefined;
  const access =
    accessLabel !== undefined && server.access !== undefined
      ? { kind: server.access, text: accessLabel }
      : undefined;
  const usage = useServerUsage(server, now);
  const primary = server.primary_allocation;
  const address =
    primary !== null && primary !== undefined ? formatAddress(primary.ip, primary.port) : undefined;
  const eggLabel = egg?.name ?? server.image_label;
  const meta = [eggLabel, node].filter((part): part is string => part !== undefined && part !== "");
  const since = runningSince(server);
  const uptime = since !== undefined ? formatUptime(since, now, i18n.locale) : undefined;
  const name = server.name;
  // TASK-0442 "Erstes Licht": the viewer's own start brought the server up.
  const light = useFirstLight(server.runtime_state === "running", () =>
    startCommandId(power.phase, server.id),
  );
  // The row marked the moment: the shared start note (power-intent.ts) is used up.
  useEffect(() => {
    if (light.moment > 0) dropStart(server.id);
  }, [light.moment, server.id]);
  // AC-02: the same words with or without motion; the fresh line replaces the
  // roomy row's uptime line for a minute (then "Running for 1 min").
  const fresh = light.fresh ? (
    <span data-first-light-fresh="" className="first-light-fresh min-h-4 text-success-foreground">
      {t`Running since just now`}
    </span>
  ) : undefined;
  const uptimeLine =
    fresh ??
    (uptime !== undefined && since !== undefined ? (
      <span data-uptime="" className="min-h-4">
        <Trans>
          Running for{" "}
          <time
            dateTime={since}
            title={formatDateTime(since, i18n.locale)}
            className="tabular-nums"
          >
            {uptime}
          </time>
        </Trans>
      </span>
    ) : undefined);
  const grid = layout === "grid";
  const parts: ServerRowParts = {
    id: server.id,
    name,
    state: <ClientState server={server} />,
    glyph: eggCategory(server, egg),
    meta,
    access,
    address,
    advisories,
    note:
      roomy && !grid ? (
        // Two fixed lines (uptime, disk), like the skeleton's roomy lines.
        <span className="mt-1 flex min-w-0 flex-col gap-1 text-xs text-muted-foreground">
          {uptimeLine}
          {usage.disk !== undefined && (
            // One line at every width (the skeleton's line): the bar
            // shrinks before the text wraps.
            <span className="flex min-h-4 min-w-0 items-center gap-2" data-usage="disk">
              <span className="hyphens-none">{t`Disk`}</span>
              <UsageText usage={usage.disk} />
              <Meter value={usage.disk.share} className="w-auto max-w-[4.5rem] min-w-4 flex-1" />
            </span>
          )}
        </span>
      ) : undefined,
    phoneMeter: (
      <span className="flex min-h-4 min-w-0 items-center gap-2 text-xs" data-usage="phone-memory">
        <span className="text-muted-foreground">{t`Memory`}</span>
        <UsageText usage={usage.memory} empty={<NoLive label={t`No live values`} />} />
        <Meter value={usage.memory?.share} className="w-auto max-w-[4.5rem] min-w-4 flex-1" />
      </span>
    ),
    sweep: <FirstLightSweep moment={light.moment} />,
    status: (
      <>
        {/* A card and a roomy row show the fresh line in place of the uptime. */}
        {!roomy && !grid && fresh !== undefined && <span className="text-xs">{fresh}</span>}
        {/* AC-03: once the row has lit, its words carry the result; the
            status line stays the one announcement. */}
        <QuickPowerStatus
          server={server}
          phase={power.phase}
          quiet={
            light.lit !== undefined && power.phase.kind === "sent" && power.phase.id === light.lit
          }
        />
      </>
    ),
    quickActions: <ServerQuickActions server={server} power={power} />,
    menu: <ServerRowMenu server={server} power={power} label={t`More actions for ${name}`} />,
  };
  if (grid) {
    // TASK-0587 AC-02: the card shows the row's facts, with CPU, memory and
    // disk side by side (a dash without live values).
    const meters: CardMeter[] = [
      { key: "cpu", label: t`CPU`, usage: usage.cpu },
      { key: "memory", label: t`Memory`, usage: usage.memory },
      { key: "disk", label: t`Disk`, usage: usage.disk },
    ].map((meter) => ({
      key: meter.key,
      label: meter.label,
      value: <UsageText usage={meter.usage} empty={<NoLive label={t`No live values`} />} />,
      bar: (
        <Meter
          value={meter.usage?.share}
          className="w-auto max-w-[4.5rem] min-w-4 flex-1 @sm:w-full @sm:max-w-none @sm:flex-none"
        />
      ),
    }));
    return <ServerCard parts={parts} meters={meters} uptime={uptimeLine} />;
  }
  return <ServerTableRow item={server} columns={columns} roomy={roomy} parts={parts} />;
}

function ServerListEmpty() {
  const user = useCurrentUser();
  return (
    <EmptyState
      vignette="servers"
      title={<Trans>No servers yet</Trans>}
      description={<Trans>Servers you own or were invited to will appear here.</Trans>}
      action={
        canPerform(user, "admin.servers.create") ? (
          <Link to="/admin/servers/new" className={buttonVariants()}>
            <PlusIcon aria-hidden="true" />
            <Trans>Create a server</Trans>
          </Link>
        ) : undefined
      }
    />
  );
}

/** What the loading page draws: how many rows, roomy or not, with usage totals or not. */
export interface ListShape {
  rows: number;
  roomy: boolean;
  usage: boolean;
}

const SHAPE_KEY = "halvo.list-shape";
/** Without a remembered shape: a few compact rows. */
const DEFAULT_ROWS = 4;
/** The skeleton never draws more rows than one screen needs. */
const MAX_SKELETON_ROWS = 12;

/**
 * The shape the list had the last time this user saw it in this browser (a
 * per-browser hint, like the navigation layout): the skeleton then draws the
 * same rows, row kind and summary, so the loaded list takes its place.
 * Anything missing or malformed falls back to the default shape.
 */
export function readListShape(key: string, usageByDefault: boolean): ListShape {
  const fallback = { rows: DEFAULT_ROWS, roomy: false, usage: usageByDefault };
  try {
    const raw = window.localStorage.getItem(SHAPE_KEY);
    const all: unknown = raw === null ? null : JSON.parse(raw);
    const entry: unknown =
      all !== null && typeof all === "object" && !Array.isArray(all)
        ? (all as Record<string, unknown>)[key]
        : undefined;
    if (entry === null || typeof entry !== "object") return fallback;
    const { rows, roomy, usage } = entry as Record<string, unknown>;
    if (typeof rows !== "number" || !Number.isInteger(rows) || rows < 1) return fallback;
    if (typeof roomy !== "boolean" || typeof usage !== "boolean") return fallback;
    return { rows: Math.min(rows, MAX_SKELETON_ROWS), roomy, usage };
  } catch {
    return fallback;
  }
}

function storeListShape(key: string, shape: ListShape) {
  let all: Record<string, unknown> = {};
  try {
    const raw = window.localStorage.getItem(SHAPE_KEY);
    const parsed: unknown = raw === null ? {} : JSON.parse(raw);
    if (parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)) {
      all = parsed as Record<string, unknown>;
    }
  } catch {
    // A malformed hint is replaced below.
  }
  all[key] = shape;
  try {
    window.localStorage.setItem(SHAPE_KEY, JSON.stringify(all));
  } catch {
    // Storage is unavailable; the next load draws the default shape.
  }
}

/** Remembers the loaded list's shape for the next skeleton. Renders nothing. */
export function RememberListShape({ storeKey, shape }: { storeKey: string; shape: ListShape }) {
  const { rows, roomy, usage } = shape;
  useEffect(() => {
    storeListShape(storeKey, { rows, roomy, usage });
  }, [storeKey, rows, roomy, usage]);
  return null;
}

/**
 * The loading page: the summary strip in the viewer's variant, the table with
 * its real heads and placeholder rows of the remembered shape, and a
 * placeholder rail, in the loaded layout (AC-01: no layout jump).
 */
export function ServerListSkeleton<T>({
  columns,
  label,
  shape,
  resultLine,
  failureCount,
  cards,
  strip,
}: {
  columns: readonly ServerTableColumn<T>[];
  label?: string;
  shape: ListShape;
  /** TASK-0587: the card view's loading grid instead of the table. */
  cards?: boolean;
  /** False when the caller draws the loading strip itself (the client list, TASK-0587). */
  strip?: boolean;
  /** The query's failures so far: from the first one the page says it retries (TASK-0434). */
  failureCount?: number;
  /** The admin list: its result line between the strip and the table, and its row. */
  resultLine?: boolean;
}) {
  const { t } = useLingui();
  return (
    <div aria-busy="true" data-slot="loading-frame">
      <p role="status" className="sr-only">
        {label ?? t`Loading servers…`}
      </p>
      <RetryingNote failureCount={failureCount} className="pb-3" />
      <ServerListLayout rail={<aside aria-hidden="true" className="min-w-0" />}>
        {strip !== false && <ServerSummaryStrip loading loadingUsage={shape.usage} />}
        {resultLine === true && <span aria-hidden="true" className="h-9" />}
        {cards === true ? (
          <ServerCardGridSkeleton rows={shape.rows} />
        ) : (
          <ServerTableSkeleton
            columns={columns}
            rows={shape.rows}
            roomy={shape.roomy}
            variant={resultLine === true ? "admin" : "client"}
          />
        )}
      </ServerListLayout>
    </div>
  );
}
