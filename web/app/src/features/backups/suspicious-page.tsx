// `/admin/backups/suspicious` (SPEC-0006 AC-29, D30, D86, ADR-0022): snapshots
// the panel did not create and paths outside the restic layout of a
// repository. They are evidence and never deleted automatically; an admin
// marks one as reviewed or deletes it explicitly by its ID. Paths and tags
// come from the repository and are rendered as text only (T-B07).

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { CheckIcon, ShieldCheckIcon, Trash2Icon, XIcon } from "lucide-react";
import { useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { FilterBar, FilterSelect } from "@/features/admin/admin-filters";
import { FactCell, FactGrid, Mono } from "@/features/admin/admin-ui";
import { AdminBackupsFrame } from "@/features/backups/admin-backups-nav";
import {
  ADMIN_PAGE_SIZE,
  backupKeys,
  type SuspiciousFilters,
  type SuspiciousSnapshot,
  shortSnapshotId,
} from "@/features/backups/backup-model";
import { Pill } from "@/features/resources/resource-ui";
import { pageHeading, type RemovalFocus, useRemovalFocus } from "@/lib/action-focus";
import { api, unwrap } from "@/lib/api";
import { headingFocusClass, useFocusReturn } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime } from "@/lib/format";
import { occurrenceKeys } from "@/lib/occurrence-keys";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function SuspiciousPage({
  filters,
  onFilters,
}: {
  filters: SuspiciousFilters;
  onFilters: (filters: SuspiciousFilters) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    <AdminBackupsFrame
      title={t`Suspicious backup data`}
      description={<Trans>Repository data the panel did not create, kept as evidence.</Trans>}
      info={
        <Trans>
          Snapshots and files in backup repositories that the panel did not create. They may come
          from a compromised node and are kept as evidence until you decide.
        </Trans>
      }
      allowed={canPerform(user, "admin.backups.read")}
      noPermission={t`You do not have permission to see suspicious backup data.`}
    >
      <div className="flex flex-col gap-4">
        <FilterBar label={t`Filter the suspicious data`}>
          <FilterSelect
            label={t`Kind`}
            className="flex-[1_1_100%] sm:w-60"
            value={filters.kind ?? ""}
            onChange={(event) => {
              const value = event.currentTarget.value;
              const kind = value === "snapshot" || value === "path" ? value : undefined;
              const { kind: _previous, ...rest } = filters;
              onFilters(kind !== undefined ? { ...rest, kind } : rest);
            }}
          >
            <option value="">{t`Snapshots and paths`}</option>
            <option value="snapshot">{t`Unknown snapshots`}</option>
            <option value="path">{t`Unknown paths`}</option>
          </FilterSelect>
        </FilterBar>
        {filters.node_id !== undefined && (
          <p className="flex flex-wrap items-center gap-2 text-sm">
            <span>
              <Trans>
                Only repositories of node{" "}
                <code translate="no" className="font-mono text-xs break-all">
                  {filters.node_id}
                </code>
              </Trans>
            </span>
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                const { node_id: _node, ...rest } = filters;
                onFilters(rest);
              }}
            >
              <XIcon aria-hidden="true" />
              <Trans>Show all nodes</Trans>
            </Button>
          </p>
        )}
        <SuspiciousResults filters={filters} />
      </div>
    </AdminBackupsFrame>
  );
}

