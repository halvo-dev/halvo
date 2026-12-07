// `/admin` (SPEC-0010 AC-06, D14, D31; P-BASE-08): the dashboard. It renders
// exactly the widgets the panel returns: an absent widget is not allowed for
// the caller and is never shown as zero. A caller without any admin grant
// gets 403 there and sees the summary of their own servers instead (the
// client dashboard). The update check is M6's; only the version is shown.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon, ExternalLinkIcon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { QueryFrame, SectionCard } from "@/features/account/account-ui";
import {
  SinceLastVisitError,
  SinceLastVisitLine,
  useAdminLanding,
  useSinceLastVisit,
} from "@/features/account/since-last-visit";
import { activityLabel, actorLabel } from "@/features/activity/activity-model";
import { isForbidden, useNumber } from "@/features/admin/admin-ui";
import { DashboardIncidents } from "@/features/admin-dashboard/dashboard-incidents";
import {
  NodeReliefRow,
  NodesTable,
  useDashboardNodes,
} from "@/features/admin-dashboard/dashboard-network";
import { StatusPill } from "@/features/admin-health/health-page";
import { useAllNodes } from "@/features/nodes/node-queries";
import { api, type Schemas, unwrap } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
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
  return (
    <>
      <PageHeader
        title={t`Dashboard`}
        description={
          visit.status === "loading" || visit.status === "ready" ? (
            <SinceLastVisitLine
              visit={visit}
              now={now}
              outages={nodes.nodes.map((node) => ({
                nodeId: node.id,
                name: node.name,
                startedAt: node.last_outage_started_at,
                endedAt: node.last_outage_ended_at,
              }))}
            />
          ) : undefined
        }
      />
      <div className="flex max-w-[90rem] min-w-0 flex-col gap-5">
        {visit.status === "error" && <SinceLastVisitError visit={visit} />}
        {forbidden ? (
          <ClientSummary />
        ) : (
          <QueryFrame
            query={admin}
            loadingLabel={t`Loading the dashboard…`}
            errorTitle={t`The dashboard could not be loaded`}
          >
            {(data) => <AdminWidgets data={data} />}
          </QueryFrame>
        )}
      </div>
    </>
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
 * text instead of more emphasis). `total` is shown by the caller when it has
 * a heading row of its own.
 */
function ServerCountFacts({ counts, showTotal }: { counts: ServerCounts; showTotal?: boolean }) {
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
    <div className="flex min-w-0 flex-col gap-3">
      {showTotal !== false && <ServerTotal total={counts.total} />}
      <dl
        aria-label={t`Servers`}
        className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-1.5 min-[26rem]:grid-cols-2 sm:grid-cols-3"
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
    </div>
  );
}

function ServerTotal({ total }: { total: number }) {
  const { t } = useLingui();
  const n = useNumber();
  return (
    <p className="flex items-baseline gap-2">
      <span className="text-2xl font-[650] tracking-[-0.02em] tabular-nums">{n(total)}</span>
      <span className="text-sm text-muted-foreground">{t`servers in total`}</span>
    </p>
  );
}

/** A quiet "see all" link in a panel's header. */
function WidgetLink({
  to,
  children,
}: {
  to:
    | "/admin/activity"
    | "/admin/health"
    | "/admin/nodes"
    | "/admin/servers"
    | "/admin/users"
    | "/servers";
  children: ReactNode;
}) {
  return (
    <Link
      to={to}
      className="group/link inline-flex items-center gap-1 rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4"
    >
      {children}
      <ChevronRightIcon
        aria-hidden="true"
        className="size-3.5 transition-transform group-hover/link:translate-x-0.5 motion-reduce:transition-none"
      />
    </Link>
  );
}

