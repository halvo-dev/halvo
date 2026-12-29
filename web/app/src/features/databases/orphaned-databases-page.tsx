// `/admin/database-hosts/orphaned` (SPEC-0007 AC-15, D43, D54, D55): databases
// of deleted servers whose drop could not complete. Retry the cleanup now, or
// "forget" a row (the panel's record and cleanup access go; schema and user
// stay on the host). Both are refused with database_busy while an operation
// runs.

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { CircleCheckIcon, RotateCwIcon, Trash2Icon } from "lucide-react";
import { useId, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import { FactCell, FactGrid, Mono } from "@/features/admin/admin-ui";
import { DatabaseAdminFrame } from "@/features/databases/database-admin-nav";
import {
  ADMIN_PAGE_SIZE,
  DATABASE_POLL_MS,
  databaseKeys,
  type OrphanedDatabase,
} from "@/features/databases/database-model";
import { pageHeading, type RemovalFocus, useRemovalFocus } from "@/lib/action-focus";
import { api, problemCodeFromType, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

export function OrphanedDatabasesPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    <DatabaseAdminFrame
      title={t`Orphaned databases`}
      description={<Trans>Databases of deleted servers that are still on their host.</Trans>}
      info={
        <Trans>
          Databases of deleted servers that could not be removed from their host yet. The panel
          keeps retrying.
        </Trans>
      }
      allowed={canPerform(user, "admin.database_hosts.read")}
      noPermission={t`You do not have permission to see database hosts.`}
    >
      <OrphanList canManage={canPerform(user, "admin.database_hosts.manage")} />
    </DatabaseAdminFrame>
  );
}

