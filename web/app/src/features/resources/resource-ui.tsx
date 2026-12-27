// Shared pieces of the SPEC-0004 resource views (TASK-0034): badges, labels and
// bars. Every value is rendered as text (T-B07); bars are decoration next to
// numbers that carry the same information.
import { useLingui } from "@lingui/react/macro";
import { TriangleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { type BadgeTone, badgeVariants } from "@/components/ui/badge";
import type { MigrationStatus, Server, ServerExit } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { cn } from "@/lib/utils";

export type Tone = "neutral" | "good" | "warn" | "bad" | "busy";

/** The resource tones on the shared badge tones (components/ui/badge.tsx). */
export const toneToBadge: Record<Tone, BadgeTone> = {
  neutral: "neutral",
  good: "success",
  warn: "warning",
  bad: "danger",
  busy: "info",
};

/** A small pill; long German text wraps instead of overflowing at 320 px. */
export function Pill({
  tone = "neutral",
  icon,
  children,
  className,
  ...rest
}: {
  tone?: Tone;
  icon?: ReactNode;
  children: ReactNode;
  className?: string;
} & Record<`data-${string}`, string>) {
  return (
    <span {...rest} className={cn(badgeVariants({ tone: toneToBadge[tone] }), className)}>
      {icon}
      <span className="min-w-0">{children}</span>
    </span>
  );
}

type RestartField = NonNullable<Server["restart_required_fields"]>[number];

export function useRestartFieldLabel() {
  const { t } = useLingui();
  return (field: RestartField): string => {
    switch (field) {
      case "memory":
        return t`RAM`;
      case "cpu":
        return t`CPU`;
      case "cpuset":
        return t`CPU cores`;
      case "jvm":
        return t`JVM settings`;
      case "io_weight":
        return t`IO weight`;
    }
  };
}

/** "Restart required" with the affected fields (D41, AC-53). */
export function RestartRequiredBadge({
  server,
}: {
  server: Pick<Server, "restart_required" | "restart_required_fields">;
}) {
  const { t } = useLingui();
  const fieldLabel = useRestartFieldLabel();
  if (server.restart_required !== true) return null;
  const fields = (server.restart_required_fields ?? []).map(fieldLabel).join(", ");
  return (
    <Pill
      tone="warn"
      data-badge="restart-required"
      icon={<TriangleAlertIcon aria-hidden="true" className="size-3 shrink-0" />}
    >
      {fields === "" ? t`Restart required` : t`Restart required: ${fields}`}
    </Pill>
  );
}

/** The unlimited warning badges (D40, § Behavior 16). */
export function UnlimitedBadges({ limits }: { limits: Server["limits"] }) {
  const { t } = useLingui();
  return (
    <>
      {limits.unlimited?.disk === true && (
        <Pill
          tone="warn"
          data-badge="unlimited-disk"
          icon={<TriangleAlertIcon aria-hidden="true" className="size-3 shrink-0" />}
        >
          {t`Unlimited disk — only the node reserve protects the host`}
        </Pill>
      )}
      {limits.unlimited?.cpu === true && (
        <Pill
          tone="warn"
          data-badge="unlimited-cpu"
          icon={<TriangleAlertIcon aria-hidden="true" className="size-3 shrink-0" />}
        >
          {t`Unlimited CPU — the server can use every shared core`}
        </Pill>
      )}
    </>
  );
}

/** "Stale" next to a sample older than 90 s (§ Behavior 12). */
export function StaleBadge({ sampledAt }: { sampledAt: string }) {
  const { t, i18n } = useLingui();
  const when = formatDateTime(sampledAt, i18n.locale);
  return (
    <Pill tone="warn" data-badge="stale">
      {t`Stale: last sample ${when}`}
    </Pill>
  );
}

export function useExitReasonLabel() {
  const { t } = useLingui();
  return (reason: ServerExit["reason"]): string => {
    switch (reason) {
      case "out_of_memory":
        return t`Out of memory`;
      case "exited":
        return t`The process exited`;
      case "stopped":
        return t`Stopped`;
      case "killed":
        return t`Killed after the stop timeout`;
      case "disk_quota_exceeded":
        return t`Stopped: disk limit exceeded`;
      case "disk_reserve_reached":
        return t`Stopped: the node's disk reserve was reached`;
      case "network_guard_failed":
        return t`Stopped: the network guard could not be verified`;
      case "port_conflict":
        return t`Stopped: the server held a port the node itself needs`;
    }
  };
}

export function useMigrationPhaseLabel() {
  const { t } = useLingui();
  return (phase: MigrationStatus["phase"]): string => {
    switch (phase) {
      case "detected":
        return t`Detected`;
      case "stopping":
        return t`Stopping the server`;
      case "source_mounted":
        return t`Old volume opened`;
      case "sized":
        return t`Size measured`;
      case "staged":
        return t`New directory prepared`;
      case "copying":
        return t`Copying files`;
      case "verifying":
        return t`Verifying the copy`;
      case "quiescing":
        return t`Pausing access`;
      case "exchanging":
        return t`Switching directories`;
      case "finalizing":
        return t`Finishing`;
      case "switched":
        return t`Switched`;
      case "awaiting_start":
        return t`Waiting for the next start`;
      case "removing_image":
        return t`Removing the old volume`;
      case "done":
        return t`Done`;
      case "failed":
        return t`Failed`;
    }
  };
}

/** A labelled progress bar (native `<progress>`, announced with its value). */
export function Progress({
  label,
  permille,
  dim,
}: {
  label: string;
  permille: number;
  /** The last known value of something that no longer reports. */
  dim?: boolean | undefined;
}) {
  const { i18n } = useLingui();
  const percent = new Intl.NumberFormat(i18n.locale, {
    style: "percent",
    maximumFractionDigits: 0,
  }).format(Math.min(1000, Math.max(0, permille)) / 1000);
  return (
    <div className="flex min-w-0 items-center gap-2">
      <progress
        aria-label={label}
        max={1000}
        value={Math.min(1000, Math.max(0, permille))}
        data-dim={dim === true ? "" : undefined}
        className="h-2 min-w-0 flex-1 overflow-hidden rounded-full bg-muted accent-primary [&::-moz-progress-bar]:bg-primary [&::-webkit-progress-bar]:bg-muted [&::-webkit-progress-value]:bg-primary data-dim:accent-muted-foreground data-dim:[&::-moz-progress-bar]:bg-foreground/25 data-dim:[&::-webkit-progress-value]:bg-foreground/25 forced-colors:border forced-colors:border-[CanvasText] forced-colors:bg-[Canvas] forced-colors:forced-color-adjust-none forced-colors:[&::-moz-progress-bar]:bg-[Highlight] forced-colors:[&::-webkit-progress-bar]:bg-[Canvas] forced-colors:[&::-webkit-progress-value]:bg-[Highlight]"
      />
      <span className="shrink-0 text-xs tabular-nums">{percent}</span>
    </div>
  );
}

/**
 * Used vs allocated vs allowed for one resource (D42, § Behavior 18). The
 * numbers are the content; the bar repeats them visually and is hidden from
 * assistive technology.
 */
export function AllocationBar({
  label,
  metric,
  used,
  allocated,
  allowed,
  total,
  format,
  over,
}: {
  label: string;
  /** The colour of what is measured, the same as in the meters and the charts. */
  metric: "memory" | "disk";
  used: number | null;
  allocated: number;
  allowed: number | null;
  total: number | null;
  format: (value: number) => string;
  over: boolean;
}) {
  const { t } = useLingui();
  const scale = Math.max(total ?? 0, allowed ?? 0, allocated, used ?? 0, 1);
  const pct = (value: number) => `${Math.min(100, (value / scale) * 100)}%`;
  const usedText = used !== null ? format(used) : t`unknown`;
  const allowedText = allowed !== null ? format(allowed) : t`unknown`;
  const exceeded = over || (allowed !== null && allocated > allowed);
  return (
    <div className="flex min-w-0 flex-col gap-1.5" data-allocation={label}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <span className="font-medium">{label}</span>
        {exceeded ? (
          <Pill tone="bad" data-badge="over-allowed">
            {t`Over the allowed allocation`}
          </Pill>
        ) : (
          allowed !== null && (
            <span className="text-sm font-medium tabular-nums" data-allocation-free="">
              {t`${format(Math.max(0, allowed - allocated))} free to allocate`}
            </span>
          )
        )}
      </div>
      <div
        aria-hidden="true"
        className="relative h-2.5 w-full overflow-hidden rounded-full bg-track forced-color-adjust-none"
      >
        <div
          className={cn(
            "absolute inset-y-0 start-0 rounded-full",
            exceeded
              ? "bg-destructive/50"
              : metric === "memory"
                ? "bg-chart-2/40"
                : "bg-chart-3/40",
          )}
          style={{ width: pct(allocated) }}
        />
        {used !== null && (
          <div
            className={cn(
              "absolute inset-y-0 start-0 rounded-full",
              metric === "memory" ? "bg-chart-2" : "bg-chart-3",
            )}
            style={{ width: pct(used) }}
          />
        )}
        {allowed !== null && (
          <div
            className="absolute inset-y-0 w-0.5 bg-foreground"
            style={{ insetInlineStart: `calc(${pct(allowed)} - 1px)` }}
          />
        )}
      </div>
      <p className="text-sm text-muted-foreground tabular-nums">
        {t`Used ${usedText} · allocated ${format(allocated)} · allowed ${allowedText}`}
        {total !== null && <> · {t`total ${format(total)}`}</>}
      </p>
    </div>
  );
}
