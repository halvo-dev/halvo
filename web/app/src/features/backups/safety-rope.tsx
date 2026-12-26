// SPEC-0015 D38/D39 (TASK-0456, W6 "Sicherungsseil"): the pieces of the
// restore dialog — the route from now back to the backup's waymark, the
// preselected safety rope, and "what changes" from the node's comparison —
// plus the outcome notice of a safety restore on the backups page. Every
// name from the node is display-only text (T-B07).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ChevronRightIcon, CircleCheckIcon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import {
  createContext,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useState,
  useSyncExternalStore,
} from "react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Skeleton } from "@/components/ui/skeleton";
import { formatAdminBackupTime } from "@/features/backups/admin-backups-model";
import { errorCode } from "@/features/backups/backup-model";
import {
  type BackupComparison,
  type BackupComparisonResult,
  changedRows,
  comparisonKey,
  comparisonQueryOptions,
  dismissedRestore,
  dismissRestore,
  isFeatureUnavailable,
  isUnchanged,
  type RestoreMode,
  type Rope,
  type SafetyOutcome,
  spanBetween,
} from "@/features/backups/safety-rope-model";
import { checkboxClass } from "@/features/eggs/form-fields";
import { api, type Backup, type Server, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import {
  formatBytes,
  formatDateTime,
  getDisplayTimeZone,
  getMinute,
  getUnitSystem,
  subscribeDisplayTimeZone,
  subscribeMinute,
  subscribeUnitSystem,
} from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";
import { cn } from "@/lib/utils";

const TABBABLE =
  'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"])';

/** The controls Tab visits in order: one radio per group (the checked one), no focus guards. */
function tabStops(container: HTMLElement): HTMLElement[] {
  const seen = new Set<string>();
  return Array.from(container.querySelectorAll<HTMLElement>(TABBABLE)).filter((element) => {
    if (element.hasAttribute("data-base-ui-focus-guard")) return false;
    if (element.closest("[hidden], [inert]") !== null) return false;
    if (element.getClientRects().length === 0) return false;
    if (element instanceof HTMLInputElement && element.type === "radio" && element.name !== "") {
      const group = container.querySelectorAll<HTMLInputElement>(
        `input[type="radio"][name="${CSS.escape(element.name)}"]`,
      );
      const checked = Array.from(group).find((radio) => radio.checked) ?? group[0];
      if (element !== checked || seen.has(element.name)) return false;
      seen.add(element.name);
    }
    return true;
  });
}

/**
 * Review B3: wraps Tab at the dialog's ends synchronously. Base UI's focus
 * guards move focus back a frame later, so fast consecutive Tabs (a held key)
 * could step from the guard into the page behind the modal.
 */
export function wrapTab(event: KeyboardEvent<HTMLElement>): void {
  if (event.key !== "Tab" || event.altKey || event.ctrlKey || event.metaKey) return;
  const stops = tabStops(event.currentTarget);
  const first = stops[0];
  const last = stops[stops.length - 1];
  if (first === undefined || last === undefined) return;
  const active = document.activeElement;
  if (event.shiftKey && (active === first || active === event.currentTarget)) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && active === last) {
    event.preventDefault();
    first.focus();
  }
}

/**
 * TASK-0456 review B2/B4: what every restore dialog of one server's backups
 * page shares — a guard so only one restore start is in flight per server,
 * and the page's status line that a start reports to and focuses.
 */
export interface RestoreFlow {
  statusRef: RefObject<HTMLParagraphElement | null>;
  inFlight: { current: boolean };
  announce: (message: string) => void;
}

export const RestoreFlowContext = createContext<RestoreFlow>({
  statusRef: { current: null },
  inFlight: { current: false },
  announce: () => {},
});

function useClock() {
  const now = useSyncExternalStore(subscribeMinute, getMinute);
  const timeZone = useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone);
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  return { now, timeZone, units };
}

