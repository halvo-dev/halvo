// `/admin/backups/suspicious` (SPEC-0006 AC-29, D30, D86, ADR-0022): snapshots
// the panel did not create and paths outside the restic layout of a
// repository. They are evidence and never deleted automatically; an admin
// marks one as reviewed or deletes it explicitly by its ID. Paths and tags
// come from the repository and are rendered as text only (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { CheckIcon, ShieldCheckIcon, Trash2Icon, XIcon } from "lucide-react";
import { useId, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { AdminBackupsFrame } from "@/features/backups/admin-backups-nav";
import {
  ADMIN_PAGE_SIZE,
  backupKeys,
  type SuspiciousFilters,
  type SuspiciousSnapshot,
  shortSnapshotId,
} from "@/features/backups/backup-model";
import { Fact, Facts, occurrenceKeys } from "@/features/eggs/egg-preview";
import { selectClass } from "@/features/eggs/form-fields";
import { Pill } from "@/features/resources/resource-ui";
import { api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function SuspiciousPage({
  filters,
  onFilters,
}: {
  filters: SuspiciousFilters;
  onFilters: (filters: SuspiciousFilters) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const id = useId();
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
        <search className="flex flex-col gap-2">
          <div className="flex max-w-xs flex-col gap-1.5">
            <Label htmlFor={`${id}-kind`}>{t`Kind`}</Label>
            <select
              id={`${id}-kind`}
              className={selectClass}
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
            </select>
          </div>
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
        </search>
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
            <SuspiciousCard item={item} onChanged={refresh} />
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
  onChanged,
}: {
  item: SuspiciousSnapshot;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const headingId = useId();
  const canManage = canPerform(user, "admin.backups.manage");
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
  }

  return (
    <Card role="article" aria-labelledby={headingId} data-suspicious={item.id}>
      <CardContent className="flex flex-col gap-3">
        <div className="flex min-w-0 flex-col gap-1.5">
          <h2 id={headingId} className="font-medium break-words">
            {label}
          </h2>
          <span className="flex flex-wrap gap-1.5">
            {item.reviewed ? (
              <Pill tone="neutral" data-badge="reviewed">
                {t`Reviewed`}
              </Pill>
            ) : (
              <Pill tone="warn" data-badge="unreviewed">
                {t`Not reviewed`}
              </Pill>
            )}
          </span>
        </div>
        <Facts>
          <Fact label={t`Repository`}>
            <code translate="no" className="font-mono text-xs break-all">
              {item.repository_id}
            </code>
          </Fact>
          {item.snapshot_id !== null && (
            <Fact label={t`Snapshot ID`}>
              <code translate="no" className="font-mono text-xs break-all">
                {item.snapshot_id}
              </code>
            </Fact>
          )}
          {item.path !== null && (
            <Fact label={t`Path`}>
              <code translate="no" className="font-mono text-xs break-all">
                {item.path}
              </code>
            </Fact>
          )}
          {item.bytes !== null && (
            <Fact label={t`Size`}>{formatBytes(item.bytes, i18n.locale)}</Fact>
          )}
          {item.time !== null && (
            <Fact label={t`Snapshot time`}>{formatDateTime(item.time, i18n.locale)}</Fact>
          )}
          {item.tags.length > 0 && (
            <Fact label={t`Tags`}>
              <ul className="flex flex-wrap gap-1" translate="no">
                {occurrenceKeys(item.tags).map((key, index) => (
                  <li key={key}>
                    <code className="rounded bg-muted px-1 font-mono text-xs break-all">
                      {item.tags[index]}
                    </code>
                  </li>
                ))}
              </ul>
            </Fact>
          )}
          <Fact label={t`First seen`}>{formatDateTime(item.first_seen_at, i18n.locale)}</Fact>
        </Facts>
        {canManage && (
          <div className="flex flex-wrap gap-2">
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
            <ConfirmDialog
              trigger={
                <>
                  <Trash2Icon aria-hidden="true" />
                  <Trans>Delete</Trans>
                </>
              }
              triggerLabel={t`Delete ${label}`}
              title={t`Delete ${label}?`}
              description={
                <Trans>
                  The data is removed from the repository by an exclusive job; other operations on
                  this repository wait for it. Keep it instead if you still need it as evidence.
                </Trans>
              }
              confirmLabel={t`Delete data`}
              pendingLabel={t`Deleting…`}
              destructive
              onConfirm={() => review("delete")}
            />
          </div>
        )}
        <p role="status" className="text-sm">
          {status}
        </p>
      </CardContent>
    </Card>
  );
}
