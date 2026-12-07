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
import { type ReactNode, useId, useState } from "react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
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
import { selectClass } from "@/features/eggs/form-fields";
import { useAllNodes } from "@/features/nodes/node-queries";
import { api, type Backup, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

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
        filterBar={
          <AdminBackupsFilterBar filters={filters} set={set} onReset={() => onFilters({})} />
        }
      />
    </AdminBackupsFrame>
  );
}

/**
 * The filters over the table (TASK-0312, density rule 8): one compact chip row
 * (state, server) and the node and target as small selects whose first option
 * names them, no labelled filter block.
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
  const id = useId();
  const stateLabel = useBackupStateLabel();
  const targets = useBackupTargets();
  const nodes = useAllNodes();
  const filtered = hasAdminBackupFilters(filters);
  return (
    <search aria-label={t`Filter backups`} className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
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
        <span aria-hidden="true" className="hidden h-5 w-px bg-border sm:block" />
        <FilterChipGroup label={t`Server`}>
          <FilterChip
            pressed={filters.orphaned === undefined}
            onClick={() => set({ orphaned: undefined })}
          >
            {t`All servers`}
          </FilterChip>
          <FilterChip pressed={filters.orphaned === false} onClick={() => set({ orphaned: false })}>
            {t`Existing`}
          </FilterChip>
          <FilterChip pressed={filters.orphaned === true} onClick={() => set({ orphaned: true })}>
            {t`Deleted`}
          </FilterChip>
        </FilterChipGroup>
        {nodes.allowed && !nodes.loading && !nodes.failed && (
          <>
            <label htmlFor={`${id}-node`} className="sr-only">
              {t`Node`}
            </label>
            <select
              id={`${id}-node`}
              className={cn(selectClass, "h-8 w-auto max-w-56 pointer-coarse:h-11")}
              value={filters.node_id ?? ""}
              onChange={(event) => set({ node_id: event.currentTarget.value || undefined })}
            >
              <option value="">{t`All nodes`}</option>
              {nodes.nodes.map((node) => (
                <option key={node.id} value={node.id}>
                  {node.name}
                </option>
              ))}
            </select>
          </>
        )}
        {targets.isSuccess && (
          <>
            <label htmlFor={`${id}-target`} className="sr-only">
              {t`Target`}
            </label>
            <select
              id={`${id}-target`}
              className={cn(selectClass, "h-8 w-auto max-w-56 pointer-coarse:h-11")}
              value={filters.target_id ?? ""}
              onChange={(event) => set({ target_id: event.currentTarget.value || undefined })}
            >
              <option value="">{t`All targets`}</option>
              {targets.data.data.map((target) => (
                <option key={target.id} value={target.id}>
                  {target.name}
                </option>
              ))}
            </select>
          </>
        )}
        {filtered && (
          <Button variant="ghost" onClick={onReset}>
            <XIcon aria-hidden="true" />
            <Trans>Reset filters</Trans>
          </Button>
        )}
      </div>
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
    </search>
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
