// `/admin` (SPEC-0010 AC-06, D14, D31; P-BASE-08): the dashboard. It renders
// exactly the widgets the panel returns: an absent widget is not allowed for
// the caller and is never shown as zero. A caller without any admin grant
// gets 403 there and sees the summary of their own servers instead (the
// client dashboard). The update check is M6's; only the version is shown.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { ExternalLinkIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { LoadError } from "@/components/load-error";
import { QueryFrame } from "@/features/account/account-ui";
import {
  SinceLastVisitError,
  SinceLastVisitLine,
  useAdminLanding,
  useSinceLastVisit,
} from "@/features/account/since-last-visit";
import { isForbidden } from "@/features/admin/admin-ui";
import { DashboardActivity } from "@/features/admin-dashboard/dashboard-activity";
import { DashboardBanner, dashboardAllClear } from "@/features/admin-dashboard/dashboard-banner";
import { dashboardColumns } from "@/features/admin-dashboard/dashboard-columns";
import { DashboardLoading } from "@/features/admin-dashboard/dashboard-loading";
import { ResourceUsage, useDashboardNodes } from "@/features/admin-dashboard/dashboard-network";
import { DashboardNotices, hasNotices } from "@/features/admin-dashboard/dashboard-notices";
import { DashboardServers } from "@/features/admin-dashboard/dashboard-servers";
import { DashboardSummary } from "@/features/admin-dashboard/dashboard-summary";
import { type NodeOptions, useAllNodes } from "@/features/nodes/node-queries";
import { api, type Schemas, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

type AdminDashboard = Schemas["AdminDashboard"];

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
  const own = useClientDashboard(forbidden);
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
        // A partial admin's page fills the same cache entry; its banner is about the network.
        own={forbidden ? own.data?.servers : undefined}
        loading={admin.isPending || (forbidden && own.isPending)}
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
        <DashboardContent data={undefined} list={nodes} now={now} />
      ) : admin.isPending ? (
        <DashboardLoading />
      ) : (
        <QueryFrame
          query={admin}
          loadingLabel={t`Loading the dashboard…`}
          errorTitle={t`The dashboard could not be loaded`}
        >
          {(dashboard) => (
            <DashboardContent
              data={dashboard}
              list={nodes}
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

function useClientDashboard(enabled: boolean) {
  return useQuery({
    queryKey: dashboardKeys.client,
    queryFn: () => unwrap(api.GET("/api/client/dashboard")),
    enabled,
    retry: false,
  });
}

function DashboardContent({
  data,
  list,
  now,
  visitError,
}: {
  data: AdminDashboard | undefined;
  /** Every node, read once for the page: each reader pages the list itself. */
  list: NodeOptions;
  now: number;
  visitError?: ReactNode;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const audit = data !== undefined && canPerform(user, "admin.audit.read");
  const usage = data?.nodes !== undefined && canPerform(user, "admin.nodes.read");
  // The panel returns the counts exactly to callers with admin.servers.read.
  const adminServers = data?.servers !== undefined;
  const client = useClientDashboard(!adminServers);
  const [selectedNode, selectNode] = useState("");
  const nodes = useDashboardNodes(
    { ...list, allowed: usage, loading: usage && list.loading },
    selectedNode,
    now,
  );
  const columns = dashboardColumns({ usage, activity: audit });
  return (
    <>
      {data !== undefined && <DashboardNotices data={data} nodes={list} />}
      {visitError}
      <div className={columns.grid}>
        {usage && <ResourceUsage nodes={nodes} onSelect={selectNode} />}
        <DashboardServers
          application={adminServers}
          total={adminServers ? data.servers?.total : client.data?.servers.total}
          counts={adminServers ? data.servers : client.data?.servers}
          announced={data === undefined && client.isSuccess}
          now={now}
          className={columns.servers}
        />
        {audit && <DashboardActivity now={now} className={columns.activity} />}
      </div>
      {!adminServers && client.isError && (
        <LoadError
          title={t`Your servers could not be loaded`}
          error={client.error}
          onRetry={() => client.refetch()}
        />
      )}
      {data !== undefined && (
        <>
          <DashboardSummary data={data} nodes={nodes} />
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
