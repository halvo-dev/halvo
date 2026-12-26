// TASK-0593 (F2-AO-12): every panel-managed database of one host
// (listDatabaseHostDatabases, admin.database_hosts.read), in the host row's
// expansion, page by page. A row links to its server; a database whose server
// was removed is marked as orphaned (its cleanup lives on the orphaned page).
// Credentials are never part of the list.
import { Trans, useLingui } from "@lingui/react/macro";
import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useId } from "react";
import { LoadError } from "@/components/load-error";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Skeleton } from "@/components/ui/skeleton";
import {
  ADMIN_PAGE_SIZE,
  type DatabaseHost,
  databaseKeys,
} from "@/features/databases/database-model";
import { DatabaseStatePill } from "@/features/databases/database-ui";
import { Pill } from "@/features/resources/resource-ui";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function hostDatabasesQueryOptions(hostId: string) {
  return infiniteQueryOptions({
    queryKey: [...databaseKeys.hosts(), hostId, "databases"] as const,
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/application/database-hosts/{host_id}/databases", {
          params: {
            path: { host_id: hostId },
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
  });
}

const linkClass =
  "rounded-sm font-mono text-xs break-all underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

export function HostDatabases({ host }: { host: DatabaseHost }) {
  const { t } = useLingui();
  const headingId = useId();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.database_hosts.read");
  const query = useInfiniteQuery({ ...hostDatabasesQueryOptions(host.id), enabled: allowed });
  if (!allowed) return null;

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the databases…`}
        </p>
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-full" />
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        title={<Trans>The databases could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else {
    const rows = query.data.pages.flatMap((page) => page.data);
    body =
      rows.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-empty="host-databases">
          <Trans>No database on this host that you can see.</Trans>
        </p>
      ) : (
        <>
          <ul aria-labelledby={headingId} className="flex flex-col divide-y rounded-lg border">
            {rows.map(({ database, server_id: serverId }) => (
              <li
                key={database.id}
                className="flex flex-col gap-1 px-3 py-2 text-sm sm:flex-row sm:items-center sm:gap-4"
                data-host-database={database.id}
              >
                <span className="flex min-w-0 flex-col sm:w-1/2 sm:shrink-0 lg:w-2/5">
                  <code translate="no" className="font-mono text-xs font-medium break-all">
                    {database.schema}
                  </code>
                  <span className="text-xs text-muted-foreground">
                    {t`User`}{" "}
                    <code translate="no" className="font-mono break-all">
                      {database.username}
                    </code>
                  </span>
                </span>
                <span className="flex min-w-0 flex-wrap items-center gap-2">
                  {serverId !== null ? (
                    <span className="min-w-0">
                      <span className="text-muted-foreground">{t`Server`} </span>
                      <Link
                        to="/admin/servers/$serverId"
                        params={{ serverId }}
                        className={linkClass}
                        translate="no"
                      >
                        {serverId}
                      </Link>
                    </span>
                  ) : (
                    <Pill tone="warn" data-badge="orphaned">
                      {t`Orphaned: the server was removed`}
                    </Pill>
                  )}
                  <DatabaseStatePill state={database.state} />
                </span>
              </li>
            ))}
          </ul>
          {query.hasNextPage && (
            <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
              <Trans>Load more databases</Trans>
            </LoadMoreButton>
          )}
        </>
      );
  }

  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-2">
      {/* h2: the page has no other heading between its h1 and this one. */}
      <h2 id={headingId} className="font-medium">
        {t`Databases on ${host.name}`}
      </h2>
      {body}
    </section>
  );
}
