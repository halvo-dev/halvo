// `/admin/nodes/$nodeId` (SPEC-0004 AC-34, AC-53; TASK-0034): the host facts a
// v1.3 daemon reports, the doctor checks, the core map with its holders, usage
// and pressure, allocation (used vs allocated vs allowed), storage migrations
// and the node settings form. Admins only (admin.nodes.manage); the panel
// answers 403 otherwise and the page shows that.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, TriangleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { type AdminTab, AdminTabs } from "@/features/admin/admin-tabs";
import { BackLink, Disclosure } from "@/features/admin/admin-ui";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { RuntimeState } from "@/features/admin-servers/admin-server-list-page";
import { NodeBackups } from "@/features/backups/node-backups";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { DiskQuotaWarning } from "@/features/nodes/disk-quota-warning";
import { MacvlanPoolForm } from "@/features/nodes/macvlan-pool-form";
import { RuntimeAdvisoryAlert } from "@/features/nodes/node-advisories";
import { NodeBulkPower } from "@/features/nodes/node-bulk-power";
import {
  MaintenanceBadge,
  meterColumns,
  NodeMeters,
  useNodeStats,
} from "@/features/nodes/node-card";
import { NodeDecommissionSection } from "@/features/nodes/node-decommission";
import { FirewallCommands } from "@/features/nodes/node-firewall";
import { NodeGeneralForm } from "@/features/nodes/node-general-form";
import { NodeMaintenanceSection } from "@/features/nodes/node-maintenance";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { NodeReachability } from "@/features/nodes/node-reachability";
import { NodeCharts, NodeRuntimeSection, NodeTagsForm } from "@/features/nodes/node-remainder";
import { NodeSettingsForm } from "@/features/nodes/node-settings-form";
import { NodeSftpForm } from "@/features/nodes/node-sftp-form";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import { RepointNode } from "@/features/nodes/repoint-node";
import { SameHostWarning, usePanelUrls } from "@/features/nodes/same-host-warning";
import {
  formatNumber,
  formatPercent,
  freeCores,
  isMigrationFinished,
  isStale,
  mibToBytes,
  problemCode,
} from "@/features/resources/resource-model";
import {
  AllocationBar,
  Pill,
  Progress,
  RestartRequiredBadge,
  StaleBadge,
  type Tone,
  UnlimitedBadges,
  useMigrationPhaseLabel,
} from "@/features/resources/resource-ui";
import { serverQueryOptions, useAllPages } from "@/features/servers/server-queries";
import { DeletionBadge, formatAddress, SuspendedBadge } from "@/features/servers/server-ui";
import { NodeSelfUpdateCallout } from "@/features/updates/node-self-update";
import { type AdminServerListItem, isApiError, type Node, type NodeCheck } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime, formatMiB } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const linkClass =
  "rounded-sm font-mono text-xs break-all underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

const serverLinkClass =
  "inline-flex min-h-6 items-center self-start rounded-sm font-medium break-words underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring pointer-coarse:min-h-11";

/** A host check as a map symbol: a warning is the half circle, a failure the crossed square. */
const checkMapState: Record<Tone, MapState> = {
  good: "running",
  warn: "starting",
  bad: "error",
  neutral: "offline",
  busy: "installing",
};

