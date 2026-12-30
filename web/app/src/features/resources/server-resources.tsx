// The resource part of the server page (SPEC-0004 AC-35, AC-53; TASK-0034):
// limits with the heap from the API, the latest resource sample, the last exit,
// the effective command line and the bridge address. Owners and admins see it
// (server.details.read); everything from the daemon is rendered as text (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon, HistoryIcon, LoaderCircleIcon, TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useSyncExternalStore } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { CopyButton } from "@/components/ui/copy-button";
import { Argv, Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import {
  argvToLine,
  differs,
  formatNumber,
  formatPercent,
  isStale,
  mibToBytes,
  problemCode,
} from "@/features/resources/resource-model";
import {
  Pill,
  Progress,
  RestartRequiredBadge,
  StaleBadge,
  UnlimitedBadges,
  useExitReasonLabel,
  useMigrationPhaseLabel,
} from "@/features/resources/resource-ui";
import { useCrashDecisionLabel } from "@/features/servers/runtime-notices";
import { restartOutcome } from "@/features/servers/server-overview-model";
import type { Server, ServerResources } from "@/lib/api";
import {
  formatBytes,
  formatDateTime,
  formatListTime,
  getMinute,
  subscribeMinute,
} from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** Throttled share from which the page says "the server reached its CPU limit". */
const THROTTLED_HINT_PERCENT = 1;
/** Node CPU pressure (some avg10) from which the page says "the node is busy". */
const PRESSURE_HINT_PERCENT = 10;

/** Desired limits, CPU mode and what the running container applied (D54, D74). */
export function ServerLimitFacts({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const mib = (value: number) => formatBytes(mibToBytes(value), i18n.locale);
  const { limits } = server;
  const applied = server.applied_resources;
  const heap = server.heap_mib;
  const ram = mib(limits.memory_mib);
  const cpu = server.cpu;
  const appliedLine = (value: string) => (
    <span className="block text-muted-foreground">{t`Running with ${value}`}</span>
  );

  return (
    <Facts>
      <Fact label={t`RAM (container)`}>
        {heap !== undefined ? t`RAM ${ram} · heap ${mib(heap)}` : ram}
        {differs(limits.memory_mib, applied?.memory_mib) &&
          appliedLine(mib(applied?.memory_mib ?? 0))}
      </Fact>
      <Fact label={t`CPU limit`}>
        {limits.unlimited?.cpu === true
          ? t`Unlimited (weight ${formatNumber(limits.cpu_percent, i18n.locale)})`
          : formatPercent(limits.cpu_percent, i18n.locale, 0)}
        {cpu?.mode === "dedicated" && (
          <span className="block">
            {t`Dedicated cores: ${formatNumber(cpu.dedicated_cores ?? 0, i18n.locale)}`}
            {cpu.core_indexes.length > 0 && <> ({cpu.core_indexes.join(", ")})</>}
          </span>
        )}
        {applied !== undefined &&
          applied.container !== null &&
          (differs(limits.cpu_percent, applied.cpu_percent) ||
            (cpu !== undefined && applied.cpu_mode !== cpu.mode)) &&
          appliedLine(
            applied.cpu_mode === "dedicated"
              ? t`dedicated cores, CPUs ${applied.cpuset.join(", ")}`
              : applied.unlimited_cpu
                ? t`unlimited CPU`
                : formatPercent(applied.cpu_percent ?? 0, i18n.locale, 0),
          )}
      </Fact>
      <Fact label={t`Disk limit`}>
        {limits.unlimited?.disk === true ? t`Unlimited` : mib(limits.disk_mib)}
        {applied !== undefined &&
          (differs(limits.disk_mib, applied.disk_mib) ||
            applied.unlimited_disk !== (limits.unlimited?.disk === true)) &&
          appliedLine(applied.unlimited_disk ? t`unlimited disk` : mib(applied.disk_mib ?? 0))}
      </Fact>
    </Facts>
  );
}

/** Pending, uncertain, failed or drifted resource update, quota repair and migration (AC-53). */
export function ResourceStatus({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const phaseLabel = useMigrationPhaseLabel();
  const update = server.pending_resource_update;
  const updateError = problemCode(update?.error_type);
  const migration = server.storage_migration;
  const migrationError = problemCode(migration?.error_type);
  const items: ReactNode[] = [];

  if (update?.state === "pending") {
    items.push(
      <p key="pending" role="status" className="flex items-center gap-2 text-sm">
        <LoaderCircleIcon
          aria-hidden="true"
          className="size-4 animate-spin motion-reduce:animate-none"
        />
        <Trans>Applying the new resources on the node…</Trans>
      </p>,
    );
  } else if (update?.state === "uncertain") {
    items.push(
      <p key="uncertain" role="status" className="flex items-center gap-2 text-sm">
        <LoaderCircleIcon
          aria-hidden="true"
          className="size-4 animate-spin motion-reduce:animate-none"
        />
        <Trans>
          The node has not confirmed the resource change yet. It is settled when the node reports
          back; until then no other change is possible.
        </Trans>
      </p>,
    );
  } else if (update?.state === "failed") {
    items.push(
      <Alert key="failed" variant="destructive">
        <CircleAlert />
        <AlertTitle>
          <Trans>The last resource change failed</Trans>
        </AlertTitle>
        <AlertDescription>
          {updateError !== undefined
            ? problemMessage(i18n, updateError)
            : t`The node did not apply the change.`}{" "}
          <Trans>The server keeps its previous values.</Trans>
        </AlertDescription>
      </Alert>,
    );
  } else if (update?.state === "drift") {
    // SPEC-0004 D87: the node confirmed the change after it had been given up.
    items.push(
      <Alert key="drift" variant="destructive">
        <CircleAlert />
        <AlertTitle>
          <Trans>The last resource change does not fit on the node</Trans>
        </AlertTitle>
        <AlertDescription className="flex flex-col gap-2">
          <span>
            {updateError !== undefined && <>{problemMessage(i18n, updateError)} </>}
            <Trans>
              The node confirmed the change too late, when the resources for it were no longer
              reserved.
            </Trans>
          </span>
          <span>
            <Trans>
              If the server is running, it keeps the new values until its next start. Then it gets
              the limits shown here. A new change resolves this: one with lower values, or the same
              one again once the node has enough free resources.
            </Trans>
          </span>
        </AlertDescription>
      </Alert>,
    );
  }
  if (server.quota_repair_pending === true) {
    items.push(
      <Alert key="repair">
        <CircleAlert />
        <AlertDescription>
          <Trans>
            The disk quota of this server differs from its limit. It is repaired at the next stop
            and start.
          </Trans>
        </AlertDescription>
      </Alert>,
    );
  }
  if (migration !== null && migration !== undefined) {
    const failed = migration.phase === "failed";
    items.push(
      <Alert key="migration" variant={failed ? "destructive" : "default"}>
        <CircleAlert />
        <AlertTitle>
          {failed ? (
            <Trans>Moving the storage failed</Trans>
          ) : (
            <Trans>The storage is being moved to the new layout</Trans>
          )}
        </AlertTitle>
        <AlertDescription className="flex flex-col gap-2">
          <span>{phaseLabel(migration.phase)}</span>
          {!failed && (
            <Progress
              label={t`Storage migration progress`}
              permille={migration.progress_permille}
            />
          )}
          {migrationError !== undefined && <span>{problemMessage(i18n, migrationError)}</span>}
        </AlertDescription>
      </Alert>,
    );
  }
  if (items.length === 0) return null;
  return <div className="flex flex-col gap-3">{items}</div>;
}

function CircleAlert() {
  return <TriangleAlertIcon aria-hidden="true" />;
}

function SampleFacts({
  sample,
  nodePressure,
  unlimitedDisk,
}: {
  sample: ServerResources;
  nodePressure: number | undefined;
  unlimitedDisk: boolean;
}) {
  const { t, i18n } = useLingui();
  const bytes = (value: number) => formatBytes(value, i18n.locale);
  const throttled = sample.cpu_throttled_percent >= THROTTLED_HINT_PERCENT;
  const busy = nodePressure !== undefined && nodePressure >= PRESSURE_HINT_PERCENT;
  const usedDisk = sample.disk_used_bytes;
  const diskState = sample.disk_state;
  const measured =
    sample.disk_measured_at !== null ? formatDateTime(sample.disk_measured_at, i18n.locale) : null;

  return (
    <Facts>
      <Fact label={t`CPU usage`}>
        {formatPercent(sample.cpu_usage_percent, i18n.locale)}{" "}
        <span className="text-muted-foreground">{t`(100 % = one core)`}</span>
      </Fact>
      <Fact label={t`CPU throttled`}>
        {t`${formatPercent(sample.cpu_throttled_percent, i18n.locale)} of periods (${formatNumber(sample.cpu_throttled_ms, i18n.locale)} ms)`}
        <span className={throttled ? "block font-medium" : "block text-muted-foreground"}>
          {throttled
            ? t`The server reached its CPU limit.`
            : t`A high throttled share means the server reached its CPU limit.`}
        </span>
        <span className={busy ? "block font-medium" : "block text-muted-foreground"}>
          {busy
            ? t`The node is busy (CPU pressure ${formatPercent(nodePressure ?? 0, i18n.locale)}).`
            : t`If the server is slow without being throttled, the node is busy.`}
        </span>
      </Fact>
      <Fact label={t`CPU burst`}>
        {sample.cpu_burst === "enabled"
          ? t`Enabled`
          : sample.cpu_burst === "disabled"
            ? t`Disabled on this node`
            : t`Not supported by the node's kernel`}
      </Fact>
      <Fact label={t`Memory`}>
        {t`${bytes(sample.memory_bytes)} of ${bytes(sample.memory_limit_bytes)}`}
      </Fact>
      <Fact label={t`Out-of-memory kills`}>
        <span data-oom={sample.oom_kills}>
          {sample.oom_kills === 0
            ? t`None since the start`
            : t`${formatNumber(sample.oom_kills, i18n.locale)} since the start`}
        </span>
      </Fact>
      <Fact label={t`Disk`}>
        <span className="flex flex-wrap items-center gap-2">
          <span>
            {usedDisk === null
              ? t`Usage not measured yet`
              : unlimitedDisk
                ? t`${bytes(usedDisk)} (no limit)`
                : t`${bytes(usedDisk)} of ${bytes(sample.disk_quota_bytes)}`}
          </span>
          <Pill
            tone={
              diskState === "ok"
                ? "good"
                : diskState === "unknown"
                  ? "neutral"
                  : diskState === "warning"
                    ? "warn"
                    : "bad"
            }
            data-disk-state={diskState}
          >
            {diskState === "ok"
              ? t`OK`
              : diskState === "warning"
                ? t`Almost full`
                : diskState === "exceeded"
                  ? t`Limit reached`
                  : t`Unknown`}
          </Pill>
        </span>
        {measured !== null && (
          <span className="block text-muted-foreground">
            {sample.disk_source === "scan"
              ? t`Measured by a scan at ${measured}`
              : t`From the kernel quota at ${measured}`}
          </span>
        )}
      </Fact>
    </Facts>
  );
}

/** Anchor of the resources section on the server page. */
export const RESOURCES_ANCHOR = "server-resources";

function openDiagnostics() {
  const target = document.getElementById(RESOURCES_ANCHOR);
  if (target instanceof HTMLDetailsElement) target.open = true;
}

/** A change that is open or did not apply, a repair, a migration: the diagnostics start open. */
function hasOpenResourceWork(server: Server): boolean {
  const update = server.pending_resource_update?.state;
  return (
    update === "pending" ||
    update === "uncertain" ||
    update === "failed" ||
    update === "drift" ||
    server.quota_repair_pending === true ||
    (server.storage_migration !== null && server.storage_migration !== undefined)
  );
}

/**
 * TASK-0292 (P-02): the resource facts (limits, the last sample, throttling,
 * the last exit, the effective command line with JVM flags, heap and CPUs,
 * the bridge address) as one "Diagnostics" disclosure under the overview. A
 * native <details>, so find-in-page and the #server-resources link open it.
 */
export function ServerDiagnostics({ server }: { server: Server }) {
  const { t } = useLingui();
  return (
    <details
      id={RESOURCES_ANCHOR}
      open={hasOpenResourceWork(server) || undefined}
      className="group min-w-0 scroll-mt-4 rounded-xl border bg-panel"
      data-diagnostics=""
    >
      <summary className="flex cursor-pointer list-none flex-wrap items-baseline gap-x-3 gap-y-1 rounded-xl px-4 py-2.5 hover:bg-accent/40 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <span className="flex items-center gap-1.5 text-section">
          <ChevronRightIcon
            aria-hidden="true"
            className="size-4 transition-transform group-open:rotate-90 motion-reduce:transition-none"
          />
          {t`Diagnostics`}
        </span>
        <span className="text-sm text-muted-foreground">
          <Trans>Limits, last sample, last exit, command line and JVM, bridge address</Trans>
        </span>
      </summary>
      <div className="border-t">
        <ServerResourcesSection
          server={server}
          className="rounded-none border-0 bg-transparent shadow-none"
        />
      </div>
    </details>
  );
}

/**
 * The one line about the past above the console: the newest recorded exit or
 * crash, calmer than a current problem. An exit code alone never makes a
 * crash; only the node's own crash report does. What became of an automatic
 * restart follows restartOutcome.
 */
export function LastExitSummary({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const exitLabel = useExitReasonLabel();
  const crashLabel = useCrashDecisionLabel();
  const user = useCurrentUser();
  // The labels move on ("5 min. ago") while the page stays open.
  useSyncExternalStore(subscribeMinute, getMinute);
  const exit = server.last_exit ?? undefined;
  const crash = server.last_crash ?? undefined;
  if (exit === undefined && crash === undefined) return null;
  const showCrash =
    crash !== undefined &&
    (exit === undefined ||
      Date.parse(crash.at) >= Date.parse(exit.occurred_at) ||
      (exit.reason !== "stopped" &&
        exit.reason !== "killed" &&
        exit.exit_code === crash.exit_code &&
        Math.abs(Date.parse(crash.at) - Date.parse(exit.occurred_at)) < 1000));
  // A normal stop or a kill after a crash is the newest event; the crash stays
  // below it, since not everyone may read the activity log.
  const earlierCrash = showCrash ? undefined : crash;
  const exitCodeText = (code: number) => t`Exit code ${code}`;
  const when = showCrash ? crash.at : exit?.occurred_at;
  const code = showCrash ? crash.exit_code : exit?.exit_code;
  const outcome =
    showCrash && crash.decision === "restarted" ? restartOutcome(server, crash.at) : undefined;
  const time = (iso: string) => (
    <time dateTime={iso} title={formatDateTime(iso, i18n.locale)} className="whitespace-nowrap">
      {formatListTime(iso, i18n.locale, Date.now())}
    </time>
  );
  const reason = exit !== undefined ? exitLabel(exit.reason) : "";
  const event = !showCrash
    ? t`Last exit: ${reason}`
    : crash.oom
      ? t`Last crash: out of memory`
      : t`Last crash`;
  return (
    // Below sm the links take a line of their own under the text.
    <div className="rounded-lg border bg-panel px-3 py-2 text-sm sm:px-4" data-exit-history="">
      <p
        className="flex min-w-0 flex-wrap items-start gap-x-2.5 gap-y-1 [overflow-wrap:anywhere] sm:flex-nowrap sm:pointer-coarse:items-center"
        data-last-exit={exit?.reason}
        data-last-crash={showCrash ? crash.decision : undefined}
      >
        <HistoryIcon
          aria-hidden="true"
          className="mt-1 size-4 sm:pointer-coarse:mt-0 shrink-0 text-muted-foreground"
        />
        <span className="min-w-0 flex-1 py-0.5">
          {outcome !== undefined && outcome.kind !== "scheduled" && (
            <>
              {outcome.kind === "restarted" ? t`Restarted automatically` : t`Started again`}{" "}
              {time(outcome.startedAt)}
              {" · "}
            </>
          )}
          {event}
          {when !== undefined && (
            <>
              {/* "Last crash 6 min. ago", but "Last exit: Out of memory · Nov 23". */}
              {showCrash && !crash.oom ? " " : " · "}
              {time(when)}
            </>
          )}
          {code != null && (
            <>
              {" · "}
              {exitCodeText(code)}
            </>
          )}
          {showCrash && (outcome === undefined || outcome.kind === "scheduled") && (
            <>
              {" · "}
              {crashLabel(crash.decision)}
            </>
          )}
        </span>
        <span className="flex shrink-0 flex-wrap items-center gap-x-4 max-sm:basis-full max-sm:ps-[26px]">
          <a
            href={`#${RESOURCES_ANCHOR}`}
            onClick={openDiagnostics}
            className={cn(historyLinkClass, "font-medium text-primary")}
          >
            <span aria-hidden="true">
              <Trans>Details</Trans>
            </span>
            <span className="sr-only">
              <Trans>Details under Resources</Trans>
            </span>
          </a>
          {crash !== undefined && canPerform(user, "server.activity.read", server) && (
            <Link
              to="/servers/$serverId/activity"
              params={{ serverId: server.id }}
              search={{ event: "server:crashed" }}
              className={cn(historyLinkClass, "text-muted-foreground hover:text-foreground")}
            >
              <Trans>Crash history</Trans>
            </Link>
          )}
        </span>
      </p>
      {earlierCrash !== undefined && (
        <p
          className="ps-[26px] pb-0.5 text-[13px] text-muted-foreground [overflow-wrap:anywhere]"
          data-last-crash={earlierCrash.decision}
        >
          {earlierCrash.oom ? t`Last crash: out of memory` : t`Last crash`}
          {earlierCrash.oom ? " · " : " "}
          {time(earlierCrash.at)}
          {" · "}
          {exitCodeText(earlierCrash.exit_code)}
          {" · "}
          {/* It has run since, so its restart is no longer a plan. */}
          {earlierCrash.decision === "restarted"
            ? t`an automatic restart was scheduled`
            : crashLabel(earlierCrash.decision)}
        </p>
      )}
    </div>
  );
}

const historyLinkClass =
  "inline-flex min-h-6 shrink-0 items-center rounded-sm underline-offset-4 hover:underline pointer-coarse:min-h-11";

/** The whole resources section of the server page. */
export function ServerResourcesSection({
  server,
  now,
  className,
}: {
  server: Server;
  now?: number;
  className?: string;
}) {
  const { t, i18n } = useLingui();
  const argvLimit = formatBytes(16 * 1024, i18n.locale);
  const user = useCurrentUser();
  const exitLabel = useExitReasonLabel();
  const isNodeAdmin = canPerform(user, "admin.nodes.manage", server);
  // Node CPU pressure is an admin fact (Node, admin.nodes.manage); owners get the static hint.
  const node = useQuery({ ...nodeQueryOptions(server.node_id), enabled: isNodeAdmin });
  const sample = server.resources;
  const exit = server.last_exit;
  const startup = server.effective_startup;
  const at = now ?? Date.now();
  const stale = sample !== null && sample !== undefined && isStale(sample.sampled_at, at);

  return (
    <PreviewSection title={t`Resources`} {...(className !== undefined ? { className } : {})}>
      <div className="flex flex-wrap gap-2">
        <RestartRequiredBadge server={server} />
        <UnlimitedBadges limits={server.limits} />
      </div>
      <ResourceStatus server={server} />
      <ServerLimitFacts server={server} />

      <section aria-labelledby={`${server.id}-usage`} className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <h3 id={`${server.id}-usage`} className="font-medium">
            <Trans>Current usage</Trans>
          </h3>
          {stale && sample !== null && sample !== undefined && (
            <StaleBadge sampledAt={sample.sampled_at} />
          )}
        </div>
        {sample === null || sample === undefined ? (
          <p className="text-sm text-muted-foreground">
            {server.runtime_state === "running" || server.runtime_state === "starting" ? (
              <Trans>No sample yet. Values appear about 30 seconds after the start.</Trans>
            ) : (
              <Trans>No current values: the server is not running.</Trans>
            )}
          </p>
        ) : (
          <SampleFacts
            sample={sample}
            nodePressure={node.data?.usage?.cpu_pressure_avg10 ?? undefined}
            unlimitedDisk={server.limits.unlimited?.disk === true}
          />
        )}
      </section>

      <section aria-labelledby={`${server.id}-exit`} className="flex flex-col gap-2">
        <h3 id={`${server.id}-exit`} className="font-medium">
          <Trans>Last exit</Trans>
        </h3>
        {exit === null || exit === undefined ? (
          <p className="text-sm text-muted-foreground">
            <Trans>The server has not exited since it was created.</Trans>
          </p>
        ) : (
          <Facts>
            <Fact label={t`Reason`}>
              <span
                data-exit-reason={exit.reason}
                className={
                  exit.reason === "out_of_memory" ? "font-medium text-destructive" : undefined
                }
              >
                {exitLabel(exit.reason)}
              </span>
              {exit.reason === "out_of_memory" && (
                <span className="block text-muted-foreground">
                  <Trans>
                    The server used all of its RAM and the kernel stopped it. Give it more RAM; the
                    heap grows with it.
                  </Trans>
                </span>
              )}
            </Fact>
            <Fact label={t`Exit code`}>{exit.exit_code ?? "–"}</Fact>
            <Fact label={t`At`}>{formatDateTime(exit.occurred_at, i18n.locale)}</Fact>
          </Facts>
        )}
      </section>

      <section aria-labelledby={`${server.id}-startup`} className="flex min-w-0 flex-col gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 id={`${server.id}-startup`} className="font-medium">
            <Trans>Effective command line</Trans>
          </h3>
          {startup !== null && startup !== undefined && (
            <CopyButton value={argvToLine(startup.argv)} label={t`Copy the command line`} />
          )}
        </div>
        {startup === null || startup === undefined ? (
          <p className="text-sm text-muted-foreground">
            <Trans>Shown after the first successful start.</Trans>
          </p>
        ) : (
          <>
            <Argv argv={startup.argv} />
            {startup.argv_truncated && (
              <p className="text-sm text-muted-foreground">
                <Trans>The command line was cut off at {argvLimit}.</Trans>
              </p>
            )}
            <p className="text-sm text-muted-foreground">
              <Trans>Hidden variable values are replaced by [redacted].</Trans>
            </p>
            <Facts>
              {startup.jvm !== null && (
                <>
                  <Fact label={t`JVM profile`}>
                    {startup.jvm.profile ?? t`Off (only the extra flags)`}
                  </Fact>
                  <Fact label={t`Heap`}>
                    {formatBytes(mibToBytes(startup.jvm.heap_mib), i18n.locale)}
                  </Fact>
                  <Fact label={t`Processors seen by Java`}>
                    {formatNumber(startup.jvm.active_processor_count, i18n.locale)}
                  </Fact>
                  <Fact label={t`Transparent huge pages`}>
                    {startup.jvm.transparent_huge_pages ? t`Used` : t`Not used`}
                  </Fact>
                  <Fact label={t`Java version`}>{startup.jvm.java_major}</Fact>
                </>
              )}
              <Fact label={t`CPUs`}>
                {startup.cpuset.length > 0 ? startup.cpuset.join(", ") : t`All shared CPUs`}
              </Fact>
              <Fact label={t`Started`}>{formatDateTime(startup.observed_at, i18n.locale)}</Fact>
            </Facts>
          </>
        )}
      </section>

      <section aria-labelledby={`${server.id}-bridge`} className="flex min-w-0 flex-col gap-2">
        <h3 id={`${server.id}-bridge`} className="font-medium">
          <Trans>Bridge address</Trans>
        </h3>
        {server.bridge_address === null || server.bridge_address === undefined ? (
          <p className="text-sm text-muted-foreground">
            <Trans>Not available yet.</Trans>
          </p>
        ) : (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <code
              translate="no"
              className="min-w-0 rounded-md border bg-muted px-1.5 py-0.5 font-mono text-xs break-all"
            >
              {server.bridge_address}
            </code>
            <CopyButton value={server.bridge_address} label={t`Copy the bridge address`} />
          </div>
        )}
        <p className="text-sm text-muted-foreground">
          <Trans>
            Works only from other servers on the same node, for example as a Velocity backend.
          </Trans>
        </p>
      </section>
    </PreviewSection>
  );
}
