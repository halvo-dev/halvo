// The frame of every client server page (overview, network, subusers, startup,
// settings): one query, one PageHeader for every state (so the focused <h1>
// survives loading), the section tabs, the suspended banner (P-UI-03), the
// restore banner (SPEC-0006 D32) and the
// badges of the server header. TASK-0434: the incident callout of a node that
// does not respond sits between the header and the tabs, on every tab.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Fragment, type ReactNode, useState } from "react";
import {
  INCIDENT_POLL_MS,
  IncidentCallout,
  type IncidentNode,
  RecoveryLine,
  storedRecoveries,
  useConfirmedSilence,
  useMinuteNow,
  useRecoveries,
} from "@/components/incident-callout";
import { LoadError } from "@/components/load-error";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { RestoreBanner } from "@/features/backups/backup-ui";
import { NodeTroubleshootingSteps } from "@/features/nodes/node-card";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { RestartRequiredBadge } from "@/features/resources/resource-ui";
import { InstallStateBadge } from "@/features/servers/install-state-badge";
import { NodeMaintenanceBanner } from "@/features/servers/node-maintenance-banner";
import { RuntimeNotices } from "@/features/servers/runtime-notices";
import {
  serverKeys,
  serverPollInterval,
  serverQueryOptions,
} from "@/features/servers/server-queries";
import { ServerStateBadge } from "@/features/servers/server-state-badge";
import { ServerTabs } from "@/features/servers/server-tabs";
import { ConfigPendingBadge, SuspendedBadge, SuspendedBanner } from "@/features/servers/server-ui";
import { TransferringBanner } from "@/features/transfers/transfer-banner";
import { TransferringBadge } from "@/features/transfers/transfer-ui";
import { api, isApiError, type Server, unwrap } from "@/lib/api";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function ServerFrame({
  serverId,
  action,
  factsInPage: factsInPageProp,
  children,
}: {
  serverId: string;
  /** Header action, at the end of the breadcrumb row. */
  action?: (server: Server) => ReactNode;
  /** TASK-0292: the overview shows the state in its rail (with uptime), so the header leaves it out. */
  factsInPage?: boolean;
  children: (server: Server) => ReactNode;
}) {
  const factsInPage = factsInPageProp ?? false;
  const { t } = useLingui();
  const query = useFrameServer(serverId);
  // 404 covers both "does not exist" and "not yours" (P-PERM-04, D21).
  const notFound = query.isError && isApiError(query.error, "not_found");
  const title = query.data?.name ?? (notFound ? t`Server not found` : t`Server`);

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the server…`}
        </p>
        {/* The overview's console and rail (TASK-0292), so the page does not jump. */}
        <div
          aria-hidden="true"
          className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(19rem,22rem)] xl:grid-rows-[auto_auto_1fr] xl:gap-y-4"
        >
          <Skeleton className="h-40 rounded-xl xl:col-start-2 xl:row-start-1" />
          <Skeleton className="h-96 rounded-xl xl:col-start-1 xl:row-span-3 xl:row-start-1 xl:h-[60svh]" />
          <Skeleton className="h-52 rounded-xl xl:col-start-2 xl:row-start-2" />
          <Skeleton className="h-32 rounded-xl xl:col-start-2 xl:row-start-3" />
        </div>
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        title={
          notFound ? (
            <Trans>This server does not exist or you cannot access it.</Trans>
          ) : (
            <Trans>The server could not be loaded</Trans>
          )
        }
        {...(notFound ? {} : { onRetry: () => query.refetch() })}
        actions={
          <Link to="/servers" className={buttonVariants({ variant: "outline" })}>
            <Trans>Back to servers</Trans>
          </Link>
        }
      />
    );
  } else {
    body = (
      <>
        <SuspendedBanner server={query.data} />
        <RestoreBanner server={query.data} />
        <TransferringBanner server={query.data} />
        <RuntimeNotices server={query.data} />
        <NodeMaintenanceBanner server={query.data} />
        {children(query.data)}
      </>
    );
  }

  return (
    <>
      <ServerHeader title={title} server={query.data} action={action} factsInPage={factsInPage} />
      {/* Review B1: keyed by server and node, so an earlier server's recovery
          never shows on the next one. */}
      {query.data !== undefined && (
        <ServerIncident key={`${query.data.id}:${query.data.node_id}`} server={query.data} />
      )}
      {!notFound && <ServerTabs serverId={serverId} server={query.data} />}
      {body}
    </>
  );
}

/**
 * TASK-0435: the server of the one server page. An admin whose role holds
 * admin.servers.read on the server's node but no server.* key (a delegated
 * node admin, SPEC-0010 D27) cannot read the server through the client API
 * (404); the page then reads it through the admin API they already use. Only
 * the server itself is kept (never the variables, S-13), with no server.*
 * permissions, so the page offers just the admin sections; nothing is widened.
 *
 * The same holds for every admin, root included, on a server in a deletion
 * state: the client API hides it at once (SPEC-0005 D32), while the admin
 * sections show how the deletion goes and offer to retry or force it.
 */
function useFrameServer(serverId: string) {
  const user = useCurrentUser();
  const client = useQuery(serverQueryOptions(serverId));
  const missing =
    client.isError &&
    isApiError(client.error, "not_found") &&
    canPerform(user, "admin.servers.read");
  // Once the client API said "not found", stay on the admin read for this
  // server: a refetch of the client query (another observer mounting) must
  // not switch the page back and forth.
  const [viaAdmin, setViaAdmin] = useState<string | undefined>(undefined);
  if (missing && viaAdmin !== serverId) setViaAdmin(serverId);
  const fallback = missing || viaAdmin === serverId;
  const admin = useQuery({
    queryKey: [...serverKeys.detail(serverId), "admin-copy"] as const,
    queryFn: async (): Promise<Server> => {
      const { server } = await unwrap(
        api.GET("/api/application/servers/{server_id}", {
          params: { path: { server_id: serverId } },
        }),
      );
      return { ...server, access: "admin", effective_permissions: [] };
    },
    enabled: fallback,
    retry: false,
    // The same refresh as the client read (state changes, resource reports).
    refetchInterval: (query) =>
      query.state.data !== undefined ? serverPollInterval(query.state.data, Date.now()) : false,
  });
  return fallback ? admin : client;
}

/**
 * TASK-0434 AC-01/02: the node of this server does not respond. One callout
 * above the tabs (it stays short, so the console keeps its place at
 * 1280×800); "Open node" and the troubleshooting steps only for whoever may
 * read the node, otherwise the hint to tell the operator. While the node is
 * silent the server is reread every 10 s; for node readers its return shows
 * as one line with the outage's length, from the stored window (TASK-0455). A node in maintenance is not an incident: its
 * own notice below says why actions are paused.
 */
function ServerIncident({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canReadNode = canPerform(user, "admin.nodes.read", server);
  const silent = !server.node_online && server.node_maintenance !== true;
  // A second observer of the frame's query: it adds the poll only while silent.
  // Not for the admin copy of a server the client API does not show (TASK-0435).
  const adminCopy = server.access === "admin" && (server.effective_permissions ?? []).length === 0;
  useQuery({
    ...serverQueryOptions(server.id),
    enabled: !adminCopy,
    refetchInterval: silent ? INCIDENT_POLL_MS : false,
  });
  // TASK-0455: node readers also read the node while it answers, for its
  // stored outage window (D36), the only source of a recovery line (review
  // B1); reread while the node or this read of it is silent, so the finished
  // window arrives with the return.
  const node = useQuery({
    ...nodeQueryOptions(server.node_id),
    enabled: canReadNode,
    refetchInterval: (query) =>
      silent || query.state.data?.status === "offline" ? INCIDENT_POLL_MS : false,
  });
  const name = canReadNode ? node.data?.name : undefined;
  // A node reader's open stored window confirms the outage at once (D36).
  const open =
    canReadNode &&
    node.data?.status === "offline" &&
    node.data.last_outage_started_at != null &&
    node.data.last_outage_ended_at == null;
  const down: IncidentNode[] = silent
    ? [{ id: server.node_id, name, since: server.node_last_seen_at, panelConfirmed: open }]
    : [];
  const confirmed = useConfirmedSilence(down);
  const now = useMinuteNow();
  const stored =
    server.node_online && node.data !== undefined
      ? storedRecoveries(
          [
            {
              id: node.data.id,
              name: node.data.name,
              startedAt: node.data.last_outage_started_at,
              endedAt: node.data.last_outage_ended_at,
            },
          ],
          now,
        )
      : [];
  const { recoveries, dismiss } = useRecoveries(down, stored);
  // An open incident always wins.
  if (down.length === 0 && recoveries.length > 0) {
    return <RecoveryLine className="mb-3" recoveries={recoveries} onDismiss={dismiss} />;
  }
  return (
    <IncidentCallout
      className="mb-3"
      scope="server"
      nodes={down}
      confirmed={confirmed}
      openNode={
        canReadNode ? (
          <Link
            to="/admin/nodes/$nodeId"
            params={{ nodeId: server.node_id }}
            className={buttonVariants({ variant: "outline", size: "sm" })}
            aria-label={name !== undefined ? t`Open node ${name}` : undefined}
          >
            <Trans>Open node</Trans>
          </Link>
        ) : undefined
      }
      steps={canReadNode ? <NodeTroubleshootingSteps /> : undefined}
    />
  );
}

/** One step after the server's name in the breadcrumb (files: "Files", the file name). */
export interface ServerCrumb {
  label: string;
  /** A link for a step that is not the current page. */
  link?: ReactNode;
}

/**
 * TASK-0292/0298 (P-02): the header of every server page, the frame's tabs and
 * the files tab and editor alike. TASK-0322 (Jonas, 2026-12-01): no header
 * block under the breadcrumb any more; the breadcrumb is the header and its
 * current item (the server's name, or the page's own title) is the page's one
 * `<h1>`, styled like the breadcrumb. Badges follow it only for what needs
 * attention (setup not finished, suspended, transferring, a restart pending)
 * and, outside the overview (whose rail shows it), the state. The address,
 * image and access level are on the overview's rail and in Settings.
 */
export function ServerHeader({
  title,
  server,
  serverName: serverNameProp,
  trail: trailProp,
  action,
  factsInPage: factsInPageProp,
}: {
  title: string;
  server: Server | undefined;
  /** The name in the breadcrumb; the title by default. */
  serverName?: string;
  /** Steps after the server's name; the last one is the current page. */
  trail?: readonly ServerCrumb[];
  action?: ((server: Server) => ReactNode) | undefined;
  /** The overview shows the state in its rail, so the header leaves it out there. */
  factsInPage?: boolean;
}) {
  const serverName = serverNameProp ?? server?.name ?? title;
  const trail = trailProp ?? [];
  const factsInPage = factsInPageProp ?? false;
  const { t } = useLingui();
  const heading = (label: string) => (
    <h1
      tabIndex={-1}
      title={label}
      className={cn(
        "min-w-0 text-sm font-medium break-words text-foreground sm:truncate",
        headingFocusClass,
      )}
    >
      {label}
    </h1>
  );
  return (
    <div className="mb-3 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
      <title>{`${title} · ${BRAND_NAME}`}</title>
      {/* Mockup C: a quiet trail back to the list; the last step is the page. */}
      <nav aria-label={t`Breadcrumb`} className="min-w-0 text-sm text-muted-foreground">
        <ol className="flex min-w-0 flex-wrap items-center gap-x-1.5">
          <li>
            <Link
              to="/servers"
              className="rounded-sm hover:text-foreground hover:underline hover:underline-offset-4"
            >
              <Trans>Servers</Trans>
            </Link>
          </li>
          <li aria-hidden="true" className="text-faint-foreground">
            /
          </li>
          {trail.length === 0 ? (
            <li aria-current="page" className="min-w-0">
              {heading(title)}
            </li>
          ) : (
            <>
              <li className="min-w-0 break-words">
                {server !== undefined ? (
                  <Link
                    to="/servers/$serverId"
                    params={{ serverId: server.id }}
                    className="rounded-sm hover:text-foreground hover:underline hover:underline-offset-4"
                  >
                    {serverName}
                  </Link>
                ) : (
                  serverName
                )}
              </li>
              {trail.map((crumb, index) => (
                <Fragment key={crumb.label}>
                  <li aria-hidden="true" className="text-faint-foreground">
                    /
                  </li>
                  {index === trail.length - 1 ? (
                    <li aria-current="page" className="min-w-0">
                      {heading(crumb.label)}
                    </li>
                  ) : (
                    <li className="min-w-0 break-words">{crumb.link ?? crumb.label}</li>
                  )}
                </Fragment>
              ))}
            </>
          )}
        </ol>
      </nav>
      {server !== undefined && (
        <span className="flex flex-wrap items-center gap-1.5 empty:hidden" data-header-badges="">
          {!factsInPage && <ServerStateBadge server={server} />}
          {/* Absent on an M1 panel; such servers are treated as installed.
              "Installed" is the normal case and says nothing new here. */}
          {server.install_state !== undefined && server.install_state !== "succeeded" && (
            <InstallStateBadge state={server.install_state} />
          )}
          <SuspendedBadge suspended={server.suspended} />
          <TransferringBadge transferring={server.transferring} />
          <ConfigPendingBadge server={server} />
          <RestartRequiredBadge server={server} />
        </span>
      )}
      {server !== undefined && action !== undefined && (
        <div className="ms-auto shrink-0">{action(server)}</div>
      )}
    </div>
  );
}