export function NodePage({
  nodeId,
  tab,
  onTab,
}: {
  nodeId: string;
  /** The selected tab from the URL; the overview when absent. */
  tab?: NodeTab | undefined;
  onTab?: (tab: NodeTab) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.nodes.manage", { nodeId });
  const query = useQuery({ ...nodeQueryOptions(nodeId), enabled: allowed });
  const notFound = query.isError && isApiError(query.error, "not_found");
  const title = query.data?.name ?? (notFound ? t`Node not found` : t`Node`);

  let body: ReactNode;
  if (!allowed) {
    body = <NoPermission />;
  } else if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the node…`}
        </p>
        <Skeleton className="h-40 w-full" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  } else if (query.isError) {
    body = isApiError(query.error, "forbidden") ? (
      <NoPermission />
    ) : (
      <LoadError
        title={
          notFound ? (
            <Trans>This node does not exist.</Trans>
          ) : (
            <Trans>The node could not be loaded</Trans>
          )
        }
        {...(notFound ? {} : { error: query.error, onRetry: () => query.refetch() })}
        actions={
          <Link to="/admin/nodes" className={buttonVariants({ variant: "outline" })}>
            <Trans>Back to nodes</Trans>
          </Link>
        }
      />
    );
  } else {
    body = <NodeDetails node={query.data} tab={tab} onTab={onTab ?? (() => {})} />;
  }

  return (
    <>
      <BackLink to="/admin/nodes">
        <Trans>All nodes</Trans>
      </BackLink>
      <PageHeader
        title={title}
        meta={
          query.data !== undefined ? (
            <span className="flex flex-wrap items-center gap-2">
              <NodeStatusBadge status={query.data.status} />
              {query.data.maintenance_mode === true && <MaintenanceBadge />}
              {query.data.public === false && <Pill data-badge="not-public">{t`Not public`}</Pill>}
              <span className="break-all">{query.data.public_url}</span>
            </span>
          ) : undefined
        }
      />
      {body}
    </>
  );
}

function NoPermission() {
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription>
        <Trans>You do not have permission to manage nodes.</Trans>
      </AlertDescription>
    </Alert>
  );
}

/** The tabs of the node page, in order; `?tab=` picks one. */
export const NODE_TABS = ["overview", "ports", "servers", "settings"] as const;
export type NodeTab = (typeof NODE_TABS)[number];

function NodeDetails({
  node,
  tab,
  onTab,
}: {
  node: Node;
  tab: NodeTab | undefined;
  onTab: (tab: NodeTab) => void;
}) {
  const { t, i18n } = useLingui();
  const tabs: AdminTab<NodeTab>[] = [
    { id: "overview", label: t`Overview` },
    { id: "ports", label: t`Ports` },
    { id: "servers", label: t`Servers` },
    { id: "settings", label: t`Settings` },
  ];
  const panelUrls = usePanelUrls();
  const connected = node.disk_quota_mode !== null && node.disk_quota_mode !== undefined;
  const lastSeen =
    node.last_seen_at !== null ? formatDateTime(node.last_seen_at, i18n.locale) : null;
  return (
    <div className="flex flex-col gap-5">
      <NodeGlance node={node} />
      {node.status === "offline" && (
        <Alert>
          <TriangleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The node is offline</Trans>
          </AlertTitle>
          <AlertDescription>
            {lastSeen !== null ? (
              <Trans>The values below are from its last connection at {lastSeen}.</Trans>
            ) : (
              <Trans>The node has never connected.</Trans>
            )}
          </AlertDescription>
        </Alert>
      )}
      {!connected && (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              Host facts, checks and cores appear after the daemon has connected with version 1.3 or
              later.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      <RuntimeAdvisoryAlert node={node} />
      {/* Most severe first: the cookie exposure of a shared host name, then
          soft disk limits, then the neutral self-update note. */}
      <SameHostWarning nodeUrl={node.public_url} panelUrls={panelUrls} />
      <DiskQuotaWarning node={node} />
      <NodeSelfUpdateCallout nodeId={node.id} />
      {/* TASK-0304 (density rules 1 and 5): four tabs (?tab=) instead of 19
          panels in one page. The overview answers in the order of the
          questions: is something wrong and is there room (checks,
          allocation), how busy is it (charts), then the details. */}
      <AdminTabs
        label={t`Sections of this node`}
        tabs={tabs}
        active={tab ?? "overview"}
        onSelect={onTab}
      >
        {(id) => (
          <>
            {id === "overview" && (
              <>
                <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
                  <Checks node={node} />
                  <AllocationSection node={node} />
                </div>
                <NodeCharts node={node} />
                <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
                  <div className="flex min-w-0 flex-col gap-5" data-node-column="state">
                    <UsageSection node={node} />
                    <CoreMap node={node} />
                  </div>
                  <div className="flex min-w-0 flex-col gap-5" data-node-column="host">
                    <NodeReachability node={node} />
                    <HostFacts node={node} />
                    <Migrations node={node} />
                  </div>
                </div>
              </>
            )}
            {id === "ports" && (
              <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
                <NodeAllocationsLink node={node} />
                <MacvlanPoolForm node={node} />
              </div>
            )}
            {id === "servers" && (
              <div className="flex min-w-0 flex-col gap-5">
                <NodeServers node={node} />
                <NodeBulkPower node={node} />
              </div>
            )}
            {id === "settings" && (
              <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
                {/* Two columns of about the same height, so no card is stretched. */}
                <div className="flex min-w-0 flex-col gap-5">
                  <NodeGeneralForm node={node} />
                  <NodeSettingsForm node={node} />
                  <NodeSftpForm node={node} />
                </div>
                <div className="flex min-w-0 flex-col gap-5">
                  <NodeTagsForm node={node} />
                  <NodeBackups node={node} />
                  <NodeRuntimeSection node={node} />
                  <NodeMaintenanceSection node={node} />
                  <RepointNode node={node} />
                  <NodeDecommissionSection node={node} />
                </div>
              </div>
            )}
          </>
        )}
      </AdminTabs>
    </div>
  );
}

/**
 * The node at a glance, above every tab: its three meters, then the daemon
 * and its last report. The same figures and colours as on the list.
 */
function NodeGlance({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const stats = useNodeStats(node, canPerform(user, "admin.nodes.read", { nodeId: node.id }));
  return (
    <section
      aria-label={t`Node at a glance`}
      className="@container flex min-w-0 flex-col gap-4 rounded-xl border bg-card px-4 py-4 sm:px-[23px] sm:py-5"
      data-node-glance=""
    >
      <NodeMeters node={node} stats={stats} className={meterColumns} />
      <p className="flex min-w-0 flex-wrap gap-x-5 gap-y-1 border-t pt-3 text-[13px] text-muted-foreground tabular-nums">
        <span>
          {node.daemon_version !== null
            ? t`Daemon ${node.daemon_version}`
            : t`Daemon version unknown`}
        </span>
        <span>
          {node.last_seen_at !== null
            ? t`Last report ${formatDateTime(node.last_seen_at, i18n.locale)}`
            : t`Never connected`}
        </span>
      </p>
    </section>
  );
}

const DOCTOR_HINT = "halvod doctor";

function HostFacts({ node }: { node: Node }) {
  const { t } = useLingui();
  const unknown = t`Unknown until the daemon connects`;
  const yesNo = (value: boolean | null | undefined, yes: string, no: string) =>
    value === null || value === undefined ? unknown : value ? yes : no;
  const mode = node.disk_quota_mode;
  const legacy = node.legacy_volume_count;

  let quota: ReactNode = unknown;
  if (mode === "project_quota") {
    quota = (
      <Pill tone="good" data-quota-mode={mode}>
        {t`Hard disk quotas active`}
      </Pill>
    );
  } else if (mode === "project_quota_without_userns") {
    quota = (
      <span data-quota-mode={mode}>
        {t`Disk quotas are set, but not hard: without user namespace remapping a server can move its files out of its quota. Usage is also measured.`}
      </span>
    );
  } else if (mode === "measured") {
    quota = (
      <span data-quota-mode={mode}>
        {t`Disk usage is measured; the kernel does not enforce the limits. A server over its limit is stopped at the next measurement.`}
      </span>
    );
  }
  const proxy = node.userland_proxy;
  const thp = node.transparent_huge_pages;

  return (
    <PreviewSection title={t`Host`}>
      <Facts>
        {node.description !== null && node.description !== undefined && node.description !== "" && (
          <Fact label={t`Description`}>
            <span className="break-words">{node.description}</span>
          </Fact>
        )}
        <Fact label={t`Disk quotas`}>
          {quota}
          {mode !== null && mode !== undefined && mode !== "project_quota" && (
            <span className="block text-muted-foreground">
              <Trans>
                Run{" "}
                <code translate="no" className="font-mono text-xs">
                  {DOCTOR_HINT}
                </code>{" "}
                on the node for the exact fix.
              </Trans>
            </span>
          )}
        </Fact>
        <Fact label={t`Docker userland proxy`}>
          {proxy === null || proxy === undefined
            ? unknown
            : proxy === "disabled"
              ? t`Off (game traffic goes directly to the server)`
              : proxy === "enabled"
                ? t`On (every connection goes through docker-proxy, slower)`
                : t`Unknown`}
        </Fact>
        <Fact label={t`Transparent huge pages`}>
          {thp === null || thp === undefined
            ? unknown
            : thp === "madvise"
              ? t`madvise (Java servers use them)`
              : thp === "always"
                ? t`always`
                : thp === "never"
                  ? t`never`
                  : t`Unknown`}
        </Fact>
        <Fact label={t`CPU burst`}>
          {yesNo(node.cpu_burst_supported, t`Supported`, t`Not supported by the kernel`)}
        </Fact>
        <Fact label={t`Docker data root`}>
          {yesNo(
            node.docker_data_root_separate,
            t`On its own filesystem`,
            t`Shares the filesystem with the server data`,
          )}
        </Fact>
        <Fact label={t`Server data`}>
          {yesNo(
            node.servers_dir_separate,
            t`On its own filesystem`,
            t`Shares the filesystem with the system`,
          )}
        </Fact>
        <Fact label={t`User namespaces`}>
          {yesNo(node.userns_remap, t`Remapped`, t`Not remapped`)}
        </Fact>
      </Facts>
      {legacy !== null && legacy !== undefined && legacy > 0 && (
        <Alert data-warning="legacy-volumes">
          <TriangleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Plural
              value={legacy}
              one="# server still uses an old loop volume"
              other="# servers still use an old loop volume"
            />
          </AlertTitle>
          <AlertDescription>
            <Trans>
              The daemon moves them to the new storage layout automatically. Run{" "}
              <code translate="no" className="font-mono text-xs">
                {DOCTOR_HINT}
              </code>{" "}
              on the node if a migration does not finish.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
    </PreviewSection>
  );
}

function useCheckText() {
  const { t, i18n } = useLingui();
  const minimum = formatMiB(2048, i18n.locale);
  return (check: NodeCheck): { name: string; detail: string } => {
    const ok = check.status === "ok";
    switch (check.id) {
      case "disk_quota":
        return {
          name: t`Disk quotas`,
          detail: ok
            ? t`Hard project quotas work on the server data filesystem.`
            : check.status === "warning"
              ? t`Quotas are not hard. Enable user namespace remapping, or put the server data on XFS with prjquota or ext4 with project quotas.`
              : t`The quota probe could not run, or its project ID is in use. Choose another --project-id-range.`,
        };
      case "docker_data_root":
        return {
          name: t`Docker data root`,
          detail: ok
            ? t`Images and containers do not share space with the server data.`
            : t`Docker's data root shares a filesystem with the server data; images can take space from servers.`,
        };
      case "userland_proxy":
        return {
          name: t`Docker userland proxy`,
          detail: ok
            ? t`The userland proxy is off.`
            : t`The userland proxy is on, which slows down game traffic. Set "userland-proxy": false in /etc/docker/daemon.json.`,
        };
      case "transparent_huge_pages":
        return {
          name: t`Transparent huge pages`,
          detail: ok
            ? t`The mode suits Java servers.`
            : t`Set transparent huge pages to madvise so Java servers can use them.`,
        };
      case "cgroup":
        return {
          name: t`cgroup v2`,
          detail: ok
            ? t`CPU and memory limits can be enforced.`
            : t`cgroup v2 with the cpu and memory controllers is required.`,
        };
      case "legacy_volumes":
        return {
          name: t`Old loop volumes`,
          detail: ok
            ? t`No server uses an old loop volume.`
            : t`Some servers still use an old loop volume; they are migrated automatically.`,
        };
      case "memory":
        return {
          name: t`Memory`,
          detail: ok
            ? t`The node has enough RAM.`
            : t`The node has less than ${minimum} of RAM; no server memory can be allocated.`,
        };
      case "runtime_advisories":
        return {
          name: t`Runtime vulnerabilities`,
          detail: ok
            ? t`Docker, containerd, runc and the kernel match no known vulnerability.`
            : t`A known vulnerability matches, or the node cannot check its runtime versions. See the warning at the top of the page.`,
        };
      case "firewall": {
        const manager = check.firewall_manager;
        const ports = (check.firewall_blocked_ports ?? []).map((port) => `${port}/tcp`).join(", ");
        return {
          name: t`Firewall`,
          detail: ok
            ? t`No active ufw or firewalld blocks the daemon's ports. Game ports published by Docker bypass ufw.`
            : manager === undefined || ports === ""
              ? t`A firewall blocks the daemon's ports, or its rules could not be read. Run halvod doctor on the node for the exact commands.`
              : t`${manager} does not allow ${ports}, or its rules could not be read: the console, the file manager and SFTP do not work from outside. Run these commands on the node:`,
        };
      }
    }
  };
}