function ClientSummary() {
  const { t } = useLingui();
  const client = useQuery({
    queryKey: dashboardKeys.client,
    queryFn: () => unwrap(api.GET("/api/client/dashboard")),
    retry: false,
  });
  return (
    <SectionCard
      title={t`Your servers`}
      action={
        <WidgetLink to="/servers">
          <Trans>All your servers</Trans>
        </WidgetLink>
      }
    >
      <QueryFrame
        query={client}
        loadingLabel={t`Loading your servers…`}
        errorTitle={t`Your servers could not be loaded`}
      >
        {(data) =>
          data.servers.total === 0 ? (
            <p className="text-sm text-muted-foreground" data-empty="client-servers">
              <Trans>You have no servers yet. An admin can create one for you.</Trans>
            </p>
          ) : (
            <ServerCountFacts counts={data.servers} />
          )
        }
      </QueryFrame>
    </SectionCard>
  );
}

interface Hint {
  key: string;
  title: string;
  body: ReactNode;
  to: "/admin/nodes" | "/admin/eggs/import" | "/admin/backups/targets" | "/admin/settings/mail";
  link: string;
}

function AdminWidgets({ data }: { data: AdminDashboard }) {
  const { t } = useLingui();
  const n = useNumber();
  const hints: Hint[] = [];
  if (data.onboarding_nodes === true) {
    hints.push({
      key: "nodes",
      title: t`No node yet`,
      body: (
        <Trans>Servers run on nodes. Add a node and run the shown command on that machine.</Trans>
      ),
      to: "/admin/nodes",
      link: t`Add a node`,
    });
  }
  if (data.onboarding_eggs === true) {
    hints.push({
      key: "eggs",
      title: t`No egg yet`,
      body: (
        <Trans>
          An egg describes how a game server is installed and started. Import one first.
        </Trans>
      ),
      to: "/admin/eggs/import",
      link: t`Import an egg`,
    });
  }
  if (data.onboarding_backup_target === true) {
    hints.push({
      key: "backup-target",
      title: t`No backup target`,
      body: <Trans>Without a backup target, no server can be backed up.</Trans>,
      to: "/admin/backups/targets",
      link: t`Set up a backup target`,
    });
  }
  if (data.onboarding_mail === true) {
    hints.push({
      key: "mail",
      title: t`Mail is not set up`,
      body: (
        <Trans>
          Without an SMTP server, Halvo sends no password reset, setup or notification mails.
        </Trans>
      ),
      to: "/admin/settings/mail",
      link: t`Set up mail`,
    });
  }
  const widgets =
    data.nodes !== undefined ||
    data.servers !== undefined ||
    data.users !== undefined ||
    data.health !== undefined ||
    (data.admins_without_mfa ?? 0) > 0 ||
    hints.length > 0;

  const main =
    data.nodes !== undefined ? (
      <NetworkPanel servers={data.servers} counts={data.nodes} />
    ) : data.servers !== undefined ? (
      <SectionCard
        title={t`Servers`}
        action={
          <WidgetLink to="/admin/servers">
            <Trans>All servers</Trans>
          </WidgetLink>
        }
      >
        <ServerCountFacts counts={data.servers} />
      </SectionCard>
    ) : undefined;

  return (
    <>
      {/* TASK-0434 AC-03: the alert slot. An incident (a node that does not
          respond) ranks above the security nudge; the setup list follows. */}
      {data.nodes !== undefined && <DashboardIncidents />}
      {(data.admins_without_mfa ?? 0) > 0 && <MfaNudge count={data.admins_without_mfa ?? 0} />}
      {hints.length > 0 && (
        <section aria-labelledby="dashboard-setup" className="flex min-w-0 flex-col gap-3">
          <h2 id="dashboard-setup" className="text-section">
            <Trans>Finish the setup</Trans>
          </h2>
          {/* One framed checklist instead of an alert per step (rule 8: one
              group, quiet rows, the link as the row's single action). */}
          <ul className="flex min-w-0 flex-col divide-y rounded-[10px] border border-info-solid/35 bg-info-soft">
            {hints.map((hint) => (
              <li
                key={hint.key}
                data-hint={hint.key}
                className="flex min-w-0 flex-wrap items-center justify-between gap-x-6 gap-y-1.5 px-4 py-3"
              >
                <div className="flex max-w-prose min-w-0 items-start gap-3">
                  <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-info" />
                  <div className="flex min-w-0 flex-col gap-0.5">
                    <h3 className="text-sm font-semibold break-words">{hint.title}</h3>
                    <p className="text-sm break-words text-muted-foreground">{hint.body}</p>
                  </div>
                </div>
                <Link
                  to={hint.to}
                  className="ml-7 inline-flex items-center gap-1 rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4"
                >
                  {hint.link}
                  <ChevronRightIcon aria-hidden="true" className="size-3.5" />
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
      {/* TASK-0434 AC-04: one order on every width: the network (or the
          server states) first, then health, users and the activity. From
          1280 px the last three form the rail beside the network, so every
          summary widget stays on the first screen (rule 1). TASK-0441: the
          network column and the rail are cards side by side, so they end at
          one bottom edge (patterns.md "Card rows"): the last network card and
          the activity take the extra height, Health and Users keep theirs. */}
      <div
        className={cn(
          "card-row grid min-w-0 grid-cols-1 gap-5",
          main !== undefined && "xl:grid-cols-[minmax(0,1fr)_minmax(18rem,24rem)]",
        )}
      >
        {main !== undefined && <div className="flex min-w-0 flex-col gap-5">{main}</div>}
        <div
          className={cn(
            "card-row grid min-w-0 grid-cols-1 gap-5 sm:grid-cols-2",
            main !== undefined ? "xl:flex xl:flex-col" : "xl:grid-cols-3",
          )}
          data-dashboard="rail"
        >
          {data.health !== undefined && (
            <SectionCard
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
            </SectionCard>
          )}
          {data.users !== undefined && (
            <SectionCard
              title={t`Users`}
              action={
                <WidgetLink to="/admin/users">
                  <Trans>All users</Trans>
                </WidgetLink>
              }
            >
              <dl className="grid grid-cols-2 gap-4" data-widget="users">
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
            </SectionCard>
          )}
          <div className="flex min-w-0 flex-col empty:hidden sm:col-span-2 xl:col-span-1 xl:grow">
            <ActivityPanel />
          </div>
        </div>
      </div>
      {!widgets && (
        <p className="text-sm break-words text-muted-foreground" data-empty="widgets">
          <Trans>Your admin permissions include no dashboard widget.</Trans>
        </p>
      )}
      <AboutFooter version={data.panel_version} links={data.help_links} />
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

/** Admins without a second factor: the security nudge, after any incident. */
function MfaNudge({ count }: { count: number }) {
  const { t } = useLingui();
  const n = useNumber();
  return (
    <Alert variant="warning" data-hint="admins-without-mfa">
      <TriangleAlertIcon aria-hidden="true" />
      <AlertTitle className="break-words">
        {count === 1
          ? t`1 admin has no second factor`
          : t`${n(count)} admins have no second factor`}
      </AlertTitle>
      <AlertDescription>
        <p className="break-words">
          <Trans>
            A stolen password is enough to take over these accounts. Ask them to add a second
            factor, or require one for admins in the security settings.
          </Trans>{" "}
          <Link
            to="/admin/settings"
            hash="sign-in"
            className="font-medium underline underline-offset-3"
          >
            <Trans>Security settings</Trans>
          </Link>
        </p>
      </AlertDescription>
    </Alert>
  );
}

/**
 * "Network" (mockup C): the nodes as relief, the server states below a
 * hairline and the node table behind a disclosure (rule 5: the table repeats
 * the relief's numbers, so it is the secondary view). The node count is the
 * panel's description; the server strip keeps its own name ("Servers").
 */
function NetworkPanel({
  servers,
  counts,
}: {
  servers: ServerCounts | undefined;
  counts: { online: number; total: number };
}) {
  const { t } = useLingui();
  const n = useNumber();
  const nodes = useDashboardNodes();
  return (
    <SectionCard
      title={t`Network`}
      description={
        <span data-widget="nodes-count">
          {counts.total === 1
            ? t`${n(counts.online)} of 1 node online`
            : t`${n(counts.online)} of ${n(counts.total)} nodes online`}
        </span>
      }
      action={
        <WidgetLink to="/admin/nodes">
          <Trans>All nodes</Trans>
        </WidgetLink>
      }
    >
      {servers !== undefined && (
        <section
          aria-labelledby="dashboard-servers"
          className="flex min-w-0 flex-col gap-2 border-b pb-4"
          data-widget="servers"
        >
          <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
            <div className="flex items-baseline gap-2">
              <h3 id="dashboard-servers" className="text-sm font-semibold">
                {t`Servers`}
              </h3>
              <span className="text-sm text-muted-foreground tabular-nums">
                {t`${n(servers.total)} in total`}
              </span>
            </div>
            <WidgetLink to="/admin/servers">
              <Trans>All servers</Trans>
            </WidgetLink>
          </div>
          <ServerCountFacts counts={servers} showTotal={false} />
        </section>
      )}
      <div className="flex min-w-0 flex-col gap-1.5">
        <NodeReliefRow nodes={nodes} />
        {nodes.readings.length > 0 && (
          <p className="text-xs break-words text-muted-foreground">
            {t`Each contour line stands for 12.5 % of a node's CPU capacity.`}
          </p>
        )}
      </div>
      {nodes.list.isSuccess && nodes.readings.length > 0 && (
        <details className="group min-w-0" data-widget="nodes">
          <summary className="inline-flex min-h-8 cursor-pointer list-none items-center gap-1.5 rounded-sm text-sm font-medium text-muted-foreground hover:text-foreground [&::-webkit-details-marker]:hidden">
            <ChevronRightIcon
              aria-hidden="true"
              className="size-4 transition-transform group-open:rotate-90 motion-reduce:transition-none"
            />
            <Trans>Show the nodes as a table</Trans>
          </summary>
          <div className="mt-2 min-w-0">
            <NodesTable nodes={nodes} />
          </div>
        </details>
      )}
    </SectionCard>
  );
}

const ACTIVITY_ITEMS = 5;

/** The newest audit-log entries (mockup C "Aktivität"), for holders of admin.audit.read. */
function ActivityPanel() {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.audit.read");
  const activity = useQuery({
    queryKey: ["admin", "activity", "dashboard"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/activity", { params: { query: { limit: ACTIVITY_ITEMS } } }),
      ),
    enabled: allowed,
    retry: false,
  });
  if (!allowed) return null;
  return (
    <SectionCard
      title={t`Recent activity`}
      action={
        <WidgetLink to="/admin/activity">
          <Trans>Audit log</Trans>
        </WidgetLink>
      }
    >
      {activity.isPending ? (
        <div aria-busy="true" className="flex flex-col divide-y" data-activity="loading">
          <p role="status" className="sr-only">
            {t`Loading the audit log…`}
          </p>
          {[0, 1, 2, 3].map((key) => (
            <div key={key} className="flex flex-col gap-1.5 py-3 first:pt-0">
              <Skeleton className="h-4 w-4/5" />
              <Skeleton className="h-3 w-24" />
            </div>
          ))}
        </div>
      ) : activity.isError ? (
        <LoadError
          compact
          title={t`The audit log could not be loaded`}
          error={activity.error}
          fallback={t`The audit log could not be loaded`}
          onRetry={() => activity.refetch()}
          data-activity="error"
        />
      ) : activity.data.data.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-activity="empty">
          <Trans>No activity recorded yet.</Trans>
        </p>
      ) : (
        <ul aria-label={t`Recent activity`} className="flex min-w-0 flex-col divide-y">
          {activity.data.data.map((event) => {
            const subject = event.subjects.find((entry) => entry.name !== null)?.name ?? null;
            return (
              <li
                key={event.id}
                className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-0.5 py-2 first:pt-0 last:pb-0"
                data-activity-event={event.event}
              >
                <p className="min-w-0 text-sm break-words">
                  <span className="font-semibold">{actorLabel(i18n, event.actor)}</span>{" "}
                  {activityLabel(event.event, i18n.locale)}
                  {subject !== null && (
                    <>
                      {" · "}
                      <span className="break-all text-muted-foreground">{subject}</span>
                    </>
                  )}
                </p>
                <time
                  dateTime={event.occurred_at}
                  className="shrink-0 text-xs text-muted-foreground tabular-nums"
                >
                  {formatDateTime(event.occurred_at, i18n.locale)}
                </time>
              </li>
            );
          })}
        </ul>
      )}
    </SectionCard>
  );
}
