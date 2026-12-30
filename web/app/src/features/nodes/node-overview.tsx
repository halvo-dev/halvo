// The overview of a node (SPEC-0004 AC-34; TASK-0640 Q2): "is this node well,
// and is there room?". In this order: how busy it is (node-usage-panel.tsx),
// what the doctor found, what is allocated and which cores are taken, then what
// Docker uses on it and the diagnostics bundle (TASK-0596); the
// daemon's own report, the host facts and the browser's reachability test are
// technical details behind one disclosure. What needs a remedy is a notice
// above the tab (node-notices.tsx) and only named here.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { BoxIcon, TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useId } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Callout } from "@/components/ui/callout";
import { Card, CardContent } from "@/components/ui/card";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { TableFrame } from "@/components/ui/table";
import { Disclosure, DisclosureSummary } from "@/features/admin/admin-ui";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { softDiskQuota } from "@/features/nodes/disk-quota-warning";
import { useMayManageNode } from "@/features/nodes/node-access";
import { DetailGroup } from "@/features/nodes/node-detail-group";
import { NodeDiagnostics } from "@/features/nodes/node-diagnostics";
import { NodeDockerStorage } from "@/features/nodes/node-docker-storage";
import { FirewallCommands } from "@/features/nodes/node-firewall";
import { NodeIsolation } from "@/features/nodes/node-isolation";
import { DOCTOR_HINT } from "@/features/nodes/node-notices";
import { NodeReachability } from "@/features/nodes/node-reachability";
import { runsRootless } from "@/features/nodes/node-rootless";
import { NodeUsagePanel } from "@/features/nodes/node-usage-panel";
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
  StaleBadge,
  type Tone,
  useMigrationPhaseLabel,
} from "@/features/resources/resource-ui";
import { useAllPages } from "@/features/servers/server-queries";
import type { Node, NodeCheck } from "@/lib/api";
import { formatBytes, formatDateTime, formatMiB } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const linkClass =
  "rounded-sm font-mono text-xs break-all underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/** A host check as a map symbol: a warning is the half circle, a failure the crossed square. */
const checkMapState: Record<Tone, MapState> = {
  good: "running",
  warn: "starting",
  bad: "error",
  neutral: "offline",
  busy: "installing",
};

export function NodeOverview({ node }: { node: Node }) {
  const mayManage = useMayManageNode(node.id);
  return (
    <>
      <NodeUsagePanel node={node} />
      <Checks node={node} />
      <NodeIsolation node={node} />
      <UnknownContainers node={node} />
      <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
        <AllocationSection node={node} />
        <CoreMap node={node} />
      </div>
      <Migrations node={node} />
      {/* The bundle holds log lines of the node: only who may change the node reads it. */}
      <div className={cn("card-row grid min-w-0 gap-5", mayManage && "xl:grid-cols-2")}>
        <NodeDockerStorage key={node.id} node={node} />
        {mayManage && <NodeDiagnostics key={node.id} node={node} />}
      </div>
      <TechnicalDetails node={node} />
    </>
  );
}

/** What a check says. A finding with a notice at the top of the page only points to it. */
function useCheckText(node: Node) {
  const { t, i18n } = useLingui();
  const minimum = formatMiB(2048, i18n.locale);
  const rootless = runsRootless(node);
  return (check: NodeCheck): { name: string; detail: string } => {
    const ok = check.status === "ok";
    switch (check.id) {
      case "disk_quota":
        return {
          name: t`Disk quotas`,
          detail: ok
            ? t`Hard project quotas work on the server data filesystem.`
            : softDiskQuota(node)
              ? t`Quotas are not hard. See the warning at the top of the page.`
              : check.status === "warning"
                ? t`Quotas are not hard. Enable user namespace remapping, or put the server data on XFS with prjquota or ext4 with project quotas.`
                : t`The quota probe could not run, or its project ID is in use. Choose another --project-id-range.`,
        };
      case "docker_data_root":
        return {
          name: t`Docker data root`,
          detail: ok
            ? t`Images and containers do not share space with the server data.`
            : t`Docker's images share a filesystem with the system, or the node cannot tell where they are. Run halvod doctor on the node to see the directories.`,
        };
      case "userland_proxy":
        return {
          name: t`Docker userland proxy`,
          detail: ok
            ? t`The userland proxy is off.`
            : rootless
              ? t`The userland proxy is on, which slows down game traffic. Set "userland-proxy": false in the daemon.json of the rootless Docker. Run halvod doctor on the node to see where it is.`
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
            : (node.legacy_volume_count ?? 0) > 0
              ? t`Some servers still use an old loop volume. See the warning at the top of the page.`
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
            ? rootless
              ? t`No active ufw or firewalld blocks the daemon's ports. An active one also filters the game ports of a rootless Docker: allow the ports of your servers in it.`
              : t`No active ufw or firewalld blocks the daemon's ports. Game ports published by Docker bypass ufw.`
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
  const text = useCheckText(node);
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
                <CheckRow key={check.id} node={node} check={check} />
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
                  <CheckRow key={check.id} node={node} check={check} />
                ))}
              </ul>
            </Disclosure>
          )}
        </div>
      )}
    </PreviewSection>
  );
}