/** The findings first, each with its fix; what passed is one line that opens. */
function Checks({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const text = useCheckText();
  const checks = node.checks;
  const passed = (checks ?? []).filter((check) => check.status === "ok");
  const findings = (checks ?? []).filter((check) => check.status !== "ok");
  const count = formatNumber(passed.length, i18n.locale);
  return (
    <PreviewSection title={t`Checks`}>
      {checks === null || checks === undefined ? (
        <p className="text-sm text-muted-foreground">
          <Trans>Unknown until the daemon connects.</Trans>
        </p>
      ) : (
        <div className="flex min-w-0 flex-col gap-3">
          {findings.length > 0 && (
            <ul aria-label={t`Findings`} className="flex flex-col divide-y">
              {findings.map((check) => (
                <CheckRow key={check.id} check={check} />
              ))}
            </ul>
          )}
          {passed.length > 0 && (
            <Disclosure
              className={findings.length > 0 ? "border-t pt-3" : undefined}
              data-passed=""
              label={
                <>
                  <span className="text-foreground">
                    {passed.length === 1 ? t`1 check passed` : t`${count} checks passed`}
                  </span>
                  <span className="font-normal">
                    <span aria-hidden="true" className="mx-1.5">
                      ·
                    </span>
                    <span className="sr-only">: </span>
                    {passed.map((check) => text(check).name).join(", ")}
                  </span>
                </>
              }
            >
              <ul aria-label={t`Passed checks`} className="mt-2 flex flex-col divide-y">
                {passed.map((check) => (
                  <CheckRow key={check.id} check={check} />
                ))}
              </ul>
            </Disclosure>
          )}
        </div>
      )}
    </PreviewSection>
  );
}

function CheckRow({ check }: { check: NodeCheck }) {
  const { t } = useLingui();
  const { name, detail } = useCheckText()(check);
  const tone: Tone = check.status === "ok" ? "good" : check.status === "warning" ? "warn" : "bad";
  return (
    <li
      data-check={check.id}
      className="flex flex-col gap-1 py-2.5 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:gap-4"
    >
      <span className="flex min-w-0 items-center gap-2 sm:w-56 sm:shrink-0">
        <StateLabel state={checkMapState[tone]} pulse={false}>
          {check.status === "ok" ? t`OK` : check.status === "warning" ? t`Warning` : t`Failed`}
        </StateLabel>
        <span className="font-medium break-words">{name}</span>
      </span>
      <span className="flex min-w-0 flex-col gap-2 text-sm break-words text-muted-foreground">
        <span>{detail}</span>
        {check.id === "firewall" &&
          check.status === "warning" &&
          check.firewall_manager !== undefined &&
          check.firewall_blocked_ports !== undefined &&
          check.firewall_blocked_ports.length > 0 && (
            <FirewallCommands
              manager={check.firewall_manager}
              ports={check.firewall_blocked_ports}
            />
          )}
      </span>
    </li>
  );
}

function UsageSection({ node, now }: { node: Node; now?: number }) {
  const { t, i18n } = useLingui();
  const usage = node.usage;
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  return (
    // "Daemon report", not a second "Usage" under "Live usage" (P-12).
    <PreviewSection title={t`Daemon report`}>
      {usage === null || usage === undefined ? (
        <p className="text-sm text-muted-foreground">
          <Trans>No report yet. The daemon reports every 30 seconds while it is connected.</Trans>
        </p>
      ) : (
        <>
          {isStale(usage.sampled_at, now ?? Date.now()) && (
            <div>
              <StaleBadge sampledAt={usage.sampled_at} />
            </div>
          )}
          <Facts>
            <Fact label={t`CPU pressure`}>
              <span className="tabular-nums">
                {t`${formatPercent(usage.cpu_pressure_avg10, i18n.locale)} (10 s) · ${formatPercent(usage.cpu_pressure_avg60, i18n.locale)} (60 s)`}
              </span>
              <span className="block text-muted-foreground">
                <Trans>
                  Share of time in which processes waited for a CPU; high means the node is busy.
                </Trans>
              </span>
            </Fact>
            <Fact label={t`Memory available`}>
              <span className="tabular-nums">{bytes(usage.memory_available_bytes)}</span>
            </Fact>
            <Fact label={t`Server data filesystem`}>
              <span className="tabular-nums">
                {t`${bytes(usage.data_free_bytes)} free of ${bytes(usage.data_capacity_bytes)}`}
              </span>
              <span className="block text-muted-foreground tabular-nums">
                {t`${bytes(usage.data_committed_bytes)} committed to servers`}
              </span>
            </Fact>
          </Facts>
          {usage.reserve_monitor_tripped === true && (
            <Alert variant="destructive">
              <TriangleAlertIcon aria-hidden="true" />
              <AlertDescription>
                <Trans>
                  The free disk space reached the node reserve. Servers with unlimited disk were
                  stopped and cannot start until space is freed.
                </Trans>
              </AlertDescription>
            </Alert>
          )}
        </>
      )}
    </PreviewSection>
  );
}

function AllocationSection({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const allocation = node.allocation;
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const mib = (value: number) => formatBytes(mibToBytes(value), i18n.locale);
  return (
    <PreviewSection title={t`Allocation`}>
      {allocation === null || allocation === undefined ? (
        <p className="text-sm text-muted-foreground">
          <Trans>Unknown until the daemon connects.</Trans>
        </p>
      ) : (
        <>
          {allocation.over_allowed && (
            <Alert variant="destructive" data-warning="over-allowed">
              <TriangleAlertIcon aria-hidden="true" />
              <AlertDescription>
                <Trans>
                  Current allocations exceed the allowed limit; new servers and memory increases are
                  refused until it fits.
                </Trans>
              </AlertDescription>
            </Alert>
          )}
          <AllocationBar
            label={t`Disk`}
            used={allocation.disk_used_bytes}
            allocated={allocation.disk_allocated_bytes}
            allowed={allocation.disk_allowed_bytes}
            total={null}
            format={bytes}
            over={false}
          />
          <AllocationBar
            label={t`Memory`}
            used={null}
            allocated={allocation.memory_allocated_mib}
            allowed={allocation.memory_allowed_mib}
            total={allocation.memory_total_mib}
            format={mib}
            over={false}
          />
          <p className="text-sm text-muted-foreground">
            {t`Memory reserve for the host: ${mib(allocation.memory_reserve_mib)}`}
          </p>
          {allocation.unlimited_disk_servers > 0 && (
            <Pill tone="warn" data-badge="unlimited-disk-servers">
              <Plural
                value={allocation.unlimited_disk_servers}
                one="# server with unlimited disk — only the node reserve protects the host"
                other="# servers with unlimited disk — only the node reserve protects the host"
              />
            </Pill>
          )}
        </>
      )}
    </PreviewSection>
  );
}

function CoreMap({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const cores = node.cpu_cores;
  const free = cores !== null && cores !== undefined ? freeCores(node).length : 0;
  const reserved = node.settings?.reserved_shared_cores ?? 1;
  const dedicatable = Math.max(0, free - reserved);
  // Names of every server on the node (admin list, SPEC-0005 D22).
  const all = useAllPages(useInfiniteQuery(adminServerListQueryOptions("", node.id)));
  const names = new Map(
    (all.data?.pages.flatMap((page) => page.data) ?? []).map((server) => [server.id, server.name]),
  );
  return (
    <PreviewSection title={t`CPU cores`}>
      {cores === null || cores === undefined ? (
        <p className="text-sm text-muted-foreground">
          <Trans>Unknown until the daemon connects.</Trans>
        </p>
      ) : (
        <>
          <p className="text-sm text-muted-foreground">
            {t`${formatNumber(free, i18n.locale)} of ${formatNumber(cores.length, i18n.locale)} physical cores are not held by a dedicated server; up to ${formatNumber(dedicatable, i18n.locale)} of them can become dedicated, ${formatNumber(reserved, i18n.locale)} stay for shared servers.`}
          </p>
          <ul
            aria-label={t`Core map`}
            className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,10rem),1fr))] gap-2"
          >
            {cores.map((core) => {
              const held = core.server_id !== null;
              const role =
                core.desired && core.running
                  ? t`desired and running`
                  : core.running
                    ? t`running, being released`
                    : core.desired
                      ? t`reserved for the next start`
                      : "";
              return (
                <li
                  key={core.index}
                  data-core={core.index}
                  className={cn(
                    "flex min-w-0 flex-col gap-1 rounded-lg border p-2 text-sm",
                    held ? "border-primary/50 bg-primary/5" : "border-dashed",
                  )}
                >
                  <span className="font-medium">
                    {t`Core ${core.index}`}{" "}
                    <span className="font-normal text-muted-foreground">
                      {t`(CPUs ${core.logical_cpus.join(", ")})`}
                    </span>
                  </span>
                  {held && core.server_id !== null ? (
                    <>
                      <Link
                        to="/admin/servers/$serverId"
                        params={{ serverId: core.server_id }}
                        className={cn(
                          serverLinkClass,
                          !names.has(core.server_id) && "font-mono text-xs break-all",
                        )}
                        translate={names.has(core.server_id) ? undefined : "no"}
                      >
                        {names.get(core.server_id) ?? core.server_id}
                      </Link>
                      <span className="text-xs text-muted-foreground">{role}</span>
                      {core.contention_acknowledged && (
                        // A sentence, not a state: a pill would wrap in the narrow tile.
                        <span
                          className="flex items-start gap-1.5 text-xs text-warning"
                          data-badge="contention-acknowledged"
                        >
                          <TriangleAlertIcon
                            aria-hidden="true"
                            className="mt-px size-3.5 shrink-0"
                          />
                          {t`Contention with unlimited CPU acknowledged`}
                        </span>
                      )}
                    </>
                  ) : (
                    <span className="text-xs text-muted-foreground">{t`Free`}</span>
                  )}
                </li>
              );
            })}
          </ul>
        </>
      )}
    </PreviewSection>
  );
}

