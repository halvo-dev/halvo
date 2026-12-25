// `/admin` (SPEC-0010 AC-06, D14, D31; P-BASE-08): the dashboard. It renders
// exactly the widgets the panel returns: an absent widget is not allowed for
// the caller and is never shown as zero. A caller without any admin grant
// gets 403 there and sees the summary of their own servers instead (the
// client dashboard). The update check is M6's; only the version is shown.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { ExternalLinkIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { QueryFrame } from "@/features/account/account-ui";
import {
  SinceLastVisitError,
  SinceLastVisitLine,
  useAdminLanding,
  useSinceLastVisit,
} from "@/features/account/since-last-visit";
import { isForbidden, useNumber } from "@/features/admin/admin-ui";
import { DashboardActivity } from "@/features/admin-dashboard/dashboard-activity";
import { DashboardBanner, dashboardAllClear } from "@/features/admin-dashboard/dashboard-banner";
import {
  DashboardNodesTable,
  ResourceUsage,
  useDashboardNodes,
} from "@/features/admin-dashboard/dashboard-network";
import { DashboardNotices, hasNotices } from "@/features/admin-dashboard/dashboard-notices";
import { DashboardPanel, WidgetLink } from "@/features/admin-dashboard/dashboard-panel";
import { DashboardServers } from "@/features/admin-dashboard/dashboard-servers";
import { StatusPill } from "@/features/admin-health/health-page";
import { useAllNodes } from "@/features/nodes/node-queries";
import { api, type Schemas, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

type AdminDashboard = Schemas["AdminDashboard"];
type ServerCounts = Schemas["ServerStateCounts"];

const dashboardKeys = {
  admin: ["admin", "dashboard"] as const,
  client: ["client", "dashboard"] as const,
};

const HELP_LABELS: Record<string, MessageDescriptor> = {
  "dashboard.help.documentation": msg`Documentation`,
  "dashboard.help.installation": msg`Installation guide`,
  "dashboard.help.community": msg`Community`,
  "dashboard.help.issues": msg`Report a problem`,
  "dashboard.help.security": msg`Report a security issue`,
};

/** The SPA's help-link labels; an unknown key shows the link's host. */
export function helpLabel(i18n: I18n, link: Schemas["DashboardHelpLink"]): string {
  const descriptor = Object.hasOwn(HELP_LABELS, link.label_key)
    ? HELP_LABELS[link.label_key]
    : undefined;
  if (descriptor !== undefined) return i18n._(descriptor);
  try {
    return new URL(link.url).host;
  } catch {
    return link.url;
  }
}

/** The help links the SPA shows: only http(s) URLs (T-B07: no javascript: or data: links). */
function safeHref(url: string): string | undefined {
  try {
    const parsed = new URL(url);
    return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.href : undefined;
  } catch {
    return undefined;
  }
}

export function DashboardPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const admin = useQuery({
    queryKey: dashboardKeys.admin,
    queryFn: () => unwrap(api.GET("/api/application/dashboard")),
    retry: false,
  });
  const forbidden = admin.isError && isForbidden(admin.error);
  // TASK-0455 (D37): the since-last-visit line, on the landing page of
  // admins; finished node outages come from the node list (D36).
  const visit = useSinceLastVisit(useAdminLanding() === true);
  const nodes = useAllNodes();
  const now = useMinuteNow();
  const data = admin.isSuccess ? admin.data : undefined;
  const allClear =
    !nodes.loading &&
    !nodes.failed &&
    nodes.nodes.length === data?.nodes?.total &&
    nodes.nodes.every((node) => node.status === "online" && node.maintenance_mode !== true) &&
    dashboardAllClear(data);
  return (
    <div className="mx-auto flex w-full max-w-[100rem] min-w-0 flex-col gap-5 max-[780px]:gap-4">
      <DashboardBanner
        data={data}
        loading={admin.isPending}
        canCreate={canPerform(user, "admin.servers.create")}
        showAllClear={allClear}
      />
      {(visit.status === "loading" || visit.status === "ready") && (
        <p className="-mt-2 min-w-0 px-1 text-[13px] break-words text-muted-foreground empty:hidden">
          <SinceLastVisitLine
            visit={visit}
            now={now}
            outages={
              nodes.allowed
                ? nodes.nodes.map((node) => ({
                    nodeId: node.id,
                    name: node.name,
                    startedAt: node.last_outage_started_at,
                    endedAt: node.last_outage_ended_at,
                  }))
                : []
            }
          />
        </p>
      )}
      {forbidden ? (
        <DashboardContent data={undefined} now={now} />
      ) : (
        <QueryFrame
          query={admin}
          loadingLabel={t`Loading the dashboard…`}
          errorTitle={t`The dashboard could not be loaded`}
        >
          {(dashboard) => (
            <DashboardContent
              data={dashboard}
              now={now}
              visitError={
                visit.status === "error" ? <SinceLastVisitError visit={visit} /> : undefined
              }
            />
          )}
        </QueryFrame>
      )}
    </div>
  );
}