/** "Mo., 23.11.2026, 09:00": the waymark's date with its weekday. */
function waymarkDate(iso: string, locale: string, timeZone: string | undefined): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    weekday: "short",
    day: "2-digit",
    month: "2-digit",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}

/** Whether a moment falls on the same calendar day as `now` in the display time zone. */
function sameDay(iso: string, now: number, timeZone: string | undefined): boolean {
  const day = new Intl.DateTimeFormat("en-CA", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    ...(timeZone !== undefined ? { timeZone } : {}),
  });
  return day.format(new Date(iso)) === day.format(now);
}

/** "12 Tage" / "3 Stunden" between two moments. */
function spanText(from: number, to: number, locale: string): string {
  const span = spanBetween(from, to);
  return new Intl.NumberFormat(locale, {
    style: "unit",
    unit: span.unit,
    unitDisplay: "long",
  }).format(span.value);
}

/** "vor 12 Tagen": the waymark's age. */
function ageText(from: number, to: number, locale: string): string {
  const span = spanBetween(from, to);
  return new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(-span.value, span.unit);
}

/**
 * The route of the dialog: "Now" at the top, a dashed rope with the distance,
 * and the backup as the waymark (date, age, size) the server goes back to.
 */
export function Waymarks({ server, backup }: { server: Server; backup: Backup }) {
  const { t, i18n } = useLingui();
  const { now, timeZone, units } = useClock();
  const created = Date.parse(backup.created_at);
  const nowIso = new Date(now).toISOString();
  const running = server.runtime_state === "running";
  const stopped = server.runtime_state === "offline";
  return (
    <ol
      aria-label={t`From now back to the waymark`}
      className="grid list-none"
      data-slot="waymarks"
    >
      <li className="grid grid-cols-[1.75rem_minmax(0,1fr)] items-start gap-3">
        <span className="grid size-7 place-items-center text-muted-foreground">
          <svg viewBox="0 0 12 12" aria-hidden="true" className="size-3.5">
            <circle cx="6" cy="6" r="4.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
          </svg>
        </span>
        <div className="min-w-0 pt-1">
          <h3 className="text-sm leading-5 font-semibold">
            <Trans>Now</Trans>
          </h3>
          <p className="text-sm text-muted-foreground">
            <time dateTime={nowIso} className="font-mono text-xs text-foreground">
              {formatAdminBackupTime(nowIso, i18n.locale, timeZone)}
            </time>
            {running && <> · {t`running`}</>}
            {stopped && <> · {t`stopped`}</>}
          </p>
        </div>
      </li>
      <li
        aria-hidden="true"
        className="grid min-h-11 grid-cols-[1.75rem_minmax(0,1fr)] items-center gap-3"
      >
        <i className="h-full min-h-11 justify-self-center border-l-[1.5px] border-dashed border-input" />
        <span className="text-xs text-faint-foreground">
          {t`${spanText(created, now, i18n.locale)} back`}
        </span>
      </li>
      <li className="grid grid-cols-[1.75rem_minmax(0,1fr)] items-start gap-3">
        <span className="grid size-7 place-items-center text-primary">
          <svg viewBox="0 0 12 12" aria-hidden="true" className="size-3.5">
            <path d="M2.5 11V1.5h6.5L7.6 4 9 6.5H2.5" fill="currentColor" />
          </svg>
        </span>
        <div className="min-w-0 pt-1">
          <h3 className="text-sm leading-5 font-semibold break-words">{backup.name}</h3>
          <p className="text-sm break-words text-muted-foreground">
            <time
              dateTime={backup.created_at}
              title={formatDateTime(backup.created_at, i18n.locale, timeZone)}
              className="font-mono text-xs text-foreground"
            >
              {waymarkDate(backup.created_at, i18n.locale, timeZone)}
            </time>{" "}
            · {ageText(created, now, i18n.locale)}
            {backup.total_bytes !== null && (
              <> · {formatBytes(backup.total_bytes, i18n.locale, units)}</>
            )}
          </p>
        </div>
      </li>
    </ol>
  );
}

