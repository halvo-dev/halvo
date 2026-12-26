// The databases part of `/admin/servers/$serverId` (SPEC-0007 AC-15, D22,
// P-SRV-09, Behavior § 3): the server's database limit (0 = turned off) with
// its editor, and every database of the server with create on a chosen host,
// rotate and delete. Admins see no password: the admin API has no password
// read (D22); the owner sees it on the server page.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useEffect, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { FeatureLimitForm } from "@/features/admin-servers/feature-limit-form";
import { useDatabaseHosts } from "@/features/databases/database-hosts-page";
import { DatabaseCreateDialog, DatabaseList } from "@/features/databases/database-list";
import {
  DATABASE_LIMIT_MAX,
  DATABASE_POLL_MS,
  databaseKeys,
  isDatabaseSettling,
} from "@/features/databases/database-model";
import { SectionHead } from "@/features/servers/section-head";
import { serverKeys } from "@/features/servers/server-queries";
import { type AdminServer, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function AdminServerDatabases({
  admin,
  deleting,
  onChanged,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const server = admin.server;
  const canManage = canPerform(user, "admin.servers.databases", server);
  const canHosts = canPerform(user, "admin.database_hosts.manage");
  const listKey = databaseKeys.adminServer(server.id);
  const query = useQuery({
    queryKey: listKey,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/servers/{server_id}/databases", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canManage,
    retry: false,
    refetchInterval: (state) =>
      state.state.data?.data.some((database) => isDatabaseSettling(database.state)) === true
        ? DATABASE_POLL_MS
        : false,
  });
  const hosts = useDatabaseHosts(canManage && canHosts && !deleting);
  const [status, setStatus] = useState("");
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const limit = server.database_limit;

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: listKey });
    await queryClient.invalidateQueries({ queryKey: databaseKeys.server(server.id) });
    await queryClient.invalidateQueries({ queryKey: databaseKeys.hosts() });
  }

  const hostList = hosts.data?.pages.flatMap((page) => page.data) ?? [];
  // F7: the create dialog offers every host, so further pages are read too
  // (bounded by the host count); a failed page shows a retry instead.
  const { hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage } = hosts;
  useEffect(() => {
    if (hasNextPage && !isFetchingNextPage && !isFetchNextPageError) void fetchNextPage();
  }, [hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage]);
  const hostsFailed = hosts.isError;
  const databases = query.data?.data ?? [];

  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const limitText =
    limit === undefined
      ? undefined
      : limit === 0
        ? t`0 (databases turned off)`
        : query.isSuccess
          ? t`${n(databases.length)} of ${n(limit)} databases used`
          : t`Limit ${n(limit)}`;

  // TASK-0313 (density rule 6, rule 11): laid out like the server's own
  // databases page — heading row with the count and the one primary action,
  // then the framed table without a card around it, the limit form below.
  return (
    <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-4">
      <SectionHead
        id={headingId}
        headingRef={headingRef}
        title={t`Databases`}
        count={
          limitText !== undefined && (
            <p data-fact="database-limit" className="text-muted-foreground tabular-nums">
              {limitText}
            </p>
          )
        }
        action={
          canManage &&
          canHosts && (
            <div className="flex flex-wrap items-start gap-2">
              <Link to="/admin/database-hosts" className={buttonVariants({ variant: "outline" })}>
                <Trans>Database hosts</Trans>
              </Link>
              {!deleting && (
                <DatabaseCreateDialog
                  scope="admin"
                  serverId={server.id}
                  serverName={server.name}
                  hosts={hostList}
                  disabled={hostList.length === 0}
                  onCreated={async (created) => {
                    setStatus(t`The database “${created.schema}” is being created.`);
                    await refresh();
                  }}
                />
              )}
            </div>
          )
        }
      />
      {canManage && (
        <>
          {canHosts && hostsFailed && (
            <div className="flex flex-col items-start gap-2 text-sm" data-hosts-error="">
              <p role="alert" className="break-words text-destructive">
                {t`Not every database host could be loaded: ${failureText(
                  i18n,
                  hosts.error,
                  t`Check your connection.`,
                )}`}
              </p>
              <Button
                variant="outline"
                onClick={() =>
                  void (isFetchNextPageError ? hosts.fetchNextPage() : hosts.refetch())
                }
              >
                <Trans>Load the hosts again</Trans>
              </Button>
            </div>
          )}
          {canHosts && hosts.isSuccess && !hasNextPage && hostList.length === 0 && (
            <p className="text-sm text-muted-foreground">
              <Trans>Add a database host first.</Trans>
            </p>
          )}
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
          {query.isPending ? (
            <div aria-busy="true">
              <p role="status" className="sr-only">
                {t`Loading the databases…`}
              </p>
              <Skeleton className="h-24 w-full" />
            </div>
          ) : query.isError ? (
            <LoadError
              title={t`The databases could not be loaded.`}
              error={query.error}
              onRetry={() => query.refetch()}
            />
          ) : databases.length === 0 ? (
            <p className="text-sm text-muted-foreground" data-empty="admin-databases">
              <Trans>This server has no databases.</Trans>
            </p>
          ) : (
            <DatabaseList
              scope="admin"
              serverId={server.id}
              serverName={server.name}
              databases={databases}
              listKey={listKey}
              focusAfterRemoval={headingRef}
              actions={{ rotate: !deleting, delete: !deleting, viewPassword: false }}
              onChanged={refresh}
            />
          )}
          {databases.length > 0 && (
            <p className="text-sm text-muted-foreground">
              <Trans>
                Passwords are only shown to the server's users with the permission to see them.
              </Trans>
            </p>
          )}
        </>
      )}
      {!deleting && canPerform(user, "admin.servers.resources", server) && (
        <DatabaseLimitForm admin={admin} onSaved={onChanged} />
      )}
    </section>
  );
}

/** Behavior § 3: `PATCH …/feature-limits` with database_limit 0–100 (backup_limit is required and kept). */
function DatabaseLimitForm({
  admin,
  onSaved,
}: {
  admin: AdminServer;
  onSaved: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const server = admin.server;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  async function save(value: number): Promise<{ status: string } | { error: string }> {
    // The panel requires the backup limit in the same request: it stays as it is.
    const backupLimit = server.backup_limit ?? 0;
    let saved: number | undefined;
    try {
      const limits = await unwrap(
        api.PATCH("/api/application/servers/{server_id}/feature-limits", {
          params: { path: { server_id: server.id } },
          body: { backup_limit: backupLimit, database_limit: value },
        }),
      );
      saved = limits.database_limit;
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
      await onSaved();
    } catch (failure) {
      return {
        error: failureText(i18n, failure, t`The database limit could not be saved. Try again.`),
      };
    }
    const limit = saved ?? value;
    return {
      status:
        limit === 0
          ? t`Databases are now turned off for this server.`
          : t`The database limit is now ${n(limit)}.`,
    };
  }

  return (
    <FeatureLimitForm
      name="database_limit"
      label={t`Database limit`}
      hint={
        <Trans>
          0 to 100 databases the owner and subusers may create. 0 turns databases off; existing
          databases stay.
        </Trans>
      }
      current={server.database_limit ?? 0}
      max={DATABASE_LIMIT_MAX}
      saveLabel={t`Save the database limit`}
      invalidText={t`Enter a whole number from 0 to 100.`}
      onSave={save}
    />
  );
}