function OrphanList({ canManage }: { canManage: boolean }) {
  const { t } = useLingui();
  const [status, setStatus] = useState("");
  const removal = useRemovalFocus(pageHeading);
  const query = useInfiniteQuery({
    queryKey: databaseKeys.orphaned(),
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/databases/orphaned", {
          params: {
            query: {
              limit: ADMIN_PAGE_SIZE,
              ...(pageParam !== undefined ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor ?? undefined,
    retry: false,
    refetchInterval: (state) =>
      state.state.data?.pages.some((page) =>
        page.data.some((row) => row.current_operation_id !== null),
      ) === true
        ? DATABASE_POLL_MS
        : false,
  });
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading orphaned databases…`}
        </p>
        <Skeleton className="h-32 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The orphaned databases could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const rows = query.data.pages.flatMap((page) => page.data);
  return (
    <div className="flex flex-col gap-3">
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
      {rows.length === 0 ? (
        <p className="flex items-start gap-2 text-sm" data-empty="orphaned">
          <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />
          <Trans>No orphaned databases. Every database of a deleted server was removed.</Trans>
        </p>
      ) : (
        <ul className="flex flex-col gap-3" aria-label={t`Orphaned databases`}>
          {rows.map((row) => (
            <li key={row.id}>
              <OrphanCard
                orphan={row}
                removal={removal}
                canManage={canManage}
                onStatus={setStatus}
              />
            </li>
          ))}
        </ul>
      )}
      {query.hasNextPage && (
        <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
          <Trans>Load more</Trans>
        </LoadMoreButton>
      )}
    </div>
  );
}

function OrphanCard({
  orphan,
  removal,
  canManage,
  onStatus,
}: {
  orphan: OrphanedDatabase;
  removal: RemovalFocus;
  canManage: boolean;
  onStatus: (status: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const headingId = useId();
  const busyId = useId();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const name = orphan.schema;
  const busy = orphan.current_operation_id !== null;
  const waiting = pending || busy;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const code =
    orphan.last_error_type !== null ? problemCodeFromType(orphan.last_error_type) : undefined;

  async function cleanup() {
    if (waiting) return;
    setPending(true);
    setError(undefined);
    try {
      await unwrap(
        api.POST("/api/application/databases/orphaned/{database_id}/cleanup", {
          params: { path: { database_id: orphan.id } },
        }),
      );
      onStatus(t`The cleanup of “${name}” was started.`);
      await queryClient.invalidateQueries({ queryKey: databaseKeys.orphaned() });
    } catch (failure) {
      setError(failureText(i18n, failure, t`The cleanup could not be started. Try again.`));
    } finally {
      setPending(false);
    }
  }

  async function forget(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/application/databases/orphaned/{database_id}", {
          params: { path: { database_id: orphan.id } },
        }),
      );
      removal.removed(orphan.id);
      onStatus(t`“${name}” was removed from the panel.`);
      await queryClient.invalidateQueries({ queryKey: databaseKeys.orphaned() });
      return undefined;
    } catch (failure) {
      return failureText(i18n, failure, t`The database could not be forgotten. Try again.`);
    }
  }

  const cleanupText = pending ? t`Starting…` : t`Retry cleanup`;
  return (
    <Card role="article" aria-labelledby={headingId} data-orphan={orphan.id}>
      <CardContent className="flex min-w-0 flex-col gap-4">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-3">
          <h2 id={headingId} className="font-mono text-sm font-medium break-all" translate="no">
            {orphan.schema}
          </h2>
          {canManage && (
            <div className="flex min-w-0 flex-wrap gap-2">
              <Button
                variant="outline"
                className="keeps-label"
                aria-busy={waiting}
                aria-disabled={waiting}
                aria-label={`${cleanupText}: ${name}`}
                {...(busy ? { "aria-describedby": busyId } : {})}
                onClick={() => void cleanup()}
              >
                <RotateCwIcon aria-hidden="true" />
                {cleanupText}
              </Button>
              <span className="contents" {...removal.control(orphan.id)}>
                <ConfirmDialog
                  trigger={
                    <>
                      <Trash2Icon aria-hidden="true" />
                      <Trans>Forget</Trans>
                    </>
                  }
                  triggerVariant="destructive"
                  triggerLabel={t`Forget: ${name}`}
                  triggerDisabled={busy}
                  triggerDescribedBy={busy ? busyId : undefined}
                  title={t`Forget ${name}?`}
                  description={
                    <Trans>
                      The panel removes its record and stops retrying. The database and its user
                      stay on the host; remove them there by hand.
                    </Trans>
                  }
                  confirmLabel={t`Forget database`}
                  pendingLabel={t`Removing…`}
                  destructive
                  finalFocus={removal.finalFocus}
                  onConfirm={forget}
                />
              </span>
            </div>
          )}
        </div>
        {busy && (
          <p id={busyId} className="text-sm text-muted-foreground">
            <Trans>A cleanup is running right now.</Trans>
          </p>
        )}
        {error !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
        <FactGrid className="grid-cols-1 sm:grid-cols-2 xl:grid-cols-3">
          <FactCell label={t`Former server`}>
            <span className="break-words hyphens-manual">{orphan.former_server_name}</span>
            <Mono className="block font-normal text-muted-foreground">
              {orphan.former_server_id}
            </Mono>
          </FactCell>
          <FactCell label={t`Database host`}>{orphan.host_name}</FactCell>
          <FactCell label={t`Username`}>
            <Mono>{orphan.username}</Mono>
          </FactCell>
          <FactCell label={t`Orphaned since`}>
            {formatDateTime(orphan.orphaned_at, i18n.locale)}
          </FactCell>
          <FactCell label={t`Cleanup attempts`}>
            {n(orphan.cleanup_attempts)}
            {orphan.last_cleanup_at !== null && (
              <span className="font-normal text-muted-foreground">
                {" "}
                {t`(last ${formatDateTime(orphan.last_cleanup_at, i18n.locale)})`}
              </span>
            )}
          </FactCell>
          {code !== undefined && (
            <FactCell label={t`Last error`} wide>
              {problemMessage(i18n, code)}
            </FactCell>
          )}
        </FactGrid>
      </CardContent>
    </Card>
  );
}