/**
 * D39: "back up the current state first", preselected when the rope is
 * available; otherwise unchecked and disabled with the reason.
 */
export function RopeOption({
  id,
  rope,
  checked,
  lost,
  onChange,
  onContinueWithout,
  onManage,
}: {
  id: string;
  rope: Rope;
  checked: boolean;
  /** The person chose the rope, then it became unavailable (B1). */
  lost: boolean;
  onChange: (checked: boolean) => void;
  /** The explicit choice to restore without a safety backup after `lost`. */
  onContinueWithout: () => void;
  /** Closes the dialog so the person can delete a backup in the list. */
  onManage: (() => void) | undefined;
}) {
  const { t, i18n } = useLingui();
  const { units } = useClock();
  const available = rope.kind === "available";
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  let hint: ReactNode;
  if (rope.kind === "available") {
    const size =
      rope.estimate !== null ? formatBytes(rope.estimate, i18n.locale, units) : undefined;
    hint = checked ? (
      <>
        {size !== undefined ? (
          <Trans>
            Creates a backup “Before restore” of the current state first (about {size}).
          </Trans>
        ) : (
          <Trans>Creates a backup “Before restore” of the current state first.</Trans>
        )}{" "}
        {rope.limit !== undefined && (
          <Trans>
            Afterwards {n(rope.usedAfter)} of {n(rope.limit)} backups are used.
          </Trans>
        )}
      </>
    ) : (
      <Trans>Without a backup, the current state cannot be brought back.</Trans>
    );
  } else if (rope.kind === "full") {
    hint = (
      <>
        <Trans>
          All {n(rope.limit)} backups are used. Delete a backup that is not locked to back up the
          current state first.
        </Trans>{" "}
        {onManage !== undefined && (
          <button
            type="button"
            onClick={onManage}
            className="font-medium text-foreground underline underline-offset-2 hover:text-primary"
          >
            <Trans>Manage backups</Trans>
          </button>
        )}
      </>
    );
  } else if (rope.kind === "no-permission") {
    hint = (
      <Trans>
        You cannot create backups of this server, so the current state cannot be backed up first.
      </Trans>
    );
  } else if (rope.kind === "off") {
    hint = <Trans>Backups are turned off for this server (backup limit 0).</Trans>;
  } else {
    hint = (
      <Trans>
        After a failed restore the files may be incomplete, so they cannot be backed up first.
      </Trans>
    );
  }
  return (
    <div
      data-slot="rope"
      data-rope={rope.kind}
      className={cn(
        "grid grid-cols-[1.25rem_minmax(0,1fr)] items-start gap-2.5 rounded-lg border bg-subtle px-3.5 py-3",
        !available && "text-muted-foreground",
      )}
    >
      <input
        id={id}
        type="checkbox"
        className={cn(checkboxClass, "mt-0.5")}
        checked={checked}
        disabled={!available}
        aria-describedby={`${id}-hint`}
        onChange={(event) => onChange(event.currentTarget.checked)}
      />
      <div className="flex min-w-0 flex-col gap-0.5">
        <label
          htmlFor={id}
          className={cn("font-semibold", available ? "cursor-pointer" : "cursor-default")}
        >
          {t`Back up the current state first`}
        </label>
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
        {lost && (
          <div data-rope-lost="" className="mt-2 flex flex-col items-start gap-2">
            <p className="flex gap-2 text-sm text-foreground">
              <TriangleAlertIcon
                aria-hidden="true"
                className="mt-0.5 size-4 shrink-0 text-warning"
              />
              <span>
                <Trans>
                  You chose to back up the current state first, but that is no longer possible.
                  Nothing is restored until you decide.
                </Trans>
              </span>
            </p>
            <Button type="button" variant="outline" size="sm" onClick={onContinueWithout}>
              <Trans>Continue without a backup</Trans>
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}

/**
 * D38 "what changes": a disclosure that asks the node for a metadata-only
 * comparison when it opens (one per server at a time, ten an hour, so not on
 * every dialog). A node too old for it gets a calm hint; the restore works
 * without the preview.
 */
export function ComparisonDisclosure({
  server,
  backup,
  mode,
}: {
  server: Server;
  backup: Backup;
  mode: RestoreMode;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const query = useQuery(comparisonQueryOptions(server.id, backup.id, open));
  const comparison = query.data;
  const startMutation = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/api/client/servers/{server_id}/backups/{backup_id}/comparison", {
          params: { path: { server_id: server.id, backup_id: backup.id } },
        }),
      ),
    onSuccess: (created) => {
      queryClient.setQueryData(comparisonKey(server.id, backup.id), created);
    },
  });
  const starting = startMutation.isPending;
  const startFailure: unknown = startMutation.error ?? undefined;
  const start = () => startMutation.mutate();

  // No recent comparison: ask the node once the disclosure is open.
  const missing = open && query.isSuccess && comparison === null;
  useEffect(() => {
    if (missing && startMutation.isIdle) startMutation.mutate();
  });

  let body: ReactNode;
  if (isFeatureUnavailable(comparison, startFailure)) {
    body = (
      <p data-comparison="unavailable" className="flex gap-2 text-sm text-muted-foreground">
        <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        <span>
          <Trans>
            This node cannot compare backups yet. The restore works all the same; after a node
            update the changes show here.
          </Trans>
        </span>
      </p>
    );
  } else if (startFailure !== undefined || query.isError) {
    body = (
      <div data-comparison="error" className="flex flex-col items-start gap-2">
        <p role="alert" className="text-sm break-words text-destructive">
          {failureText(i18n, startFailure ?? query.error, t`The comparison could not be started.`)}
        </p>
        <CompareAgain
          onClick={() => {
            if (query.isError && startFailure === undefined) void query.refetch();
            else start();
          }}
        />
      </div>
    );
  } else if (comparison === undefined || comparison === null || comparison.state === "pending") {
    body = (
      <div data-comparison="pending" aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="text-sm text-muted-foreground">
          {t`The node is comparing the backup with the current files…`}
        </p>
        <div aria-hidden="true" className="flex flex-col divide-y rounded-md border bg-card">
          {[0, 1, 2].map((row) => (
            <div key={row} className="flex items-center justify-between gap-3 px-3 py-2">
              <Skeleton className="h-3.5 w-32" />
              <Skeleton className="h-3.5 w-24" />
            </div>
          ))}
        </div>
      </div>
    );
  } else if (comparison.state === "failed" || comparison.result === null) {
    const code = errorCode(comparison.error_type);
    body = (
      <div data-comparison="failed" className="flex flex-col items-start gap-2">
        <p className="text-sm break-words text-muted-foreground">
          {t`The comparison failed.`} {code !== undefined && problemMessage(i18n, code)}{" "}
          <Trans>The restore works without it.</Trans>
        </p>
        <CompareAgain onClick={start} pending={starting} />
      </div>
    );
  } else {
    body = <ComparisonResult comparison={comparison} result={comparison.result} mode={mode} />;
  }

  return (
    <details
      data-slot="comparison"
      className="group text-sm"
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="inline-flex min-h-6 cursor-pointer items-center gap-1.5 rounded-sm font-medium pointer-coarse:min-h-11 [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon
          aria-hidden="true"
          className="size-4 transition-transform duration-150 group-open:rotate-90 motion-reduce:transition-none"
        />
        <Trans>What changes</Trans>
      </summary>
      {open && <div className="mt-2">{body}</div>}
    </details>
  );
}

