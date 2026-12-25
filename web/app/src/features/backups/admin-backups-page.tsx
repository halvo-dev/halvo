// `/admin/backups` (SPEC-0006 AC-29, D27, D29, D36, D39, D45, D84): every
// backup of the instance with filters, including backups of deleted servers
// (orphaned). Admins rename, lock and unlock, delete, restore into a server on
// the same node, force-fail a stuck backup with proof, and create a server
// from a backup. The panel decides every request (S-01).
// TASK-0290 (P-08): a summary strip, filters as chips and one table with a
// row menu and row expansion (admin-backups-table.tsx) instead of cards.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { XIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { FilterBar, FilterField, FilterSelect } from "@/features/admin/admin-filters";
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
import {
  AdminBackupsSummaryStrip,
  AdminBackupsTable,
} from "@/features/backups/admin-backups-table";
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

/**
 * A chip group is as wide as its chips and wraps inside the bar. From `sm` its
 * label stands beside it: two rows with labels above would push the table down.
 */
const chipFieldClass =
  "max-w-full basis-full sm:w-auto sm:flex-initial sm:flex-row sm:items-center sm:gap-2.5";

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
        filterBar={
          <AdminBackupsFilterBar filters={filters} set={set} onReset={() => onFilters({})} />
        }
      />
    </AdminBackupsFrame>
  );
}

/**
 * The filters over the table (TASK-0312, density rule 8): state and server as
 * chips, node and target as selects, in the shared filter bar.
 */
function AdminBackupsFilterBar({
  filters,
  set,
  onReset,
}: {
  filters: AdminBackupFilters;
  set: (patch: FilterPatch) => void;
  onReset: () => void;
}) {
  const { t } = useLingui();
  const stateLabel = useBackupStateLabel();
  const targets = useBackupTargets();
  const nodes = useAllNodes();
  const canReset = hasAdminBackupFilters(filters);
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <FilterBar label={t`Filter backups`} onReset={canReset ? onReset : undefined}>
        <FilterField label={t`State`} className={chipFieldClass}>
          <FilterChipGroup label={t`State`}>
            <FilterChip
              pressed={filters.state === undefined}
              onClick={() => set({ state: undefined })}
            >
              {t`All`}
            </FilterChip>
            {STATES.map((state) => (
              <FilterChip
                key={state}
                pressed={filters.state === state}
                onClick={() => set({ state })}
              >
                {stateLabel(state)}
              </FilterChip>
            ))}
          </FilterChipGroup>
        </FilterField>
        <FilterField label={t`Server`} className={chipFieldClass}>
          <FilterChipGroup label={t`Server`}>
            <FilterChip
              pressed={filters.orphaned === undefined}
              onClick={() => set({ orphaned: undefined })}
            >
              {t`All servers`}
            </FilterChip>
            <FilterChip
              pressed={filters.orphaned === false}
              onClick={() => set({ orphaned: false })}
            >
              {t`Existing`}
            </FilterChip>
            <FilterChip pressed={filters.orphaned === true} onClick={() => set({ orphaned: true })}>
              {t`Deleted`}
            </FilterChip>
          </FilterChipGroup>
        </FilterField>
        {/* One unit, so that neither select wraps onto a line of its own. */}
        <div className="flex min-w-0 basis-full flex-wrap gap-3 sm:basis-auto">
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
        </div>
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
  filterBar: ReactNode;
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
        {filterBar}
        <LoadingFrame label={t`Loading backups…`}>
          <div className="flex flex-col gap-4">
            <Skeleton className="h-[5.25rem] w-full rounded-xl" />
            <TableSkeleton columns={9} rows={5} />
          </div>
        </LoadingFrame>
      </div>
    );
  }
  if (query.isError) {
    return (
      <div className="flex flex-col gap-4">
        {filterBar}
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
      {backups.length > 0 && (
        <AdminBackupsSummaryStrip summary={summarizeAdminBackups(backups)} partial={partial} />
      )}
      {filterBar}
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
        <>
          <p className="text-sm text-muted-foreground">
            {partial
              ? t`${count} backups loaded; sorting covers these.`
              : t`${count} backups shown.`}
          </p>
          <AdminBackupsTable
            backups={sortAdminBackups(backups, sort)}
            sort={sort}
            onSort={onSort}
            partial={partial}
            onChanged={refresh}
            onAnnounce={setAnnouncement}
          />
        </>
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
