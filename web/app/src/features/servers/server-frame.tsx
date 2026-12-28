// The frame of every client server page (overview, network, subusers, startup,
// settings): one query, one PageHeader for every state (so the focused <h1>
// survives loading), the section tabs, the suspended banner (P-UI-03), the
// restore banner (SPEC-0006 D32) and the
// badges of the server header. TASK-0434: the incident callout of a node that
// does not respond sits between the header and the tabs, on every tab.
import type { ServerStatusState } from "@halvo/ws-types";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeftIcon } from "lucide-react";
import { Fragment, type ReactNode, useCallback, useEffect, useState } from "react";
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
import { ServerThumb } from "@/components/ui/server-thumb";
import { Skeleton } from "@/components/ui/skeleton";
import { RestoreBanner } from "@/features/backups/backup-ui";
import { serverIconSrc } from "@/features/icons/icon-api";
import { NodeTroubleshootingSteps } from "@/features/nodes/node-card";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { RestartRequiredBadge } from "@/features/resources/resource-ui";
import { InstallStateBadge } from "@/features/servers/install-state-badge";
import {
  LiveStateContext,
  type ReportLiveState,
  withLiveState,
} from "@/features/servers/live-state";
import { NodeMaintenanceBanner } from "@/features/servers/node-maintenance-banner";
import { PowerControls } from "@/features/servers/power-controls";
import { PowerFailure } from "@/features/servers/power-failure";
import { RuntimeNotices } from "@/features/servers/runtime-notices";
import { ServerAddress } from "@/features/servers/server-address";
import { formatUptime, runningSince } from "@/features/servers/server-overview-model";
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
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function ServerFrame({
  serverId,
  action,
  overview,
  children,
}: {
  serverId: string;
  /** The overview, the one page that says when the viewer may not use power actions. */
  overview?: boolean;
  /** Header action, at the end of the breadcrumb row. */
  action?: (server: Server) => ReactNode;
  children: (server: Server) => ReactNode;
}) {
  const { t } = useLingui();
  const query = useFrameServer(serverId);
  // What the open console reports; another server starts without one.
  const [live, setLive] = useState<{ serverId: string; state: ServerStatusState } | undefined>();
  const reportLive = useCallback<ReportLiveState>(
    (state) => setLive(state === undefined ? undefined : { serverId, state }),
    [serverId],
  );
  const liveState = live?.serverId === serverId ? live.state : undefined;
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
        <div aria-hidden="true" className="grid grid-cols-2 gap-3 md:grid-cols-4">
          {[0, 1, 2, 3].map((tile) => (
            <Skeleton key={tile} className="h-20 rounded-xl" />
          ))}
          <Skeleton className="col-span-full h-96 rounded-xl" />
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
        <PowerFailure server={query.data} />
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
      <ServerHeader
        title={title}
        server={query.data}
        liveState={liveState}
        pending={query.isPending}
        action={action}
        overview={overview}
      />
      {/* Review B1: keyed by server and node, so an earlier server's recovery
          never shows on the next one. */}
      {query.data !== undefined && (
        <ServerIncident key={`${query.data.id}:${query.data.node_id}`} server={query.data} />
      )}
      {!notFound && <ServerTabs serverId={serverId} server={query.data} />}
      <LiveStateContext value={reportLive}>{body}</LiveStateContext>
    </>
  );
}

/**
 * The server does not exist or is not this viewer's (404 covers both, D21), and
 * no admin read stands in for it: its page has no tabs, on any address.
 */