function CompareAgain({ onClick, pending }: { onClick: () => void; pending?: boolean }) {
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      aria-disabled={pending === true}
      onClick={() => {
        if (pending !== true) onClick();
      }}
    >
      <Trans>Compare again</Trans>
    </Button>
  );
}

function ComparisonResult({
  comparison,
  result,
  mode,
}: {
  comparison: BackupComparison;
  result: BackupComparisonResult;
  mode: RestoreMode;
}) {
  const { t, i18n } = useLingui();
  const { units, timeZone } = useClock();
  const bytes = (value: number) => formatBytes(value, i18n.locale, units);
  const rows = changedRows(result);
  if (isUnchanged(result)) {
    return (
      <p data-comparison="unchanged" className="text-sm text-muted-foreground">
        {result.complete ? (
          <Trans>
            No differences in type, size or modification time found. The contents were not compared.
          </Trans>
        ) : (
          <Trans>
            No differences in type, size or modification time found in the part that was compared.
            The contents were not compared.
          </Trans>
        )}
      </p>
    );
  }
  const newer = (count: number) =>
    mode === "replace" ? (
      <Plural value={count} one="# is removed" other="# are removed" />
    ) : (
      <Plural value={count} one="# newer file stays" other="# newer files stay" />
    );
  const parts = (row: {
    changed: number;
    only_in_backup: number;
    only_in_current: number;
  }): ReactNode => {
    const out: { key: string; node: ReactNode }[] = [];
    if (row.changed > 0) {
      out.push({ key: "changed", node: <Plural value={row.changed} other="# changed" /> });
    }
    if (row.only_in_backup > 0) {
      out.push({
        key: "backup",
        node: <Plural value={row.only_in_backup} one="# comes back" other="# come back" />,
      });
    }
    if (row.only_in_current > 0) out.push({ key: "current", node: newer(row.only_in_current) });
    return out.map((part, index) => (
      <span key={part.key}>
        {index > 0 && " · "}
        {part.node}
      </span>
    ));
  };
  const jarText = (kind: "changed" | "backup" | "current") =>
    kind === "changed"
      ? t`changed`
      : kind === "backup"
        ? t`comes back`
        : mode === "replace"
          ? t`is removed (added later)`
          : t`stays (added later)`;
  const jars = [
    ...result.jars_changed.map((name) => ({ name, kind: "changed" as const })),
    ...result.jars_only_in_backup.map((name) => ({ name, kind: "backup" as const })),
    ...result.jars_only_in_current.map((name) => ({ name, kind: "current" as const })),
  ];
  const finished = comparison.finished_at ?? comparison.created_at;
  return (
    <div data-comparison="result" className="flex flex-col gap-2">
      <p className="text-sm text-muted-foreground">
        <Trans>Files in total:</Trans> {parts(result)}.
      </p>
      <ul
        aria-label={t`Changes by folder and plugin`}
        className="overflow-hidden rounded-md border"
      >
        {rows.map((row) => (
          <li
            key={`p:${row.name}`}
            className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 border-t bg-card px-3 py-2 first:border-t-0"
          >
            <span className="min-w-0 font-mono text-xs [overflow-wrap:anywhere]">
              {row.name}
              {row.directory ? "/" : ""}
            </span>
            <span className="ms-auto text-right text-xs text-muted-foreground">
              {parts(row)}
              {row.backup_bytes !== row.current_bytes && (
                <span className="whitespace-nowrap">
                  {" "}
                  · {bytes(row.current_bytes)} → {bytes(row.backup_bytes)}
                </span>
              )}
            </span>
          </li>
        ))}
        {jars.map((jar) => (
          <li
            key={`j:${jar.kind}:${jar.name}`}
            className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 border-t bg-card px-3 py-2 first:border-t-0"
          >
            <span className="min-w-0 font-mono text-xs [overflow-wrap:anywhere]">{jar.name}</span>
            <span className="ms-auto text-right text-xs text-muted-foreground">
              {jarText(jar.kind)}
            </span>
          </li>
        ))}
      </ul>
      {!result.complete && (
        <p data-comparison="incomplete" className="flex gap-2 text-xs text-muted-foreground">
          <TriangleAlertIcon aria-hidden="true" className="mt-px size-3.5 shrink-0 text-warning" />
          <span>
            <Trans>
              The comparison stopped early (very many files or the time limit). The numbers cover
              only the part that was compared.
            </Trans>
          </span>
        </p>
      )}
      <p className="text-xs text-faint-foreground">
        <Trans>
          Compared by size and modification time, not by content.{" "}
          <time dateTime={finished} title={formatDateTime(finished, i18n.locale, timeZone)}>
            {formatAdminBackupTime(finished, i18n.locale, timeZone)}
          </time>
        </Trans>
      </p>
    </div>
  );
}

