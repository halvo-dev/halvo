// Offboarding (audit J-13, TASK-0221): a user who owns servers cannot be
// deleted (409 account_owns_servers). The user page lists the servers the
// user owns (listAdminServers with owner_id, filtered by the panel within
// the caller's node scope) and transfers all of them to another user, one
// owner change (PATCH …/details, D24) per server with its own result.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { LoadMoreButton } from "@/components/ui/load-more";
import { SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { isForbidden } from "@/features/admin/admin-ui";
import { adminKeys, adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { OwnerPicker, type PickedUser } from "@/features/admin-servers/owner-picker";
import type { AdminUser } from "@/features/admin-users/user-queries";
import { type AdminServerListItem, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform, holdsEverywhere } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** The servers the user owns, as far as the caller may see them. */
export function useOwnedServers(userId: string) {
  const current = useCurrentUser();
  const enabled = canPerform(current, "admin.servers.read");
  const query = useInfiniteQuery({
    ...adminServerListQueryOptions("", undefined, userId),
    enabled,
  });
  const servers = query.data?.pages.flatMap((page) => page.data);
  const everyNode = holdsEverywhere(current, "admin.servers.read");
  return {
    enabled,
    query,
    servers,
    /** The panel lists only servers on the caller's nodes: whether these are all nodes. */
    everyNode,
    /** Whether `servers` are all servers of the user, so that their number may be named. */
    complete: everyNode && servers !== undefined && !query.hasNextPage,
  };
}

type Result = { server: AdminServerListItem; error?: string };

/** Every server of the owner, fresh from the panel (all pages). */
export async function allOwned(ownerId: string): Promise<AdminServerListItem[]> {
  const out: AdminServerListItem[] = [];
  let cursor: string | undefined;
  do {
    const page = await unwrap(
      api.GET("/api/application/servers", {
        params: {
          query: { owner_id: ownerId, limit: 100, ...(cursor !== undefined ? { cursor } : {}) },
        },
      }),
    );
    out.push(...page.data);
    cursor = page.next_cursor ?? undefined;
  } while (cursor !== undefined);
  return out;
}

export function OwnedServersSection({ target }: { target: AdminUser }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const current = useCurrentUser();
  const queryClient = useQueryClient();
  const { enabled, query, servers, everyNode } = useOwnedServers(target.id);
  const canTransfer = canPerform(current, "admin.servers.details");
  const [heir, setHeir] = useState<PickedUser | undefined>(undefined);
  const [confirming, setConfirming] = useState(false);
  const [missingHeir, setMissingHeir] = useState(false);
  const [results, setResults] = useState<Result[] | undefined>(undefined);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const name = target.username;

  if (!enabled) return null;

  async function transfer() {
    if (heir === undefined) return;
    setResults(undefined);
    const owned = await allOwned(target.id);
    const done: Result[] = [];
    for (const server of owned) {
      try {
        await unwrap(
          api.PATCH("/api/application/servers/{server_id}/details", {
            params: { path: { server_id: server.id } },
            body: { owner_id: heir.id },
          }),
        );
        done.push({ server });
      } catch (error) {
        done.push({
          server,
          error: failureText(i18n, error, t`Check your connection and try again.`),
        });
      }
    }
    setResults(done);
    setHeir(undefined);
    await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
  }

  const heirLabel = heir?.label ?? "";
  let body: ReactNode;
  if (query.isPending) {
    body = (
      <p role="status" className="text-sm text-muted-foreground">
        {t`Loading the servers…`}
      </p>
    );
  } else if (query.isError) {
    body = isForbidden(query.error) ? (
      <p className="text-sm text-muted-foreground">
        <Trans>You do not have permission to see the servers of this user.</Trans>
      </p>
    ) : (
      <LoadError
        compact
        title={t`The servers could not be loaded.`}
        error={query.error}
        fallback={t`The servers could not be loaded.`}
        onRetry={() => query.refetch()}
      />
    );
  } else if (servers === undefined || servers.length === 0) {
    body = (
      <p className="text-sm text-muted-foreground" data-empty="owned-servers">
        {everyNode
          ? t`${name} owns no server.`
          : t`${name} owns no server on the nodes you can see. There may be others.`}
      </p>
    );
  } else {
    const count = servers.length;
    const more = query.hasNextPage;
    body = (
      <>
        <p className="text-sm">
          {!everyNode ? (
            <Plural
              value={count}
              one="# server on the nodes you can see. There may be others."
              other="# servers on the nodes you can see. There may be others."
            />
          ) : more ? (
            t`${name} owns more servers than shown here (${count} so far).`
          ) : count === 1 ? (
            t`${name} owns 1 server.`
          ) : (
            t`${name} owns ${count} servers.`
          )}
        </p>
        <ul aria-label={t`Servers of ${name}`} className="flex min-w-0 flex-col divide-y">
          {servers.map((server) => (
            <li key={server.id} className="flex min-w-0 flex-wrap items-center gap-2 py-2">
              <Link
                to="/admin/servers/$serverId"
                params={{ serverId: server.id }}
                className="min-w-0 font-medium break-words underline underline-offset-3"
              >
                {server.name}
              </Link>
              <span translate="no" className="font-mono text-xs break-all text-muted-foreground">
                {server.id}
              </span>
            </li>
          ))}
        </ul>
        {more && (
          <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
            <Trans>Load more servers</Trans>
          </LoadMoreButton>
        )}
        <Link
          to="/admin/servers"
          search={{ owner: target.id }}
          className="self-start text-sm underline underline-offset-3"
        >
          <Trans>Open these servers in the server list</Trans>
        </Link>
        {canTransfer && (
          <div className="flex min-w-0 flex-col gap-3 border-t pt-4">
            <OwnerPicker
              inputId={`${id}-heir`}
              legend={t`Transfer every server of ${name}`}
              status={
                heir !== undefined ? (
                  <Trans>New owner: {heir.label}</Trans>
                ) : (
                  <Trans>Choose the user who gets the servers.</Trans>
                )
              }
              currentOwnerId={target.id}
              chosen={heir}
              onChoose={(picked) => {
                setHeir(picked);
                setMissingHeir(false);
              }}
            />
            {missingHeir && (
              <p role="alert" className="text-sm text-destructive">
                {t`Choose the user who gets the servers first.`}
              </p>
            )}
            <Button
              size="wrap"
              className="self-start"
              onClick={() => {
                if (heir === undefined) {
                  setMissingHeir(true);
                  document.getElementById(`${id}-heir`)?.focus();
                  return;
                }
                setConfirming(true);
              }}
            >
              {heir === undefined
                ? more
                  ? t`Transfer every server`
                  : count === 1
                    ? t`Transfer 1 server`
                    : t`Transfer ${count} servers`
                : more
                  ? t`Transfer every server to ${heirLabel}`
                  : count === 1
                    ? t`Transfer 1 server to ${heirLabel}`
                    : t`Transfer ${count} servers to ${heirLabel}`}
            </Button>
          </div>
        )}
      </>
    );
  }

  return (
    <SectionCard
      title={t`Owned servers`}
      description={
        <Trans>
          A user who still owns servers cannot be deleted. Transfer or delete them first.
        </Trans>
      }
    >
      <h3 ref={headingRef} tabIndex={-1} className="sr-only">
        {t`Owned servers of ${name}`}
      </h3>
      {body}
      {results !== undefined && (
        <div className="flex min-w-0 flex-col gap-2" aria-live="polite">
          <p className="text-sm font-medium">
            <Plural
              value={results.filter((result) => result.error === undefined).length}
              one="# server was transferred."
              other="# servers were transferred."
            />
          </p>
          <ul aria-label={t`Transfer results`} className="flex min-w-0 flex-col gap-1">
            {results.map((result) => (
              <li key={result.server.id} className="text-sm break-words">
                <span className="font-medium">{result.server.name}</span>
                {": "}
                {result.error === undefined ? t`Transferred.` : t`Not transferred: ${result.error}`}
              </li>
            ))}
          </ul>
        </div>
      )}
      <SudoConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t`Transfer every server of ${name} to ${heirLabel}?`}
        description={t`Each server gets the new owner. The change ends every open session of the server; subusers keep their access, and a membership of the new owner on a server is removed.`}
        confirmLabel={t`Transfer servers`}
        pendingLabel={t`Transferring…`}
        destructive={false}
        finalFocus={headingRef}
        onConfirm={transfer}
      />
    </SectionCard>
  );
}
