// `/servers/$serverId/databases` (SPEC-0007 AC-15, P-UI-06): the databases of
// a server with the limit (0 = turned off), create, connection details, show
// and rotate the password, and delete. Actions follow the caller's
// effective_permissions; the panel decides every request (S-01).

import { Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
import { useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Skeleton } from "@/components/ui/skeleton";
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import { AdminServerDatabases } from "@/features/databases/admin-server-databases";
import { DatabaseCreateDialog, DatabaseList } from "@/features/databases/database-list";
import {
  DATABASE_POLL_MS,
  databaseKeys,
  isDatabaseSettling,
} from "@/features/databases/database-model";
import { AdminGroup, useAdminView } from "@/features/eggs/admin-server-page";
import { SectionHead } from "@/features/servers/section-head";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import { api, type Server, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function ServerDatabasesPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <DatabasesTab server={server} />}</ServerFrame>
  );
}

/**
 * TASK-0435: with the admin sections shown, the admin section (host choice,
 * limit; no passwords, D22) takes the place of the owner's list, so the tab
 * never lists the databases twice. On a server of their own an admin turns
 * the admin sections off to see the owner's list with its passwords. The
 * owner's list also stands in when the admin data could not be loaded, below
 * the error, for a viewer who may read it. The group keeps its place in the
 * tree, so its switch keeps the focus.
 */
function DatabasesTab({ server }: { server: Server }) {
  const user = useCurrentUser();
  const view = useAdminView(server);
  const adminList = view.enabled && canPerform(user, "admin.servers.databases", server);
  const canRead = canPerform(user, "server.databases.read", server);
  const adminFailed = view.enabled && view.state.isError;
  const ownerList = !adminList && (canRead || !view.allowed);
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {ownerList && <ServerDatabases server={server} />}
      <AdminGroup key="admin" view={view} first={!ownerList}>
        {(loaded) => (
          <AdminServerSection id="server-databases" report={view.report}>
            <AdminServerDatabases
              admin={loaded}
              deleting={view.deleting}
              onChanged={view.onChanged}
            />
          </AdminServerSection>
        )}
      </AdminGroup>
      {adminList && adminFailed && canRead && <ServerDatabases server={server} />}
    </div>
  );
}

export function databaseListQueryOptions(serverId: string, enabled: boolean) {
  return queryOptions({
    queryKey: databaseKeys.server(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/databases", {
          params: { path: { server_id: serverId } },
        }),
      ),
    enabled,
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.data.some((database) => isDatabaseSettling(database.state)) === true
        ? DATABASE_POLL_MS
        : false,
  });
}