/**
 * After a safety restore (Restore.pre_backup_id): success offers the way back
 * to the state before it; an unusable pre-backup explains that nothing was
 * restored. Until "Dismiss" (remembered per restore in this browser).
 */
export function SafetyOutcomeNotice({
  server,
  outcome,
  wayBack,
}: {
  server: Server;
  outcome: SafetyOutcome;
  /** The restore dialog of the pre-backup, with the given trigger label. */
  wayBack: (pre: Backup, label: string) => ReactNode;
}) {
  const { t, i18n } = useLingui();
  const { now, timeZone } = useClock();
  const restoreId = server.restore_result?.id;
  const [dismissed, setDismissed] = useState(() => dismissedRestore());
  if (outcome.kind === "none" || restoreId === undefined || dismissed === restoreId) return null;
  const dismiss = (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      onClick={() => {
        dismissRestore(restoreId);
        setDismissed(restoreId);
      }}
    >
      <Trans>Dismiss</Trans>
    </Button>
  );
  if (outcome.kind === "restored") {
    const when =
      outcome.restored !== undefined
        ? formatAdminBackupTime(outcome.restored.created_at, i18n.locale, timeZone)
        : undefined;
    // "Back to the state of 23:41" (today) or of its date and time.
    const before = sameDay(outcome.pre.created_at, now, timeZone)
      ? new Intl.DateTimeFormat(i18n.locale, {
          hour: "2-digit",
          minute: "2-digit",
          ...(timeZone !== undefined ? { timeZone } : {}),
        }).format(new Date(outcome.pre.created_at))
      : formatAdminBackupTime(outcome.pre.created_at, i18n.locale, timeZone);
    const name = server.name;
    return (
      <Callout
        data-notice="safety-restored"
        role="status"
        variant="success"
        icon={<CircleCheckIcon aria-hidden="true" />}
        title={
          when !== undefined ? t`${name} has the state of ${when} again` : t`${name} was restored`
        }
        description={
          <Trans>Your state from before the restore is kept as a backup “Before restore”.</Trans>
        }
        actions={
          <>
            {wayBack(outcome.pre, t`Back to the state of ${before}`)}
            {dismiss}
          </>
        }
      />
    );
  }
  const pre = outcome.pre;
  let cause: string;
  if (pre?.incomplete === true) {
    cause = t`The backup before it is incomplete: some files could not be read.`;
  } else if (
    pre !== undefined &&
    pre.entries != null &&
    pre.restorable_entry_ceiling != null &&
    pre.entries > pre.restorable_entry_ceiling
  ) {
    cause = t`The backup before it holds more entries than this node can restore.`;
  } else if (pre !== undefined && (pre.state === "failed" || pre.state === "uncertain")) {
    cause = t`The backup before it failed.`;
  } else {
    const code = errorCode(outcome.errorType);
    cause = code !== undefined ? problemMessage(i18n, code) : t`The backup before it failed.`;
  }
  return (
    <Callout
      data-notice="safety-not-restored"
      role="status"
      variant="warning"
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={t`Nothing was restored`}
      description={
        <>
          {cause} <Trans>The files of the server are unchanged.</Trans>
        </>
      }
      actions={dismiss}
    />
  );
}
