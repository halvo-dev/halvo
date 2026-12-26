// The databases part of `/admin/servers/$serverId` (SPEC-0007 AC-15, D22,
// P-SRV-09, Behavior § 3): the server's database limit (0 = turned off) with
// its editor, and every database of the server with create on a chosen host,
// rotate and delete. Admins see no password: the admin API has no password
// read (D22); the owner sees it on the server page.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type FormEvent, useEffect, useId, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { useDatabaseHosts } from "@/features/databases/database-hosts-page";
import { DatabaseCreateDialog, DatabaseList } from "@/features/databases/database-list";
import {
  DATABASE_LIMIT_MAX,
  DATABASE_POLL_MS,
  databaseKeys,
  isDatabaseSettling,
  parseWhole,
} from "@/features/databases/database-model";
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
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm">
          <h2 id={headingId} className="text-section">
            {t`Databases`}
          </h2>
          {limitText !== undefined && (
            <p data-fact="database-limit" className="text-muted-foreground tabular-nums">
              {limitText}
            </p>
          )}
        </div>
        {canManage && canHosts && (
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
        )}
      </div>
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
  const id = useId();
  const queryClient = useQueryClient();
  const server = admin.server;
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const raw = String(new FormData(event.currentTarget).get("database_limit") ?? "");
    const value = parseWhole(raw, 0, DATABASE_LIMIT_MAX);
    if (value === undefined) {
      setError(t`Enter a whole number from 0 to 100.`);
      event.currentTarget.querySelector<HTMLElement>('[name="database_limit"]')?.focus();
      return;
    }
    setError(undefined);
    setStatus("");
    setPending(true);
    try {
      const saved = await unwrap(
        api.PATCH("/api/application/servers/{server_id}/feature-limits", {
          params: { path: { server_id: server.id } },
          body: { backup_limit: server.backup_limit ?? 0, database_limit: value },
        }),
      );
      const limit = saved.database_limit ?? value;
      setStatus(
        limit === 0
          ? t`Databases are now turned off for this server.`
          : t`The database limit is now ${n(limit)}.`,
      );
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
      await onSaved();
    } catch (failure) {
      setError(failureText(i18n, failure, t`The database limit could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-2">
      <Label htmlFor={`${id}-limit`}>{t`Database limit`}</Label>
      <div className="flex flex-wrap items-start gap-2">
        <Input
          id={`${id}-limit`}
          name="database_limit"
          type="number"
          inputMode="numeric"
          min={0}
          max={DATABASE_LIMIT_MAX}
          step={1}
          defaultValue={server.database_limit ?? 0}
          autoComplete="off"
          className="h-10 w-32 tabular-nums"
          aria-invalid={error !== undefined}
          aria-describedby={`${id}-limit-hint${error !== undefined ? ` ${id}-limit-error` : ""}`}
        />
        <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Saving…</Trans> : <Trans>Save the database limit</Trans>}
        </Button>
      </div>
      <p id={`${id}-limit-hint`} className="text-sm text-muted-foreground">
        <Trans>
          0 to 100 databases the owner and subusers may create. 0 turns databases off; existing
          databases stay.
        </Trans>
      </p>
      {error !== undefined && (
        <p id={`${id}-limit-error`} className="text-sm text-destructive">
          {error}
        </p>
      )}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </form>
  );
}