function ServerDatabases({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const canRead = canPerform(user, "server.databases.read", server);
  const canCreate = canPerform(user, "server.databases.create", server);
  const query = useQuery(databaseListQueryOptions(server.id, canRead));
  const [status, setStatus] = useState("");
  const fullId = useId();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: databaseKeys.server(server.id) });
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }

  if (!canRead) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the databases of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }

  const limit = server.database_limit ?? 0;
  const databases = query.data?.data ?? [];
  const disabled = limit === 0;
  const full = !disabled && databases.length >= limit;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  return (
    <div className="flex flex-col gap-6">
      <AdminHostNotice />
      <section aria-labelledby={headingId} className="flex flex-col gap-4">
        {/* TASK-0303 (density rule 2): the count sits on the heading's line.
            TASK-0306: the explanation sits behind an info button. */}
        <SectionHead
          id={headingId}
          headingRef={headingRef}
          title={t`Databases`}
          count={
            !disabled &&
            query.isSuccess && (
              <p data-fact="database-limit" className="text-muted-foreground tabular-nums">
                {t`${n(databases.length)} of ${n(limit)} databases used`}
              </p>
            )
          }
          aboutLabel={t`About databases`}
          about={
            <Trans>
              MySQL or MariaDB databases for plugins and mods of this server. Each database has its
              own user that can only access it.
            </Trans>
          }
          action={
            canCreate &&
            !disabled && (
              <>
                <DatabaseCreateDialog
                  scope="client"
                  serverId={server.id}
                  serverName={server.name}
                  disabled={full}
                  describedBy={full ? fullId : undefined}
                  onCreated={async (created) => {
                    setStatus(t`The database “${created.schema}” is being created.`);
                    await refresh();
                  }}
                />
                {full && (
                  <p id={fullId} className="text-sm text-muted-foreground">
                    <Trans>The database limit is reached. Delete a database or ask an admin.</Trans>
                  </p>
                )}
              </>
            )
          }
        />
        {/* §3.10 (TASK-0298): with no databases the empty state says it once. */}
        {disabled && !(query.isSuccess && databases.length === 0) && (
          <Alert data-notice="databases-disabled">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>
              <Trans>
                Databases are turned off for this server (database limit 0). An admin can set a
                limit.
              </Trans>
            </AlertDescription>
          </Alert>
        )}
        <p role="status" className="text-sm empty:sr-only">
          {status}
        </p>
        {query.isPending ? (
          <div aria-busy="true" className="flex flex-col divide-y rounded-xl border bg-card">
            <p role="status" className="sr-only">
              {t`Loading the databases…`}
            </p>
            {[0, 1].map((row) => (
              <div
                key={row}
                className="grid grid-cols-1 gap-x-6 gap-y-3 px-4 py-3.5 sm:grid-cols-[9.5rem_minmax(0,1fr)]"
              >
                <Skeleton className="h-4 w-16" />
                <div className="flex flex-col gap-3">
                  <Skeleton className="h-4 w-48 max-w-full" />
                  <div className="grid grid-cols-2 gap-3 xl:grid-cols-4">
                    <Skeleton className="h-8" />
                    <Skeleton className="h-8" />
                    <Skeleton className="h-8" />
                    <Skeleton className="h-8" />
                  </div>
                </div>
              </div>
            ))}
          </div>
        ) : query.isError ? (
          <LoadError
            title={<Trans>The databases could not be loaded</Trans>}
            error={query.error}
            onRetry={() => query.refetch()}
          />
        ) : databases.length === 0 ? (
          <EmptyState
            data-empty={disabled ? "databases-off" : "databases"}
            vignette="databases"
            titleAs="h3"
            title={
              disabled ? <Trans>Databases are turned off</Trans> : <Trans>No databases yet</Trans>
            }
            description={
              disabled ? (
                <Trans>
                  Databases are turned off for this server (database limit 0). An admin can set a
                  limit.
                </Trans>
              ) : canCreate ? (
                <Trans>Create a database when a plugin or mod needs one.</Trans>
              ) : (
                <Trans>This server has no databases.</Trans>
              )
            }
          />
        ) : (
          <DatabaseList
            scope="client"
            serverId={server.id}
            serverName={server.name}
            databases={databases}
            listKey={databaseKeys.server(server.id)}
            focusAfterRemoval={headingRef}
            actions={{
              rotate: canPerform(user, "server.databases.update", server),
              delete: canPerform(user, "server.databases.delete", server),
              viewPassword: canPerform(user, "server.databases.view_password", server),
            }}
            onChanged={refresh}
          />
        )}
      </section>
    </div>
  );
}

/** Setup § "without a host the databases page explains it": shown to admins only. */
function AdminHostNotice() {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.database_hosts.manage");
  const hosts = useQuery({
    queryKey: [...databaseKeys.hosts(), "first"],
    queryFn: () =>
      unwrap(api.GET("/api/application/database-hosts", { params: { query: { limit: 1 } } })),
    enabled: allowed,
    retry: false,
  });
  if (!hosts.isSuccess || hosts.data.data.length > 0) return null;
  return (
    <Alert data-notice="no-database-host">
      <TriangleAlertIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>No database host is set up</Trans>
      </AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-2">
        <span>
          <Trans>
            Databases cannot be created on this instance until an admin adds a database host.
          </Trans>
        </span>
        <Link to="/admin/database-hosts" className={buttonVariants({ variant: "outline" })}>
          <Trans>Set up database hosts</Trans>
        </Link>
      </AlertDescription>
    </Alert>
  );
}