function CheckRow({ node, check }: { node: Node; check: NodeCheck }) {
  const { t } = useLingui();
  const { name, detail } = useCheckText(node)(check);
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
            metric="disk"
            used={allocation.disk_used_bytes}
            allocated={allocation.disk_allocated_bytes}
            allowed={allocation.disk_allowed_bytes}
            total={null}
            format={bytes}
            over={false}
          />
          <AllocationBar
            label={t`Memory`}
            metric="memory"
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

/** The free cores as small cells, the taken ones as rows with their server. */
function CoreMap({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const cores = node.cpu_cores;
  const free = cores !== null && cores !== undefined ? freeCores(node).length : 0;
  const reserved = node.settings?.reserved_shared_cores ?? 1;
  const dedicatable = Math.max(0, free - reserved);
  // Names of every server on the node (admin list, SPEC-0005 D22).
  const all = useAllPages(
    useInfiniteQuery({
      ...adminServerListQueryOptions("", node.id),
      enabled: canPerform(useCurrentUser(), "admin.servers.read", { nodeId: node.id }),
    }),
  );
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
            className="grid grid-cols-[repeat(auto-fill,minmax(5.25rem,1fr))] gap-1.5"
          >
            {/* What is taken comes first; within both groups the node's order. */}
            {cores
              .toSorted((a, b) => Number(a.server_id === null) - Number(b.server_id === null))
              .map((core) => {
                const cpus = core.logical_cpus.join(", ");
                if (core.server_id === null) {
                  return (
                    <li
                      key={core.index}
                      data-core={core.index}
                      className="flex min-w-0 flex-col rounded-md bg-muted px-2 py-1 text-xs leading-4"
                    >
                      <span className="font-medium">{t`Core ${core.index}`}</span>{" "}
                      <span className="break-words text-muted-foreground tabular-nums">
                        {t`(CPUs ${cpus})`}
                      </span>{" "}
                      <span className="sr-only">{t`Free`}</span>
                    </li>
                  );
                }
                const name = names.get(core.server_id);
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
                    className="col-span-full flex min-w-0 flex-wrap items-baseline gap-x-3 border-b pb-1.5 text-sm"
                  >
                    <span className="font-medium">
                      {t`Core ${core.index}`}{" "}
                      <span className="text-xs font-normal text-muted-foreground tabular-nums">
                        {t`(CPUs ${cpus})`}
                      </span>
                    </span>
                    <ServerLink
                      nodeId={node.id}
                      serverId={core.server_id}
                      name={name}
                      className={cn(
                        "min-h-6 min-w-0 rounded-sm font-medium [overflow-wrap:anywhere] pointer-coarse:min-h-11",
                        name === undefined && "font-mono text-xs break-all",
                      )}
                    />
                    <span className="text-xs text-muted-foreground">{role}</span>
                    {core.contention_acknowledged && (
                      // A sentence, not a state: a pill would wrap in the narrow card.
                      <span
                        className="flex w-full items-start gap-1.5 text-xs text-warning"
                        data-badge="contention-acknowledged"
                      >
                        <TriangleAlertIcon aria-hidden="true" className="mt-px size-3.5 shrink-0" />
                        {t`Contention with unlimited CPU acknowledged`}
                      </span>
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

/** A server by its name, else its ID; a link only for a viewer who may open it. */
function ServerLink({
  nodeId,
  serverId,
  name,
  className,
}: {
  nodeId: string;
  serverId: string;
  name?: string | undefined;
  className: string;
}) {
  const mayOpen = canPerform(useCurrentUser(), "admin.servers.read", { nodeId });
  const translate = name === undefined ? "no" : undefined;
  if (!mayOpen) {
    return (
      <span
        className={cn("inline-flex items-center", className, "text-foreground")}
        translate={translate}
      >
        {name ?? serverId}
      </span>
    );
  }
  return (
    <Link
      to="/admin/servers/$serverId"
      params={{ serverId }}
      className={cn(
        "inline-flex items-center text-primary underline-offset-4 hover:underline",
        className,
      )}
      translate={translate}
    >
      {name ?? serverId}
    </Link>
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
                <ServerLink nodeId={node.id} serverId={migration.server_id} className={linkClass} />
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

/**
 * What an admin looks up when something is wrong, not at a glance: the
 * daemon's report, the host, this browser's way to the node and the runtime.
 * Every warning that follows from these facts is a notice or a check above.
 */
function TechnicalDetails({ node }: { node: Node }) {
  const { t } = useLingui();
  const id = useId();
  return (
    <Card role="region" aria-labelledby={id} className="min-w-0 py-2.5" data-node-details="">
      <CardContent className="min-w-0">
        <details className="group/disclosure min-w-0">
          <DisclosureSummary className="w-full [&>svg]:mt-1.5">
            <span className="flex min-w-0 flex-wrap items-baseline gap-x-2.5 gap-y-0.5">
              <h2 id={id} className="text-section text-foreground">
                {t`Technical details`}
              </h2>
              <span className="text-[13px] font-normal">
                {t`Daemon report, host, reachability from this browser, runtime report`}
              </span>
            </span>
          </DisclosureSummary>
          <div className="mt-2 grid min-w-0 gap-x-10 gap-y-7 border-t pt-5 pb-2.5 xl:grid-cols-2">
            <div className="flex min-w-0 flex-col gap-7">
              <DaemonReport node={node} />
              <NodeReachability node={node} />
              <RuntimeReport node={node} />
            </div>
            <HostFacts node={node} />
          </div>
        </details>
      </CardContent>
    </Card>
  );
}

function DaemonReport({ node, now }: { node: Node; now?: number }) {
  const { t, i18n } = useLingui();
  const usage = node.usage;
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  return (
    <DetailGroup title={t`Daemon report`}>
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
        </>
      )}
    </DetailGroup>
  );
}

function HostFacts({ node }: { node: Node }) {
  const { t } = useLingui();
  const unknown = t`Unknown until the daemon connects`;
  const yesNo = (value: boolean | null | undefined, yes: string, no: string) =>
    value === null || value === undefined ? unknown : value ? yes : no;
  const mode = node.disk_quota_mode;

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
    <DetailGroup title={t`Host`}>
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
        {node.docker_mode !== null && node.docker_mode !== undefined && (
          <Fact label={t`Docker`}>
            {runsRootless(node) ? t`Runs without root rights (rootless)` : t`Runs as root`}
          </Fact>
        )}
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
            t`Shares the filesystem with the system`,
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
    </DetailGroup>
  );
}

/** D2, D37, D49, D59: what the node reported about itself. */
function RuntimeReport({ node }: { node: Node }) {
  const { t } = useLingui();
  const orphans = node.orphan_containers;
  const yesNo = (value: boolean | null | undefined) =>
    value === true ? t`Yes` : value === false ? t`No` : t`Not reported yet`;
  return (
    <DetailGroup title={t`Runtime report`}>
      <Facts>
        <Fact label={t`Remote settings`}>
          {node.remote_settings_disabled === true
            ? t`Turned off on the node (--no-remote-settings)`
            : node.remote_settings_disabled === false
              ? t`Accepted from the panel`
              : t`Not reported yet`}
        </Fact>
        <Fact label={t`IO weight supported`}>
          {node.io_weight_supported === false
            ? t`No: IO weight not supported on this node`
            : yesNo(node.io_weight_supported)}
        </Fact>
        <Fact label={t`Unknown Halvo containers`}>
          {orphans === null || orphans === undefined ? (
            <span data-orphans="">
              <Trans>The node has not reported its containers yet.</Trans>
            </span>
          ) : orphans.length === 0 ? (
            <span data-orphans={0}>
              <Trans>None. Every container with Halvo labels belongs to a known server.</Trans>
            </span>
          ) : (
            <Plural
              value={orphans.length}
              one="# container, listed in the notice above"
              other="# containers, listed in the notice above"
            />
          )}
        </Fact>
      </Facts>
    </DetailGroup>
  );
}

/**
 * D7: containers with Halvo labels the node knows no server for. Someone has to
 * look at them, so they are a notice of the overview and not a technical detail.
 */
function UnknownContainers({ node }: { node: Node }) {
  const { t } = useLingui();
  const orphans = node.orphan_containers ?? [];
  if (orphans.length === 0) return null;
  return (
    <Callout
      variant="warning"
      data-orphans={orphans.length}
      icon={<BoxIcon aria-hidden="true" />}
      title={
        <Plural
          value={orphans.length}
          one="# unknown Halvo container on this node"
          other="# unknown Halvo containers on this node"
        />
      }
      description={
        <Trans>
          These containers carry Halvo labels, but the node knows no server for them. Halvo never
          stops or deletes them; check them on the node, for example with docker ps.
        </Trans>
      }
      detailsLabel={<Trans>Show the containers</Trans>}
      details={
        <TableFrame aria-label={t`Unknown Halvo containers`} className="w-full">
          <table className="w-full min-w-md border-collapse text-sm">
            <caption className="sr-only">{t`Unknown Halvo containers`}</caption>
            <thead>
              <tr className="border-b text-start text-muted-foreground">
                <th scope="col" className="px-3 py-2 font-medium">
                  {t`Container`}
                </th>
                <th scope="col" className="px-3 py-2 font-medium">
                  {t`Name`}
                </th>
                <th scope="col" className="px-3 py-2 font-medium">
                  {t`Server label`}
                </th>
              </tr>
            </thead>
            <tbody>
              {orphans.map((orphan) => (
                <tr key={orphan.container_id} className="border-b last:border-b-0">
                  <td className="px-3 py-2 font-mono text-xs break-all">
                    {orphan.container_id.slice(0, 12)}
                  </td>
                  <td className="px-3 py-2 break-all">{orphan.name}</td>
                  <td className="px-3 py-2 font-mono text-xs break-all">{orphan.server_id}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableFrame>
      }
    />
  );
}