/** The map state of each server-count row (DESIGN.md "Status"). */
const COUNT_STATE: Record<string, MapState> = {
  running: "running",
  transitioning: "starting",
  installing: "installing",
  suspended: "error",
  offline: "offline",
  unknown: "offline",
};

/**
 * The server states as one compact strip (mockup C "Netzwerk"): per state a
 * map symbol with its label and the number beside it, two rows at most. A
 * zero is quiet, so the states that need attention stand out (rule 8: muted
 * text instead of more emphasis). The total stands beside the panel's title.
 */
function ServerCountFacts({ counts }: { counts: ServerCounts }) {
  const { t } = useLingui();
  const n = useNumber();
  const rows = [
    { key: "running", label: t`Running`, value: counts.running },
    {
      key: "transitioning",
      label: t`Starting or stopping`,
      value: counts.starting + counts.stopping,
    },
    { key: "installing", label: t`Installing`, value: counts.installing },
    { key: "suspended", label: t`Suspended`, value: counts.suspended },
    { key: "offline", label: t`Offline`, value: counts.offline },
    { key: "unknown", label: t`State unknown`, value: counts.unknown },
  ];
  return (
    <dl
      aria-label={t`Servers`}
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(9.5rem,1fr))] gap-x-4 gap-y-1.5"
    >
      {rows.map((row) => {
        const state = COUNT_STATE[row.key] ?? "offline";
        return (
          <div
            key={row.key}
            data-count={row.key}
            className="flex min-w-0 items-baseline gap-2 py-0.5"
          >
            <dt className="min-w-0">
              <StateLabel
                state={state}
                pulse={false}
                className={cn(row.value === 0 && "text-muted-foreground")}
              >
                {row.label}
              </StateLabel>
            </dt>
            <dd
              className={cn(
                "shrink-0 text-base font-[650] tabular-nums",
                row.value === 0 && "font-normal text-faint-foreground",
              )}
            >
              {n(row.value)}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}

function useClientDashboard(enabled: boolean) {
  return useQuery({
    queryKey: dashboardKeys.client,
    queryFn: () => unwrap(api.GET("/api/client/dashboard")),
    enabled,
    retry: false,
  });
}

/** The states of the caller's own and shared servers, for callers without the admin counts. */
function ClientStates({ client }: { client: ReturnType<typeof useClientDashboard> }) {
  const { t } = useLingui();
  // The empty list above already says it.
  if (client.data?.servers.total === 0) return null;
  return (
    <DashboardPanel title={t`Server states`}>
      <QueryFrame
        query={client}
        loadingLabel={t`Loading your servers…`}
        errorTitle={t`Your servers could not be loaded`}
      >
        {(data) => <ServerCountFacts counts={data.servers} />}
      </QueryFrame>
    </DashboardPanel>
  );
}

function ServerStates({ counts, className }: { counts: ServerCounts; className?: string }) {
  const { t } = useLingui();
  const n = useNumber();
  return (
    <DashboardPanel title={t`Server states`} count={n(counts.total)} className={className}>
      <div data-widget="servers">
        <ServerCountFacts counts={counts} />
      </div>
    </DashboardPanel>
  );
}

function DashboardContent({
  data,
  now,
  visitError,
}: {
  data: AdminDashboard | undefined;
  now: number;
  visitError?: ReactNode;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const audit = data !== undefined && canPerform(user, "admin.audit.read");
  // The panel returns the counts exactly to callers with admin.servers.read.
  const adminServers = data?.servers !== undefined;
  const client = useClientDashboard(!adminServers);
  const list = useAllNodes(data?.nodes !== undefined);
  const [selectedNode, selectNode] = useState("");
  const nodes = useDashboardNodes(
    { ...list, allowed: list.allowed && data?.nodes !== undefined },
    selectedNode,
    now,
  );
  // Without a curve the usage panel is short: beside the activity the server
  // states take the rest of the column instead of leaving it empty.
  const short = !nodes.hasHistory && !(nodes.list.allowed && nodes.loading);
  const states = audit && short ? data.servers : undefined;
  return (
    <>
      {data !== undefined && <DashboardNotices data={data} />}
      {visitError}
      {/* In the document the servers follow the usage, as on a phone; wide
          screens place the activity beside the usage. */}
      <div
        className={cn(
          "card-row grid min-w-0 grid-cols-1 gap-5 max-[780px]:gap-4",
          audit &&
            "min-[781px]:grid-cols-[minmax(0,1.55fr)_minmax(300px,1fr)] min-[781px]:[reading-flow:grid-rows] min-[1251px]:grid-cols-[minmax(0,1.8fr)_minmax(330px,1fr)]",
          states !== undefined && "min-[781px]:grid-rows-[auto_1fr_auto]",
        )}
      >
        {data !== undefined && <ResourceUsage nodes={nodes} onSelect={selectNode} />}
        <DashboardServers
          application={adminServers}
          total={adminServers ? data.servers?.total : client.data?.servers.total}
          now={now}
          className={cn(
            audit && "min-[781px]:col-span-full",
            audit && (states === undefined ? "min-[781px]:row-start-2" : "min-[781px]:row-start-3"),
          )}
        />
        {audit && (
          <DashboardActivity
            now={now}
            className={cn(
              "min-[781px]:col-start-2 min-[781px]:row-start-1",
              states !== undefined && "min-[781px]:row-span-2",
            )}
          />
        )}
        {states !== undefined && (
          <ServerStates
            counts={states}
            className="min-[781px]:col-start-1 min-[781px]:row-start-2"
          />
        )}
      </div>
      {!adminServers && <ClientStates client={client} />}
      {data !== undefined && (
        <>
          <DashboardFacts data={data} withStates={states === undefined} />
          <DashboardNodesTable nodes={nodes} />
          {data.nodes === undefined &&
            data.servers === undefined &&
            data.users === undefined &&
            data.health === undefined &&
            !audit &&
            !hasNotices(data) && (
              <p className="text-sm break-words text-muted-foreground" data-empty="widgets">
                {t`Your admin permissions include no dashboard widget.`}
              </p>
            )}
          <AboutFooter version={data.panel_version} links={data.help_links} />
        </>
      )}
    </>
  );
}

/** The quiet panels below the servers: health, users and the server states. */
function DashboardFacts({ data, withStates }: { data: AdminDashboard; withStates: boolean }) {
  const { t } = useLingui();
  const n = useNumber();
  const states = withStates ? data.servers : undefined;
  if (data.health === undefined && data.users === undefined && states === undefined) return null;
  return (
    <div className="card-row grid min-w-0 grid-cols-1 gap-5 max-[780px]:gap-4 min-[581px]:grid-cols-2 min-[1081px]:grid-flow-col min-[1081px]:auto-cols-fr min-[1081px]:grid-cols-none">
      {data.health !== undefined && (
        <DashboardPanel
          title={t`Health`}
          action={
            <WidgetLink to="/admin/health">
              <Trans>Details</Trans>
            </WidgetLink>
          }
        >
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-widget="health">
            <StatusPill status={data.health.status} />
            <span className="text-sm break-words text-muted-foreground">
              {data.health.failed_count === 1
                ? t`1 check failed`
                : t`${n(data.health.failed_count)} checks failed`}
            </span>
          </div>
          {data.health.stale && (
            <p className="text-sm break-words">
              <Trans>The results are older than 15 minutes.</Trans>
            </p>
          )}
        </DashboardPanel>
      )}
      {data.users !== undefined && (
        <DashboardPanel
          title={t`Users`}
          action={
            <WidgetLink to="/admin/users">
              <Trans>All users</Trans>
            </WidgetLink>
          }
        >
          <dl className="flex flex-wrap gap-x-10 gap-y-3" data-widget="users">
            <div className="flex flex-col gap-1">
              <dt className="text-sm text-muted-foreground">{t`Total`}</dt>
              <dd className="text-[1.375rem] leading-7 font-[650] tabular-nums">
                {n(data.users.total)}
              </dd>
            </div>
            <div className="flex flex-col gap-1" data-count="suspended-users">
              <dt className="min-w-0">
                <StateLabel
                  state={data.users.suspended > 0 ? "error" : "offline"}
                  className={cn(data.users.suspended === 0 && "text-muted-foreground")}
                >
                  {t`Suspended`}
                </StateLabel>
              </dt>
              <dd
                className={cn(
                  "text-[1.375rem] leading-7 font-[650] tabular-nums",
                  data.users.suspended === 0 && "text-faint-foreground",
                )}
              >
                {n(data.users.suspended)}
              </dd>
            </div>
          </dl>
        </DashboardPanel>
      )}
      {states !== undefined && <ServerStates counts={states} className="min-[581px]:col-span-2" />}
    </div>
  );
}

/**
 * TASK-0434 AC-04 (research G9): the panel's version and help links as one
 * quiet line at the end of the page, never above the network.
 */
function AboutFooter({
  version,
  links,
}: {
  version: string;
  links: readonly Schemas["DashboardHelpLink"][];
}) {
  const { t, i18n } = useLingui();
  const safe = links.flatMap((link) => {
    const href = safeHref(link.url);
    return href === undefined ? [] : [{ link, href }];
  });
  return (
    <footer className="mt-2 flex min-w-0 flex-wrap items-baseline gap-x-6 gap-y-2 border-t pt-4 text-xs text-muted-foreground">
      <h2 className="sr-only">{t`About this panel`}</h2>
      <p className="flex flex-wrap items-baseline gap-x-2" data-widget="version">
        <span>{t`Panel version`}</span>
        <span translate="no" className="font-mono break-all text-foreground">
          {version}
        </span>
      </p>
      {safe.length > 0 && (
        <ul
          aria-label={t`Help`}
          className="flex min-w-0 flex-wrap gap-x-4 gap-y-1.5"
          data-widget="help"
        >
          {safe.map(({ link, href }) => (
            <li key={`${link.label_key}-${link.url}`} className="min-w-0">
              <a
                href={href}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex min-h-6 max-w-full items-center gap-1 rounded-sm break-words text-muted-foreground hover:text-foreground hover:underline hover:underline-offset-4"
              >
                {helpLabel(i18n, link)}
                <ExternalLinkIcon aria-hidden="true" className="size-3 shrink-0" />
                <span className="sr-only">{t`(opens in a new tab)`}</span>
              </a>
            </li>
          ))}
        </ul>
      )}
    </footer>
  );
}