export function useServerMissing(query: { data: unknown; error: unknown }): boolean {
  const user = useCurrentUser();
  return (
    // A server that is gone only now leaves an open file on the page.
    query.data === undefined &&
    isApiError(query.error, "not_found") &&
    // A root admin reads every server through the client API: a 404 is final.
    (user?.root_admin === true || !canPerform(user, "admin.servers.read"))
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

/** From this length a name is set one step smaller on phones. */
const LONG_NAME = 20;

/** One step after the server's name in the breadcrumb (files: "Files", the file name). */
export interface ServerCrumb {
  label: string;
  /** A link for a step that is not the current page. */
  link?: ReactNode;
}

/**
 * The header of every server page, the frame's tabs and the files tab and
 * editor alike. Alpenglow: the server's picture, its name as the page's one
 * `<h1>` (or the page's own title after a trail), the process state with the
 * uptime, what else needs attention (setup not finished, suspended,
 * transferring, a restart pending) and the copyable address; on the right the
 * power actions the viewer may use and a menu for the rarer ones.
 */
export function ServerHeader({
  title,
  server,
  liveState,
  serverName: serverNameProp,
  trail: trailProp,
  pending,
  action,
  overview,
}: {
  title: string;
  server: Server | undefined;
  /** The process state the open console reports, earlier than `server`. */
  liveState?: ServerStatusState | undefined;
  /** The server is still loading: its picture's place is held. */
  pending?: boolean | undefined;
  /** The name in the breadcrumb; the title by default. */
  serverName?: string;
  /** Steps after the server's name; the last one is the current page. */
  trail?: readonly ServerCrumb[];
  action?: ((server: Server) => ReactNode) | undefined;
  overview?: boolean | undefined;
}) {
  const serverName = serverNameProp ?? server?.name ?? title;
  const trail = trailProp ?? [];
  const { t } = useLingui();
  const shown = server !== undefined ? withLiveState(server, liveState) : undefined;
  const startedAt = shown !== undefined ? runningSince(shown) : undefined;
  const heading = (label: string) => (
    <h1
      tabIndex={-1}
      title={label}
      className={cn(
        "min-w-0 font-bold tracking-tight [overflow-wrap:anywhere] md:text-[1.875rem]/tight",
        // A long name on a phone takes two lines instead of four.
        label.length > LONG_NAME ? "text-[1.25rem]/6.5" : "text-[1.5rem]/tight",
        headingFocusClass,
      )}
    >
      {label}
    </h1>
  );
  // The state is the server's: beside its name, which a trail moves above the title.
  const badges = server !== undefined && shown !== undefined && (
    <span className="flex flex-wrap items-center gap-x-2 gap-y-1.5" data-header-badges="">
      <ServerStateBadge server={shown} />
      {startedAt !== undefined && <Uptime key={startedAt} since={startedAt} />}
      {server.install_state !== undefined && server.install_state !== "succeeded" && (
        <InstallStateBadge state={server.install_state} />
      )}
      <SuspendedBadge suspended={server.suspended} />
      <TransferringBadge transferring={server.transferring} />
      <ConfigPendingBadge server={server} />
      <RestartRequiredBadge server={server} />
    </span>
  );
  return (
    <div className="mb-2 min-w-0 sm:mb-3">
      <title>{`${title} · ${BRAND_NAME}`}</title>
      <section
        aria-label={t`State and controls`}
        className="group/header relative flex min-w-0 flex-wrap items-start justify-between gap-x-5 gap-y-3 lg:flex-nowrap"
        data-state-panel=""
      >
        {/* Below lg the menu may stand beside the name (`PowerControls`): keep its place free. */}
        <div className="min-w-0 flex-1 basis-full max-lg:group-has-data-menu-aside/header:pe-12 lg:basis-auto">
          <div className="flex min-w-0 items-start gap-2.5 sm:gap-3">
            {/* From xl on the way back sits in the page gutter, so the tile starts
                on the same edge as the tabs and the tiles below. */}
            <nav
              aria-label={t`Breadcrumb`}
              className="mt-2 -ms-1 shrink-0 max-sm:-me-1.5 sm:mt-3 pointer-coarse:-ms-3.5 pointer-coarse:max-sm:mt-0.5 xl:absolute xl:mt-0 xl:top-3 xl:-start-7 xl:ms-0"
            >
              <Link
                to="/servers"
                aria-label={t`Back to servers`}
                title={t`Back to servers`}
                className="inline-flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:size-11"
              >
                <ArrowLeftIcon aria-hidden="true" className="size-4" />
              </Link>
            </nav>
            {server !== undefined ? (
              <ServerThumb
                serverId={server.id}
                src={serverIconSrc(server)}
                size="lg"
                className="mt-1 max-sm:size-10 sm:mt-1.5"
              />
            ) : (
              pending === true && (
                <Skeleton
                  aria-hidden="true"
                  className="mt-1 size-12 rounded-lg max-sm:size-10 sm:mt-1.5"
                />
              )
            )}
            <div className="min-w-0">
              {trail.length > 0 && (
                <nav aria-label={t`Server path`} className="text-sm text-muted-foreground">
                  <ol className="flex flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:anywhere]">
                    <li className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
                      {server !== undefined ? (
                        <Link to="/servers/$serverId" params={{ serverId: server.id }}>
                          {serverName}
                        </Link>
                      ) : (
                        serverName
                      )}
                      {badges}
                    </li>
                    {trail.slice(0, -1).map((crumb) => (
                      <Fragment key={crumb.label}>
                        <li aria-hidden="true">/</li>
                        <li>{crumb.link ?? crumb.label}</li>
                      </Fragment>
                    ))}
                  </ol>
                </nav>
              )}
              <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
                {heading(trail.at(-1)?.label ?? title)}
                {trail.length === 0 && badges}
              </div>
              {server !== undefined && (
                <div className="mt-0.5 min-w-0" data-fact="game-address">
                  {/* On touch the copy target stays 44 px high but no longer
                      pushes the lines around it apart. */}
                  <ServerAddress
                    allocation={server.primary_allocation}
                    className="text-sm max-sm:text-[13px] pointer-coarse:[&>button]:-my-2.5 pointer-coarse:[&>button]:pb-0"
                  />
                </div>
              )}
            </div>
          </div>
        </div>
        {server !== undefined && (
          <div className="flex min-w-0 flex-wrap items-start gap-2 sm:max-lg:w-full lg:shrink-0 lg:justify-end">
            <h2 className="sr-only">
              <Trans>State and controls</Trans>
            </h2>
            <PowerControls key={server.id} server={server} overview={overview} />
            {action?.(server)}
          </div>
        )}
      </section>
    </div>
  );
}

function Uptime({ since }: { since: string }) {
  const { t, i18n } = useLingui();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);
  const span = formatUptime(since, now, i18n.locale);
  if (span === undefined) return null;
  const fresh = now - Date.parse(since) < 60_000;
  return (
    <time
      className="text-[13px] whitespace-nowrap text-muted-foreground max-md:sr-only"
      data-fact="uptime"
      dateTime={since}
      title={formatDateTime(since, i18n.locale)}
    >
      {fresh ? t`since just now` : t`for ${span}`}
    </time>
  );
}