function SuspiciousResults({ filters }: { filters: SuspiciousFilters }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const query = useInfiniteQuery({
    queryKey: backupKeys.suspicious(filters),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/backups/suspicious", {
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
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    retry: false,
  });
  const refresh = () =>
    queryClient.invalidateQueries({ queryKey: [...backupKeys.all, "suspicious"] });
  const removal = useRemovalFocus(pageHeading);

  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading suspicious data…`}
        </p>
        <Skeleton className="h-24 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>Suspicious data could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const items = query.data.pages.flatMap((page) => page.data);
  if (items.length === 0) {
    return (
      <p className="flex items-center gap-2 text-sm" data-empty="suspicious">
        <ShieldCheckIcon aria-hidden="true" className="size-5 shrink-0 text-success" />
        <Trans>Nothing suspicious was found in the backup repositories.</Trans>
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <ul className="flex flex-col gap-3" aria-label={t`Suspicious data`}>
        {items.map((item) => (
          <li key={item.id}>
            <SuspiciousCard item={item} removal={removal} onChanged={refresh} />
          </li>
        ))}
      </ul>
      {query.hasNextPage && (
        <div>
          <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
            <Trans>Load more</Trans>
          </LoadMoreButton>
        </div>
      )}
    </div>
  );
}

function SuspiciousCard({
  item,
  removal,
  onChanged,
}: {
  item: SuspiciousSnapshot;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const headingId = useId();
  const canManage = canPerform(user, "admin.backups.manage");
  const headingRef = useRef<HTMLHeadingElement>(null);
  const returnFocus = useFocusReturn();
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const label =
    item.kind === "snapshot"
      ? t`Unknown snapshot ${item.snapshot_id !== null ? shortSnapshotId(item.snapshot_id) : ""}`
      : t`Unknown path`;

  async function review(action: "reviewed" | "delete"): Promise<string | undefined> {
    try {
      await unwrap(
        api.POST("/api/application/backups/suspicious/{suspicious_id}/review", {
          params: { path: { suspicious_id: item.id } },
          body: { action },
        }),
      );
      if (action === "delete") removal.removed(String(item.id));
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The decision could not be saved. Try again.`);
    }
  }

  async function markReviewed() {
    setPending(true);
    const failure = await review("reviewed");
    setStatus(failure ?? t`Marked as reviewed.`);
    setPending(false);
    // The button is gone once the item is reviewed.
    if (failure === undefined) returnFocus(headingRef);
  }

  return (
    <Card role="article" aria-labelledby={headingId} data-suspicious={item.id}>
      <CardContent className="flex flex-col gap-4">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-3">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1.5">
            <h2
              id={headingId}
              ref={headingRef}
              tabIndex={-1}
              className={cn("font-semibold break-words", headingFocusClass)}
            >
              {label}
            </h2>
            {item.reviewed ? (
              <Pill tone="neutral" data-badge="reviewed">
                {t`Reviewed`}
              </Pill>
            ) : (
              <Pill tone="warn" data-badge="unreviewed">
                {t`Not reviewed`}
              </Pill>
            )}
          </div>
          {canManage && (
            <div className="flex min-w-0 flex-wrap gap-2">
              {!item.reviewed && (
                <Button
                  variant="outline"
                  aria-busy={pending}
                  aria-disabled={pending}
                  onClick={() => {
                    if (!pending) void markReviewed();
                  }}
                >
                  <CheckIcon aria-hidden="true" />
                  {pending ? <Trans>Marking…</Trans> : <Trans>Mark as reviewed</Trans>}
                </Button>
              )}
              <span className="contents" {...removal.control(String(item.id))}>
                <ConfirmDialog
                  trigger={
                    <>
                      <Trash2Icon aria-hidden="true" />
                      <Trans>Delete</Trans>
                    </>
                  }
                  triggerVariant="destructive"
                  triggerLabel={t`Delete ${label}`}
                  title={t`Delete ${label}?`}
                  description={
                    <Trans>
                      The data is removed from the repository by an exclusive job; other operations
                      on this repository wait for it. Keep it instead if you still need it as
                      evidence.
                    </Trans>
                  }
                  confirmLabel={t`Delete data`}
                  pendingLabel={t`Deleting…`}
                  destructive
                  finalFocus={removal.finalFocus}
                  onConfirm={() => review("delete")}
                />
              </span>
            </div>
          )}
        </div>
        <FactGrid className="grid-cols-1 sm:grid-cols-2 xl:grid-cols-3">
          <FactCell label={t`Repository`}>
            <Mono>{item.repository_id}</Mono>
          </FactCell>
          {item.time !== null && (
            <FactCell label={t`Snapshot time`}>{formatDateTime(item.time, i18n.locale)}</FactCell>
          )}
          {item.bytes !== null && (
            <FactCell label={t`Size`}>{formatBytes(item.bytes, i18n.locale)}</FactCell>
          )}
          <FactCell label={t`First seen`}>
            {formatDateTime(item.first_seen_at, i18n.locale)}
          </FactCell>
          {item.snapshot_id !== null && (
            <FactCell label={t`Snapshot ID`} wide>
              <Mono>{item.snapshot_id}</Mono>
            </FactCell>
          )}
          {item.path !== null && (
            <FactCell label={t`Path`} wide>
              <Mono>{item.path}</Mono>
            </FactCell>
          )}
          {item.tags.length > 0 && (
            <FactCell label={t`Tags`} wide>
              <ul className="flex flex-wrap gap-1" translate="no">
                {occurrenceKeys(item.tags).map((key, index) => (
                  <li key={key}>
                    <code className="rounded bg-muted px-1 font-mono text-xs break-all">
                      {item.tags[index]}
                    </code>
                  </li>
                ))}
              </ul>
            </FactCell>
          )}
        </FactGrid>
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
      </CardContent>
    </Card>
  );
}