function Migrations({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const phaseLabel = useMigrationPhaseLabel();
  const migrations = node.migrations ?? [];
  if (migrations.length === 0) return null;
  return (
    <PreviewSection title={t`Storage migrations`}>
      <ul className="flex flex-col divide-y">
        {migrations.map((migration) => {
          const error = problemCode(migration.error_type);
          const failed = migration.phase === "failed";
          const total = migration.bytes_total;
          return (
            <li
              key={migration.server_id}
              data-migration={migration.phase}
              className="flex flex-col gap-1.5 py-2 first:pt-0"
            >
              <span className="flex flex-wrap items-center gap-2">
                <Link
                  to="/admin/servers/$serverId"
                  params={{ serverId: migration.server_id }}
                  className={linkClass}
                >
                  {migration.server_id}
                </Link>
                <Pill tone={failed ? "bad" : migration.phase === "done" ? "good" : "busy"}>
                  {phaseLabel(migration.phase)}
                </Pill>
              </span>
              {!isMigrationFinished(migration) && (
                <Progress
                  label={t`Migration progress of ${migration.server_id}`}
                  permille={migration.progress_permille}
                />
              )}
              <span className="text-sm text-muted-foreground">
                {total !== null
                  ? t`${formatBytes(migration.bytes_done, i18n.locale)} of ${formatBytes(total, i18n.locale)}`
                  : t`${formatBytes(migration.bytes_done, i18n.locale)} copied`}
                {" · "}
                {formatDateTime(migration.updated_at, i18n.locale)}
              </span>
              {error !== undefined && (
                <span className="text-sm break-words text-destructive">
                  {problemMessage(i18n, error)}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </PreviewSection>
  );
}

/** The node's allocations and auto-allocation range live on their own page (SPEC-0005 AC-32). */
function NodeAllocationsLink({ node }: { node: Node }) {
  const { t } = useLingui();
  const range = node.auto_allocation ?? null;
  const from = range?.port_start;
  const to = range?.port_end;
  return (
    <PreviewSection title={t`Ports and allocations`}>
      <p className="text-sm text-muted-foreground" data-fact="auto-allocation">
        {range === null || !range.enabled ? (
          <Trans>Owners cannot add ports themselves on this node.</Trans>
        ) : (
          <Trans>
            Owners can add ports from {from} to {to}.
          </Trans>
        )}
      </p>
      <div>
        <Link
          to="/admin/nodes/$nodeId/allocations"
          params={{ nodeId: node.id }}
          className={buttonVariants({ variant: "outline", size: "lg" })}
        >
          <Trans>Manage allocations</Trans>
        </Link>
      </div>
    </PreviewSection>
  );
}

/**
 * Every server on this node from the admin list (SPEC-0005 D22). The badges of
 * SPEC-0004 D40 (unlimited) and D41 (restart required) are not part of the
 * list item, so each row reads its server once (root admins hold
 * server.details.read on every server, D15). Tombstones (forced deletions) are
 * not listed by the contract; see TASK-0045 Results.
 */
function NodeServers({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const query = useAllPages(useInfiniteQuery(adminServerListQueryOptions("", node.id)));
  const servers = query.data?.pages.flatMap((page) => page.data) ?? [];
  const active = servers.filter((server) => server.deletion_state === null);
  const deleting = servers.filter((server) => server.deletion_state !== null);
  return (
    <PreviewSection title={t`Servers on this node`}>
      {query.isPending ? (
        <Skeleton className="h-10 w-full" />
      ) : query.isError ? (
        <p className="text-sm text-destructive">
          {failureText(i18n, query.error, t`Servers could not be loaded.`)}
        </p>
      ) : servers.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          <Trans>There are no servers on this node.</Trans>
        </p>
      ) : (
        <>
          {active.length > 0 && (
            <ul className="flex flex-col divide-y" aria-label={t`Servers`}>
              {active.map((server) => (
                <NodeServerRow key={server.id} server={server} />
              ))}
            </ul>
          )}
          {deleting.length > 0 && (
            <section aria-labelledby={`${node.id}-deleting`} className="flex flex-col gap-2">
              <h3 id={`${node.id}-deleting`} className="font-medium">
                <Trans>Being deleted</Trans>
              </h3>
              <ul className="flex flex-col divide-y">
                {deleting.map((server) => (
                  <NodeServerRow key={server.id} server={server} />
                ))}
              </ul>
            </section>
          )}
        </>
      )}
    </PreviewSection>
  );
}

function NodeServerRow({ server }: { server: AdminServerListItem }) {
  const detail = useQuery({
    ...serverQueryOptions(server.id),
    refetchInterval: false,
    enabled: server.deletion_state === null,
  });
  const primary = server.primary_allocation;
  return (
    <li
      className="flex flex-col gap-x-4 gap-y-1 py-2 first:pt-0 last:pb-0 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between"
      data-server={server.id}
    >
      <Link
        to="/admin/servers/$serverId"
        params={{ serverId: server.id }}
        className={serverLinkClass}
      >
        {server.name}
      </Link>
      <span className="flex flex-wrap items-center gap-2">
        <RuntimeState state={server.runtime_state} />
        {primary !== null && (
          <Pill>
            <span translate="no" className="tabular-nums font-mono">
              {formatAddress(primary.ip, primary.port)}
            </span>
          </Pill>
        )}
        <SuspendedBadge suspended={server.suspended} />
        <DeletionBadge state={server.deletion_state} />
        {detail.data !== undefined && (
          <>
            <RestartRequiredBadge server={detail.data} />
            <UnlimitedBadges limits={detail.data.limits} />
          </>
        )}
      </span>
    </li>
  );
}
