// `/admin/backups` (SPEC-0006 AC-29, D27, D29, D36, D39, D45, D84): every
// backup of the instance with filters, including backups of deleted servers
// (orphaned). Admins rename, lock and unlock, delete, restore into a server on
// the same node, force-fail a stuck backup with proof, and create a server
// from a backup. The panel decides every request (S-01).
// TASK-0290 (P-08): one line of filters, the totals in its result line and one
// table with a row menu and row expansion (admin-backups-table.tsx).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { XIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { FilterBar, FilterSelect } from "@/features/admin/admin-filters";
import { LoadError, LoadingFrame, Mono, TableSkeleton } from "@/features/admin/admin-ui";
import {
  ADMIN_BACKUPS_DEFAULT_SORT,
  type AdminBackupsSort,
  type AdminBackupsSortKey,
  hasAdminBackupFilters,
  nextAdminBackupsSort,
  sortAdminBackups,
  summarizeAdminBackups,
} from "@/features/backups/admin-backups-model";
import { AdminBackupsFrame, useBackupTargets } from "@/features/backups/admin-backups-nav";
import { AdminBackupsSummaryLine, AdminBackupsTable } from "@/features/backups/admin-backups-table";
import {
  ADMIN_PAGE_SIZE,
  type AdminBackupFilters,
  BACKUP_POLL_MS,
  backupKeys,
  isBackupSettling,
} from "@/features/backups/backup-model";
import { useBackupStateLabel } from "@/features/backups/backup-ui";
import { useAllNodes } from "@/features/nodes/node-queries";
import { api, type Backup, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const STATES: readonly Backup["state"][] = [
  "pending",
  "running",
  "succeeded",
  "failed",
  "uncertain",
];

type FilterPatch = { [K in keyof AdminBackupFilters]?: AdminBackupFilters[K] | undefined };

export function adminBackupListQueryOptions(filters: AdminBackupFilters) {
  return {
    queryKey: backupKeys.adminList(filters),
    queryFn: ({ pageParam }: { pageParam: string | undefined }) =>
      unwrap(
        api.GET("/api/application/backups", {
          params: {
            query: {
              limit: ADMIN_PAGE_SIZE,
              ...filters,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page: { next_cursor: string | null }) => page.next_cursor ?? undefined,
    retry: false,
  };
}

export function AdminBackupsPage({
  filters,
  onFilters,
}: {
  filters: AdminBackupFilters;
  onFilters: (filters: AdminBackupFilters) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const set = (patch: FilterPatch) => {
    const merged = { ...filters, ...patch };
    onFilters(
      Object.fromEntries(
        Object.entries(merged).filter(([, value]) => value !== undefined),
      ) as AdminBackupFilters,
    );
  };
  return (
    <AdminBackupsFrame
      title={t`Backups`}
      description={
        <Trans>Every backup of the instance, including backups of deleted servers.</Trans>
      }
      allowed={canPerform(user, "admin.backups.read")}
      noPermission={t`You do not have permission to see all backups.`}
    >
      <AdminBackupResults
        filters={filters}
        onReset={() => onFilters({})}
        filterBar={(result) => (
          <AdminBackupsFilterBar
            filters={filters}
            set={set}
            onReset={() => onFilters({})}
            {...result}
          />
        )}
      />
    </AdminBackupsFrame>
  );
}

/** The server filter as the value of its select. */
function serverFilterValue(orphaned: boolean | undefined): "" | "existing" | "deleted" {
  if (orphaned === undefined) return "";
  return orphaned ? "deleted" : "existing";
}

/**
 * The filters over the table (TASK-0312, density rule 8): four selects on one
 * line of the shared filter bar. The result line under them says how many
 * backups are shown and, at its end, what they add up to.
 */
function AdminBackupsFilterBar({
  filters,
  set,
  onReset,
  status,
  aside,
}: {
  filters: AdminBackupFilters;
  set: (patch: FilterPatch) => void;
  onReset: () => void;
  status?: ReactNode;
  aside?: ReactNode;
}) {
  const { t } = useLingui();
  const stateLabel = useBackupStateLabel();
  const targets = useBackupTargets();
  const nodes = useAllNodes();
  const canReset = hasAdminBackupFilters(filters);
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <FilterBar
        label={t`Filter backups`}
        onReset={canReset ? onReset : undefined}
        status={status}
        aside={aside}
      >
        <FilterSelect
          label={t`State`}
          value={filters.state ?? ""}
          onChange={(event) =>
            set({ state: STATES.find((state) => state === event.currentTarget.value) })
          }
        >
          <option value="">{t`All states`}</option>
          {STATES.map((state) => (
            <option key={state} value={state}>
              {stateLabel(state)}
            </option>
          ))}
        </FilterSelect>
        <FilterSelect
          label={t`Server`}
          value={serverFilterValue(filters.orphaned)}
          onChange={(event) => {
            const value = event.currentTarget.value;
            set({ orphaned: value === "" ? undefined : value === "deleted" });
          }}
        >
          <option value="">{t`All servers`}</option>
          <option value="existing">{t`Existing`}</option>
          <option value="deleted">{t`Deleted`}</option>
        </FilterSelect>
        {nodes.allowed && !nodes.loading && !nodes.failed && (
          <FilterSelect
            label={t`Node`}
            value={filters.node_id ?? ""}
            onChange={(event) => set({ node_id: event.currentTarget.value || undefined })}
          >
            <option value="">{t`All nodes`}</option>
            {nodes.nodes.map((node) => (
              <option key={node.id} value={node.id}>
                {node.name}
              </option>
            ))}
          </FilterSelect>
        )}
        {targets.isSuccess && (
          <FilterSelect
            label={t`Target`}
            value={filters.target_id ?? ""}
            onChange={(event) => set({ target_id: event.currentTarget.value || undefined })}
          >
            <option value="">{t`All targets`}</option>
            {targets.data.data.map((target) => (
              <option key={target.id} value={target.id}>
                {target.name}
              </option>
            ))}
          </FilterSelect>
        )}
      </FilterBar>
      {filters.server_id !== undefined && (
        <p className="flex flex-wrap items-center gap-2 text-sm">
          <span>
            <Trans>
              Only backups of server <Mono>{filters.server_id}</Mono>
            </Trans>
          </span>
          <Button variant="outline" size="sm" onClick={() => set({ server_id: undefined })}>
            <XIcon aria-hidden="true" />
            <Trans>Show all servers</Trans>
          </Button>
        </p>
      )}
    </div>
  );
}

function AdminBackupResults({
  filters,
  filterBar,
  onReset,
}: {
  filters: AdminBackupFilters;
  filterBar: (result?: { status: ReactNode; aside: ReactNode }) => ReactNode;
  onReset: () => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [sort, setSort] = useState<AdminBackupsSort>(ADMIN_BACKUPS_DEFAULT_SORT);
  const [announcement, setAnnouncement] = useState("");
  const query = useInfiniteQuery({
    ...adminBackupListQueryOptions(filters),
    refetchInterval: (current) =>
      current.state.data?.pages.some((page) => page.data.some(isBackupSettling)) === true
        ? BACKUP_POLL_MS
        : false,
  });
  // Admin changes also show on the server's own backups page: refresh every backup list.
  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: backupKeys.all });
  };
  const sortLabel = (key: AdminBackupsSortKey) => (key === "size" ? t`Size` : t`Created`);
  const onSort = (key: AdminBackupsSortKey) => {
    const next = nextAdminBackupsSort(sort, key);
    setSort(next);
    const column = sortLabel(next.key);
    setAnnouncement(
      next.direction === "ascending"
        ? t`Sorted by ${column}, ascending.`
        : t`Sorted by ${column}, descending.`,
    );
  };

  if (query.isPending) {
    return (
      <div className="flex flex-col gap-4">
        {filterBar()}
        <LoadingFrame label={t`Loading backups…`}>
          <div className="flex flex-col gap-4">
            <Skeleton className="my-1 h-5 w-48 max-w-full" />
            <TableSkeleton columns={9} rows={5} />
          </div>
        </LoadingFrame>
      </div>
    );
  }
  if (query.isError) {
    return (
      <div className="flex flex-col gap-4">
        {filterBar()}
        <LoadError
          title={<Trans>Backups could not be loaded</Trans>}
          error={query.error}
          onRetry={() => query.refetch()}
        />
      </div>
    );
  }
  const backups = query.data.pages.flatMap((page) => page.data);
  const filtered = hasAdminBackupFilters(filters);
  const partial = query.hasNextPage;
  const count = new Intl.NumberFormat(i18n.locale).format(backups.length);
  if (backups.length === 0 && !filtered) {
    return (
      <EmptyState
        data-empty="admin-backups"
        vignette="backups"
        title={<Trans>No backups yet</Trans>}
        description={
          <Trans>
            Backups of every server appear here as soon as a server user or a schedule creates one.
          </Trans>
        }
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {filterBar(
        backups.length > 0
          ? {
              status: partial
                ? t`${count} backups loaded; sorting and totals cover these.`
                : t`${count} backups shown.`,
              aside: <AdminBackupsSummaryLine summary={summarizeAdminBackups(backups)} />,
            }
          : undefined,
      )}
      <p role="status" className="sr-only">
        {announcement}
      </p>
      {backups.length === 0 ? (
        <EmptyState
          data-empty="admin-backups-filtered"
          vignette="search"
          title={<Trans>No backup matches the filters</Trans>}
          description={<Trans>Change or reset the filters to see more backups.</Trans>}
          action={
            <Button variant="outline" onClick={onReset}>
              <Trans>Reset filters</Trans>
            </Button>
          }
        />
      ) : (
        <AdminBackupsTable
          backups={sortAdminBackups(backups, sort)}
          sort={sort}
          onSort={onSort}
          partial={partial}
          onChanged={refresh}
          onAnnounce={setAnnouncement}
        />
      )}
      {query.hasNextPage && (
        <div>
          <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
            <Trans>Load more backups</Trans>
          </LoadMoreButton>
        </div>
      )}
    </div>
  );
}
