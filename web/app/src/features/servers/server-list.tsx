import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, WrenchIcon, XIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { LoadError, RetryingNote } from "@/components/load-error";
import { FirstLightSweep, useFirstLight } from "@/components/state-transition";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { UsageDash, type UsageMetric, UsageText } from "@/components/ui/usage-meter";
import { dropStart } from "@/features/console/power-intent";
import { eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import { serverIconSrc } from "@/features/icons/icon-api";
import { useAllNodes } from "@/features/nodes/node-queries";
import { ServerAddress } from "@/features/servers/server-address";
import {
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
  formatUptime,
  ROOMY_LIMIT,
  runningSince,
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
import {
  phoneRow,
  type RowUptime,
  ServerFacts,
  ServerNameCell,
  ServerStateCell,
  ServerUptimeCell,
  ServerUsageCell,
  serverRowsContainer,
  touchLineClass,
} from "@/features/servers/server-row-cells";
import { ServerSummaryStrip } from "@/features/servers/server-summary-strip";
import {
  AdvisoryLine,
  type ServerAdvisory,
  useAccessText,
  useServerAdvisories,
  useServerState,
} from "@/features/servers/server-ui";
import { criticalMetric, useServerUsage } from "@/features/servers/server-usage";
import { ServersRail } from "@/features/servers/servers-rail";
import { isApiError, type Node, type Server } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// Alpenglow: one framed table for any number of servers. The server comes
// first (picture, name, software, address), then the state as a pill, the
// node, CPU, memory and disk against their limits in the metric's colour, the
// uptime and the row menu. `/admin/servers` renders the same table with its
// own columns (node and owner, no usage: its list does not carry any).
//
// TASK-0432 AC-01: with few servers the rows are roomier (the address on its
// own line); columns and order stay the same. The skeleton draws exactly this
// table, so nothing jumps when the data arrives.
//
// The table measures its own container (`serverRowsContainer`), not the
// window: the navigation can be wide, collapsed or on top. By width it drops
// the node (it moves into the second line), the uptime and the "/ limit"
// text. Below 40 rem a row stops being columns (`phoneRow`): the name has the
// width, the state and the most critical usage value stand below it, and the
// address moves into the row menu.

/** A column of the server table between the state and the row menu. */
export interface ServerTableColumn<T> {
  key: string;
  header: string;
  /** The fixed width (`table-fixed`) and where the column shows, for head and cells. */
  className: string;
  cell: (item: T) => ReactNode;
  /** The placeholder in the skeleton: a line of this width, or a usage value with its bar. */
  skeleton: string | "usage";
}

/** What one row shows; the table decides where. */
export interface ServerRowParts {
  id: string;
  name: string;
  /** The address of the server's picture; undefined shows a drawn tile. */
  picture: string | undefined;
  /** The state as a pill (`ServerStateCell`). */
  state: ReactNode;
  /** The software, first fact of the second line. */
  software?: string | undefined;
  /** The node's name; it leaves the second line where the table has a column for it. */
  node?: string | undefined;
  /**
   * How the viewer reaches the server (D22), the last fact of the second line,
   * in its own element (`data-row-access`) so tests find it apart from the
   * egg and node names. Only when the list mixes access kinds (TASK-0432).
   */
  access?: { kind: NonNullable<Server["access"]>; text: string } | undefined;
  /** The uptime for a table that has no room for its column (roomy rows). */
  uptime?: RowUptime | undefined;
  /** A muted line in mono instead of the facts (the admin list's server ID). */
  metaMono?: string | undefined;
  /** The game address; undefined where the list does not show one in the row. */
  address: ReactNode;
  advisories?: readonly ServerAdvisory[] | undefined;
  /** Extra muted lines (the admin row's node, owner and external ID). */
  note?: ReactNode;
  /** The one usage value of a narrow table. */
  critical?: ReactNode;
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

const cellY = {
  compact: "py-[3px]",
  roomy: "py-3",
  admin: "py-2.5",
} as const;

type RowDensity = keyof typeof cellY;

/**
 * Fixed column widths (`table-fixed`): the loading table and the loaded one
 * share every column edge, and a long name wraps instead of pushing columns.
 * The server column takes the rest.
 */
const col = {
  server: "pl-[22px] @max-[78rem]/servers:pr-2.5",
  // From 60 rem (a 1280 px window) the longest state ("Einrichtung
  // fehlgeschlagen") stays on one line, from 78 rem in the larger text.
  state:
    "w-40 px-2.5 @min-[60rem]/servers:w-50 @min-[60rem]/servers:px-1.5 @min-[78rem]/servers:w-54 @max-[54rem]/servers:w-32",
  // The admin list has only the runtime states, which are shorter.
  adminState: "w-42 px-2.5 @max-[54rem]/servers:w-32",
  critical: "@min-[40rem]/servers:hidden",
  actions: "w-14 pr-3 pl-1",
} as const;

/** The widths of the shared usage, node and uptime columns. */
const usageCol =
  "w-[9.5rem] px-2.5 @min-[86rem]/servers:w-42 @min-[96rem]/servers:w-44 @max-[66rem]/servers:w-[9.25rem] @max-[66rem]/servers:px-2 @max-[54rem]/servers:w-[6.5rem] @max-[40rem]/servers:hidden";
const cpuCol =
  "w-[9rem] px-2.5 @min-[96rem]/servers:w-40 @max-[66rem]/servers:w-33 @max-[66rem]/servers:px-2 @max-[54rem]/servers:w-[5.5rem] @max-[40rem]/servers:hidden";
const uptimeCol = "w-[5.5rem] px-2.5 @min-[96rem]/servers:w-36 @max-[76rem]/servers:hidden";
const nodeCol = "w-24 px-2.5 @min-[96rem]/servers:w-44 @max-[70rem]/servers:hidden";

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
  usage,
  roomy,
  loading,
  children,
}: {
  columns: readonly ServerTableColumn<T>[];
  /** The rows carry usage values, so a narrow table shows the critical one. */
  usage?: boolean;
  /** Few servers: roomier rows with the address on its own line (AC-01). */
  roomy?: boolean;
  /** The loading table (placeholder rows, hidden from assistive technology). */
  loading?: boolean;
  /** `ServerTableRow`s or `ServerTableSkeletonRow`s. */
  children: ReactNode;
}) {
  const { t } = useLingui();
  const pending = loading === true;
  return (
    <div className={serverRowsContainer}>
      <TableFrame aria-label={pending ? undefined : t`Servers`} aria-hidden={pending || undefined}>
        <Table
          aria-label={pending ? undefined : t`Servers`}
          className={cn("table-fixed", phoneRow.table)}
          data-server-table={pending ? "skeleton" : roomy === true ? "roomy" : "compact"}
        >
          <TableHeader sticky className={phoneRow.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead className={col.server}>{t`Server`}</TableHead>
              <TableHead
                className={usage === true ? col.state : col.adminState}
              >{t`Status`}</TableHead>
              {columns.map((column) => (
                <TableHead key={column.key} className={column.className}>
                  {column.header}
                </TableHead>
              ))}
              {usage === true && <TableHead className={col.critical}>{t`Usage`}</TableHead>}
              <TableHead className={col.actions}>
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={phoneRow.body}>{children}</TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

/**
 * The cells of a row, shared by the loaded and the loading table so both
 * have the same structure, line heights and padding (AC-01).
 */
function RowCells<T>({
  server,
  state,
  critical,
  columns,
  cell,
  actions,
  density,
}: {
  server: ReactNode;
  state: ReactNode;
  critical: ReactNode;
  columns: readonly ServerTableColumn<T>[];
  cell: (column: ServerTableColumn<T>) => ReactNode;
  actions: ReactNode;
  density: RowDensity;
}) {
  const y = cellY[density];
  return (
    <>
      <TableCell className={cn("min-w-0", y, col.server, phoneRow.server)}>{server}</TableCell>
      <TableCell
        className={cn(y, critical !== undefined ? col.state : col.adminState, phoneRow.state)}
      >
        {state}
      </TableCell>
      {columns.map((column) => (
        <TableCell key={column.key} className={cn(y, column.className)}>
          {cell(column)}
        </TableCell>
      ))}
      {critical !== undefined && (
        <TableCell className={cn(y, col.critical, phoneRow.usage)}>{critical}</TableCell>
      )}
      <TableCell className={cn("py-1", col.actions, phoneRow.menu)}>
        <div className="flex items-center justify-end">{actions}</div>
      </TableCell>
    </>
  );
}

function hasFacts(parts: ServerRowParts): boolean {
  return (
    parts.software !== undefined ||
    parts.node !== undefined ||
    parts.access !== undefined ||
    parts.uptime !== undefined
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
  const coarse = useCoarsePointer();
  const admin = adminProp ?? false;
  const roomy = roomyProp ?? false;
  const compact = !roomy && !admin;
  const facts =
    parts.metaMono !== undefined ? (
      // On a phone the ID is in the row menu, beside "Copy the server ID".
      <span translate="no" data-row-id="" className="font-mono text-xs break-all">
        {parts.metaMono}
      </span>
    ) : hasFacts(parts) ? (
      <ServerFacts
        software={parts.software}
        node={parts.node}
        access={parts.access}
        uptime={parts.uptime}
        whole={compact}
        nodeClassName={
          // A compact row has room for the software and the address; the node
          // comes back on phones, where the address is in the row menu.
          roomy ? "@min-[70rem]/servers:hidden" : "@min-[40rem]/servers:hidden"
        }
      />
    ) : undefined;
  const address = <span className="contents @max-[40rem]/servers:hidden">{parts.address}</span>;
  return (
    // `relative` on the row and the link's ::after make the whole row
    // clickable; the accessible name stays the server name. Controls in the
    // row sit above the overlay (z-10).
    <TableRow className={cn("group/row relative", phoneRow.row)} data-server-row={parts.id}>
      <RowCells
        density={admin ? "admin" : roomy ? "roomy" : "compact"}
        columns={columns}
        server={
          <>
            {parts.sweep}
            <ServerNameCell
              serverId={parts.id}
              name={parts.name}
              picture={parts.picture}
              target={admin ? "admin" : "server"}
              compact={compact}
              {...(roomy || admin
                ? { secondary: facts }
                : {
                    secondary: (
                      // One line: a long software name ends in an ellipsis (its
                      // title has it all), so the address stands on the same line
                      // in every row. The access kind is never cut; with it every
                      // row of the list has two lines. The alias shows where it
                      // fits and is in the row menu.
                      <span
                        className={cn(
                          "flex min-w-0 items-center gap-x-2 @max-[78rem]/servers:[&_[data-address-alias]]:hidden",
                          parts.access === undefined
                            ? "[&_[data-row-meta]]:min-w-0 [&_[data-row-meta]]:shrink-[99] @min-[40rem]/servers:[&_[data-row-meta]]:truncate"
                            : "flex-wrap",
                        )}
                      >
                        {facts}
                        {address}
                      </span>
                    ),
                  })}
            >
              {(roomy || admin) && (
                <span
                  className={cn(
                    "contents",
                    // The alias on its own line, as the skeleton draws it.
                    roomy &&
                      "[&_[data-server-address]]:flex-col [&_[data-server-address]]:items-start",
                  )}
                >
                  {address}
                </span>
              )}
              <AdvisoryLine
                advisories={parts.advisories ?? []}
                collapse={compact ? "always" : "narrow"}
              />
              {parts.note}
              {/* Touch screens: the quick actions stay visible, as a line of the row. */}
              {coarse && parts.quickActions !== undefined && (
                <div className={touchLineClass} data-quick-actions-place="row" data-touch-line="">
                  {parts.quickActions}
                </div>
              )}
              {parts.status !== undefined && (
                <span className="contents @max-[40rem]/servers:[&>*]:basis-full">
                  {parts.status}
                </span>
              )}
            </ServerNameCell>
          </>
        }
        state={parts.state}
        critical={parts.critical}
        cell={(column) => column.cell(item)}
        actions={
          <>
            {!coarse && parts.quickActions !== undefined && (
              // A fine pointer: the group floats left of the menu, over the
              // row's end, and shows on row hover or focus; hidden it takes
              // no column width. A narrow table (400 % zoom) has no free end;
              // the row menu has the same actions there (TASK-0442, WCAG 2.5.8).
              <FloatingQuickActions>{parts.quickActions}</FloatingQuickActions>
            )}
            <div className="relative z-10">{parts.menu}</div>
          </>
        }
      />
    </TableRow>
  );
}

/**
 * The quick actions over a row's end, on hover or focus. They cover its last
 * values, so Escape hides them (WCAG 1.4.13) until the pointer and the focus
 * have left the row or the focus comes back into them. A focus inside them
 * goes to the row menu first, which has the same actions.
 */
function FloatingQuickActions({ children }: { children: ReactNode }) {
  const group = useRef<HTMLDivElement>(null);
  const [dismissed, setDismissed] = useState(false);
  useEffect(() => {
    const row = group.current?.closest("tr");
    if (row == null) return;
    const dismiss = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      if (!row.matches(":hover, :focus-within")) return;
      if (group.current?.contains(document.activeElement)) {
        row.querySelector<HTMLElement>("[data-row-menu]")?.focus();
      }
      setDismissed(true);
    };
    const left = (event: PointerEvent | FocusEvent) => {
      if (event.relatedTarget instanceof Node && row.contains(event.relatedTarget)) return;
      if (event.type === "focusout" ? !row.matches(":hover") : !row.matches(":focus-within")) {
        setDismissed(false);
      }
    };
    const entered = (event: FocusEvent) => {
      if (event.target instanceof Node && group.current?.contains(event.target)) {
        setDismissed(false);
      }
    };
    document.addEventListener("keydown", dismiss);
    row.addEventListener("focusin", entered);
    row.addEventListener("pointerleave", left);
    row.addEventListener("focusout", left);
    return () => {
      document.removeEventListener("keydown", dismiss);
      row.removeEventListener("focusin", entered);
      row.removeEventListener("pointerleave", left);
      row.removeEventListener("focusout", left);
    };
  }, []);
  return (
    <div
      ref={group}
      data-quick-actions-place="float"
      data-dismissed={dismissed ? "" : undefined}
      className="pointer-events-none absolute top-1/2 right-14 z-10 -translate-y-1/2 rounded-lg border bg-card p-0.5 opacity-0 transition-opacity duration-150 not-data-dismissed:group-focus-within/row:pointer-events-auto not-data-dismissed:group-focus-within/row:opacity-100 not-data-dismissed:group-hover/row:pointer-events-auto not-data-dismissed:group-hover/row:opacity-100 motion-reduce:transition-none @max-[40rem]/servers:hidden"
    >
      {children}
    </div>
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

function UsageBars() {
  return (
    <>
      <Bar line="h-5" width="w-16" />
      <Skeleton className="mt-1 h-[5px] w-full max-w-[110px] @max-[40rem]/servers:max-w-none" />
    </>
  );
}

/**
 * One loading row: the same cells and lines as a loaded row without notices,
 * with placeholders of the same heights.
 */
function ServerTableSkeletonRow<T>({
  columns,
  roomy,
  index,
  variant,
  alias,
}: {
  columns: readonly ServerTableColumn<T>[];
  roomy: boolean;
  index: number;
  variant: SkeletonVariant;
  /** The row had an address alias on its own line (roomy rows). */
  alias: boolean;
}) {
  const admin = variant === "admin";
  const coarse = useCoarsePointer();
  return (
    <TableRow className={cn("relative hover:bg-transparent", phoneRow.row)} data-skeleton-row="">
      <RowCells
        density={admin ? "admin" : roomy ? "roomy" : "compact"}
        columns={columns}
        server={
          <div className="flex min-w-0 items-start gap-3">
            <Skeleton
              className={cn(
                "shrink-0 rounded-lg @max-[46rem]/servers:hidden",
                roomy || admin ? "size-[38px]" : "mt-2 size-8",
              )}
            />
            <div className="flex min-w-0 flex-1 flex-col">
              <Bar
                line="h-6 @max-[40rem]/servers:h-5"
                width={["w-40", "w-52", "w-32", "w-44"][index % 4] ?? "w-40"}
              />
              {roomy || admin ? (
                <>
                  <Bar line="h-[1.125rem]" width="w-28" />
                  <Bar
                    line={cn(
                      "h-6 pointer-coarse:h-7 @max-[40rem]/servers:hidden",
                      admin && "@min-[60rem]/servers:hidden",
                    )}
                    width="w-32"
                  />
                  {alias && <Bar line="h-4 @max-[40rem]/servers:hidden" width="w-24" />}
                </>
              ) : (
                <Bar
                  line="h-6 @min-[40rem]/servers:pointer-coarse:h-7 @max-[40rem]/servers:h-[1.125rem]"
                  width="w-40"
                />
              )}
              {coarse && !admin && (
                <span className={cn("flex h-11 items-center", touchLineClass)} data-touch-line="">
                  <Skeleton className="ml-3 h-6 w-28" />
                </span>
              )}
            </div>
          </div>
        }
        state={<Skeleton className="h-7 w-20 rounded-full @max-[40rem]/servers:h-6" />}
        critical={admin ? undefined : <UsageBars />}
        cell={(column) =>
          column.skeleton === "usage" ? <UsageBars /> : <Bar line="h-5" width={column.skeleton} />
        }
        actions={
          <span className="flex size-[34px] items-center justify-center pointer-coarse:size-11">
            <Skeleton className="h-1.5 w-4" />
          </span>
        }
      />
    </TableRow>
  );
}

/** Which row the skeleton imitates: the client row or the admin row (no usage, no touch line). */
export type SkeletonVariant = "client" | "admin";

/** The loading table: `ServerTable` with placeholder rows (AC-01). */
export function ServerTableSkeleton<T>({
  columns,
  shape,
  variant,
}: {
  columns: readonly ServerTableColumn<T>[];
  shape: ListShape;
  variant: SkeletonVariant;
}) {
  const { rows, roomy } = shape;
  return (
    <ServerTable columns={columns} roomy={roomy} usage={variant === "client"} loading>
      {Array.from({ length: rows }, (_, index) => `row-${index}`).map((key, index) => (
        <ServerTableSkeletonRow
          key={key}
          columns={columns}
          roomy={roomy}
          index={index}
          variant={variant}
          alias={shape.aliases?.[index] === true}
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

/** The client list's columns: the node (for viewers who can read nodes), usage and uptime. */
function useClientColumns(
  now: number,
  showNode: boolean,
  nodeNames: ReadonlyMap<string, string>,
): ServerTableColumn<Server>[] {
  const { t } = useLingui();
  const usage = (key: UsageMetric, header: string): ServerTableColumn<Server> => ({
    key,
    header,
    className: key === "cpu" ? cpuCol : usageCol,
    skeleton: "usage",
    cell: (server) => <UsageCell server={server} now={now} metric={key} />,
  });
  return [
    ...(showNode
      ? [
          {
            key: "node",
            header: t`Node`,
            className: nodeCol,
            skeleton: "w-20",
            cell: (server: Server) => <NodeName name={nodeNames.get(server.node_id)} />,
          },
        ]
      : []),
    usage("cpu", t`CPU`),
    usage("memory", t`Memory`),
    usage("disk", t`Disk`),
    {
      key: "uptime",
      header: t`Uptime`,
      className: uptimeCol,
      skeleton: "w-14",
      cell: (server) => <UptimeValue server={server} now={now} />,
    },
  ];
}

/** Node names by ID, for the rows of a list. */
export function nodeNamesOf(nodes: readonly Node[]): ReadonlyMap<string, string> {
  return new Map(nodes.map((node) => [node.id, node.name]));
}

/**
 * A node by its name. The list reads the nodes once and passes the name down:
 * a reader in every row would ask for each page of nodes once per row.
 */
export function NodeName({ name }: { name: string | undefined }) {
  const { t } = useLingui();
  return name !== undefined ? (
    <span className="break-words">{name}</span>
  ) : (
    <UsageDash label={t`Unknown node`} />
  );
}

function UsageCell({ server, now, metric }: { server: Server; now: number; metric: UsageMetric }) {
  const usage = useServerUsage(server, now);
  return (
    <ServerUsageCell
      metric={metric}
      usage={usage[metric]}
      limit={usage.limits[metric]}
      reading={metric === "disk" ? usage.diskReading : usage.reading}
    />
  );
}

/** The usage value that needs attention first, named: the only one a narrow table shows. */
function CriticalUsage({ server, now }: { server: Server; now: number }) {
  const { t } = useLingui();
  const usage = useServerUsage(server, now);
  const metric = criticalMetric(usage);
  // Only a phone shows this value; the state beside it already says why there is none.
  if (usage[metric] === undefined && server.runtime_state !== "running") return null;
  const label = { cpu: t`CPU`, memory: t`Memory`, disk: t`Disk` }[metric];
  return (
    <ServerUsageCell
      id="critical"
      metric={metric}
      phoneLabel={label}
      usage={usage[metric]}
      limit={usage.limits[metric]}
      reading={metric === "disk" ? usage.diskReading : usage.reading}
    />
  );
}

function UptimeValue({ server, now }: { server: Server; now: number }) {
  const { i18n } = useLingui();
  const since = runningSince(server);
  return (
    <ServerUptimeCell
      since={since}
      title={since !== undefined ? formatDateTime(since, i18n.locale) : undefined}
      text={since !== undefined ? formatUptime(since, now, i18n.locale) : undefined}
      offline={server.runtime_state === "offline"}
    />
  );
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
  const nodeNames = nodeNamesOf(nodes.nodes);
  const columns = useClientColumns(now, nodes.allowed, nodeNames);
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
      <ServerListFrame toolbar={toolbar}>
        <ServerListSkeleton
          columns={columns}
          shape={readListShape(shapeKey, true)}
          failureCount={query.failureCount}
          cards={layout === "grid"}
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
        notice={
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
    <ServerListFrame toolbar={toolbar}>
      <ServerListLayout
        // Also for an empty filter result: zero counts, and switching tabs keeps the strip.
        summary={
          <ServerSummaryStrip
            counts={{ ...summary.counts, unknown: summary.unknown }}
            memory={limits ? summary.memory : undefined}
            disk={limits ? summary.disk : undefined}
          />
        }
        rail={<ServersRail servers={servers} />}
      >
        <RememberListShape
          storeKey={shapeKey}
          shape={{
            rows: Math.max(servers.length, 1),
            roomy,
            usage: limits,
            unknown: summary.unknown > 0,
            ...(roomy ? { aliases: servers.map(hasAlias) } : {}),
          }}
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
              <ServerTable columns={columns} roomy={roomy} usage>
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
 * The load error if there is one, the toolbar, then the list, in every state.
 * The toolbar keeps its place in the tree, so a scope or search change (a new
 * query, loading again) keeps its focus and draft.
 */
function ServerListFrame({
  notice,
  toolbar,
  children,
}: {
  notice?: ReactNode;
  toolbar: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-5">
      {notice}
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
        <Button variant="outline" onClick={onReset}>
          <XIcon aria-hidden="true" />
          <Trans>Reset filters</Trans>
        </Button>
      }
    />
  );
}

/**
 * The list, then what puts it into context: the summary of the listed servers
 * and the rail (recent activity, a tip). They follow the list, so the table
 * has the full width and starts right below the search. Shared with the admin
 * list.
 */
export function ServerListLayout({
  summary,
  rail,
  children,
}: {
  summary?: ReactNode;
  rail: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-5">
      <div className="flex min-w-0 flex-col gap-4">{children}</div>
      {summary}
      {rail}
    </div>
  );
}

function hasAlias(server: Server): boolean {
  return (server.primary_allocation?.alias ?? "") !== "";
}

/** The state of a server row as a pill. */
function ClientState({ server }: { server: Server }) {
  const { state, label, value } = useServerState()(server);
  return <ServerStateCell state={state} label={label} value={value} />;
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
  const software = egg?.name ?? server.image_label;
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
  const grid = layout === "grid";
  const since = runningSince(server);
  const uptime =
    roomy && !light.fresh && since !== undefined
      ? {
          text: t`Running for ${formatUptime(since, now, i18n.locale)}`,
          since,
          title: formatDateTime(since, i18n.locale),
        }
      : undefined;
  const parts: ServerRowParts = {
    id: server.id,
    name,
    picture: serverIconSrc(server),
    state: <ClientState server={server} />,
    software: software === "" ? undefined : software,
    node,
    access,
    uptime,
    address: <ServerAddress allocation={server.primary_allocation} serverName={name} />,
    advisories,
    critical: <CriticalUsage server={server} now={now} />,
    sweep: <FirstLightSweep moment={light.moment} />,
    status: (
      <>
        {/* A card shows the fresh line in place of the uptime. */}
        {!grid && fresh !== undefined && <span className="text-xs">{fresh}</span>}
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
    quickActions: <ServerQuickActions server={server} power={power} named={grid} />,
    menu: (
      <ServerRowMenu
        server={server}
        power={power}
        label={t`More actions for ${name}`}
        // A card always shows its advisories in full.
        advisories={grid ? [] : advisories}
        shortNotices={!roomy}
      />
    ),
  };
  if (grid) {
    // TASK-0587 AC-02: the card shows the row's facts and values. CPU and
    // memory are its two meters, the disk and the uptime one line of text.
    const live = usage.cpu !== undefined && usage.memory !== undefined;
    const meter = (metric: UsageMetric, label: string) => (
      <ServerUsageCell
        key={metric}
        metric={metric}
        label={label}
        usage={usage[metric]}
        limit={usage.limits[metric]}
        reading={usage.reading}
        wide
      />
    );
    return (
      <ServerCard
        parts={parts}
        meters={live ? [meter("cpu", t`CPU`), meter("memory", t`Memory`)] : undefined}
        limits={usage.limits}
        runtimeState={server.runtime_state}
        disk={
          usage.disk !== undefined ? (
            // An old disk value comes with the CPU and memory of the same report,
            // so the meters above say its age.
            <UsageText usage={usage.disk} dim={usage.diskReading.kind === "stale"} />
          ) : undefined
        }
        uptime={
          fresh ?? (since !== undefined ? <UptimeValue server={server} now={now} /> : undefined)
        }
      />
    );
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
          <Link to="/admin/servers/new" className={buttonVariants({ variant: "outline" })}>
            <PlusIcon aria-hidden="true" />
            <Trans>Create server</Trans>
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
  /** The summary had its rare place "State unknown". */
  unknown?: boolean | undefined;
  /** Roomy rows only: which of them have an address alias line. */
  aliases?: readonly boolean[] | undefined;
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
    const { rows, roomy, usage, unknown, aliases } = entry as Record<string, unknown>;
    if (typeof rows !== "number" || !Number.isInteger(rows) || rows < 1) return fallback;
    if (typeof roomy !== "boolean" || typeof usage !== "boolean") return fallback;
    return {
      rows: Math.min(rows, MAX_SKELETON_ROWS),
      roomy,
      usage,
      unknown: unknown === true,
      aliases: Array.isArray(aliases) ? aliases.map((alias) => alias === true) : undefined,
    };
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
  const value = JSON.stringify(shape);
  useEffect(() => {
    storeListShape(storeKey, JSON.parse(value) as ListShape);
  }, [storeKey, value]);
  return null;
}

/**
 * The loading page: the table with its real heads and placeholder rows of the
 * remembered shape, then the summary in the viewer's variant and a
 * placeholder rail, in the loaded layout (AC-01: no layout jump).
 */
export function ServerListSkeleton<T>({
  columns,
  label,
  shape,
  variant,
  failureCount,
  cards,
}: {
  columns: readonly ServerTableColumn<T>[];
  label?: string;
  shape: ListShape;
  /** The client row (default) or the admin row. */
  variant?: SkeletonVariant;
  /** TASK-0587: the card view's loading grid instead of the table. */
  cards?: boolean;
  /** The query's failures so far: from the first one the page says it retries (TASK-0434). */
  failureCount?: number;
}) {
  const { t } = useLingui();
  return (
    <div aria-busy="true" data-slot="loading-frame">
      <p role="status" className="sr-only">
        {label ?? t`Loading servers…`}
      </p>
      <RetryingNote failureCount={failureCount} className="pb-3" />
      <ServerListLayout
        summary={
          <ServerSummaryStrip
            loading
            // The places the loaded strip has: the admin list knows three states.
            counts={variant === "admin" ? { running: 0, starting: 0, offline: 0 } : undefined}
            loadingUnknown={shape.unknown}
            loadingUsage={shape.usage}
          />
        }
        rail={<aside aria-hidden="true" className="min-w-0" />}
      >
        {cards === true ? (
          <ServerCardGridSkeleton rows={shape.rows} />
        ) : (
          <ServerTableSkeleton columns={columns} shape={shape} variant={variant ?? "client"} />
        )}
      </ServerListLayout>
    </div>
  );
}
