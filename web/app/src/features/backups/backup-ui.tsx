// Shared pieces of the SPEC-0006 backup pages (TASK-0058): state badges, the
// progress line (D98), facts of one backup and the restore banner of every
// server page (D32). Every name, pattern and path is rendered as text (T-B07).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import {
  ArchiveRestoreIcon,
  CircleAlertIcon,
  LockIcon,
  ShieldAlertIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { useId } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import {
  type BackupOperationProgress,
  type BackupTargetKind,
  errorCode,
  shortSnapshotId,
} from "@/features/backups/backup-model";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { Pill, Progress } from "@/features/resources/resource-ui";
import type { Backup, Restore, Server } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";
import { cn } from "@/lib/utils";

export function useBackupStateLabel() {
  const { t } = useLingui();
  return (state: Backup["state"]): string => {
    switch (state) {
      case "pending":
        return t`Waiting`;
      case "running":
        return t`Running`;
      case "succeeded":
        return t`Finished`;
      case "failed":
        return t`Failed`;
      case "uncertain":
        return t`Result unknown`;
    }
  };
}

// TASK-0268 (Nachtrelief): a backup's state is a map symbol with its label.
// Waiting is an empty ring, running the dashed "in progress" ring, finished a
// filled dot, failed the crossed square, an unknown result the half circle.
const STATE_MARK: Record<Backup["state"], MapState> = {
  pending: "offline",
  running: "installing",
  succeeded: "running",
  failed: "error",
  uncertain: "starting",
};

export function BackupStateBadge({ state }: { state: Backup["state"] }) {
  const label = useBackupStateLabel();
  return (
    <StateLabel state={STATE_MARK[state]} pulse={false} data-backup-state={state}>
      {label(state)}
    </StateLabel>
  );
}

export function useTargetKindLabel() {
  const { t } = useLingui();
  return (kind: BackupTargetKind): string => {
    switch (kind) {
      case "gateway_disk":
        return t`Gateway disk`;
      case "gateway_s3":
        return t`Gateway S3`;
      case "node_local":
        return t`On the node`;
    }
  };
}

/** The badges next to a backup's name: locked, scheduled, incomplete, deletion. */
export function BackupBadges({
  backup,
  withState: withStateProp,
}: {
  backup: Backup;
  /** False when the row shows the state in its own column. */
  withState?: boolean;
}) {
  const withState = withStateProp ?? true;
  const { t } = useLingui();
  return (
    <span className="flex flex-wrap items-center gap-1.5 empty:hidden">
      {withState && <BackupStateBadge state={backup.state} />}
      {backup.locked && (
        <Pill icon={<LockIcon aria-hidden="true" className="size-3" />} data-badge="locked">
          {t`Locked`}
        </Pill>
      )}
      {backup.scheduled && <Pill data-badge="scheduled">{t`Scheduled`}</Pill>}
      {/* SPEC-0015 D39: the safety backup a restore with the rope took first. */}
      {backup.pre_restore_of != null && (
        <Pill
          icon={<ArchiveRestoreIcon aria-hidden="true" className="size-3" />}
          data-badge="pre-restore"
        >
          {t`Before restore`}
        </Pill>
      )}
      {backup.incomplete && (
        <Pill tone="warn" data-badge="incomplete">
          {t`Incomplete`}
        </Pill>
      )}
      {backup.attempts > 1 && (
        <Pill tone="neutral" data-badge="second-attempt">
          {t`Second attempt`}
        </Pill>
      )}
      {backup.deletion_state === "cancel_requested" && (
        <Pill tone="busy" data-badge="deleting">
          {t`Canceling for deletion`}
        </Pill>
      )}
      {backup.deletion_state === "pending" && (
        <Pill tone="busy" data-badge="deleting">
          {t`Deleting`}
        </Pill>
      )}
      {backup.deletion_state === "failed" && (
        <Pill tone="bad" data-badge="deletion-failed">
          {t`Deletion failed, retrying`}
        </Pill>
      )}
    </span>
  );
}

/** Progress of a running backup or restore (D98): a bar with bytes, or "measuring" for a zero total. */
export function OperationProgress({
  progress,
  label,
  silent,
}: {
  progress: BackupOperationProgress | null | undefined;
  label: string;
  /** The node does not respond: this is its last report, not where it is now. */
  silent: boolean;
}) {
  const { t, i18n } = useLingui();
  if (progress === null || progress === undefined) {
    return (
      <p className="text-sm text-muted-foreground">{t`Waiting for the first progress report…`}</p>
    );
  }
  const done = formatBytes(progress.bytes_done, i18n.locale);
  if (progress.bytes_total === 0) {
    return (
      <p className="text-sm text-muted-foreground" data-progress="indeterminate">
        {t`${done} processed; the total size is still being measured.`}
      </p>
    );
  }
  const total = formatBytes(progress.bytes_total, i18n.locale);
  return (
    <div className="flex min-w-0 flex-col gap-1" data-progress="determinate">
      <Progress label={label} permille={progress.permille} dim={silent} />
      <p className="text-xs text-muted-foreground tabular-nums">
        {silent ? t`Last report: ${done} of ${total}` : t`${done} of ${total}`}
      </p>
    </div>
  );
}

/** Size, files, times and the error or explanation of one backup. */
export function BackupFacts({ backup }: { backup: Backup }) {
  const { t, i18n } = useLingui();
  const at = (value: string | null) => (value !== null ? formatDateTime(value, i18n.locale) : "–");
  const bytes = (value: number | null) => (value !== null ? formatBytes(value, i18n.locale) : "–");
  const count = (value: number | null) =>
    value !== null ? new Intl.NumberFormat(i18n.locale).format(value) : "–";
  return (
    <Facts>
      <Fact label={t`Created`}>{at(backup.created_at)}</Fact>
      {backup.finished_at !== null && <Fact label={t`Finished`}>{at(backup.finished_at)}</Fact>}
      {backup.state === "succeeded" && (
        <>
          <Fact label={t`Size`}>
            <span className="tabular-nums">{bytes(backup.total_bytes)}</span>
          </Fact>
          <Fact label={t`New data`}>
            <span className="tabular-nums">{bytes(backup.bytes_added)}</span>
          </Fact>
          <Fact label={t`Files`}>
            <span className="tabular-nums">{count(backup.files)}</span>
          </Fact>
        </>
      )}
      {backup.snapshot_id !== null && (
        <Fact label={t`Snapshot`}>
          <code translate="no" className="font-mono text-xs" title={backup.snapshot_id}>
            {shortSnapshotId(backup.snapshot_id)}
          </code>
        </Fact>
      )}
      {backup.ignored.length > 0 && (
        <Fact label={t`Ignored`}>
          <ul className="flex flex-col gap-0.5 font-mono text-xs break-all" translate="no">
            {backup.ignored.slice(0, 5).map((pattern, index) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: patterns may repeat; order is stable.
              <li key={index}>{pattern}</li>
            ))}
            {backup.ignored.length > 5 && (
              <li className="font-sans text-muted-foreground">
                {t`and ${count(backup.ignored.length - 5)} more`}
              </li>
            )}
          </ul>
        </Fact>
      )}
    </Facts>
  );
}

/** What went wrong or what is uncertain, as lines under the facts. */
export function BackupNotice({ backup }: { backup: Backup }) {
  return (
    <>
      <BackupStateNotice backup={backup} />
      <EntryCeilingWarning backup={backup} />
    </>
  );
}

/**
 * The backup-time warning of SPEC-0006 D111: a restore stages every file and
 * folder within a fixed memory budget, so a backup with more entries than the
 * node's restorable ceiling cannot be restored. Older results carry no counts.
 */
export function EntryCeilingWarning({ backup }: { backup: Backup }) {
  const { i18n } = useLingui();
  const entries = backup.entries;
  const ceiling = backup.restorable_entry_ceiling;
  if (backup.state !== "succeeded" || entries == null || ceiling == null || entries <= ceiling) {
    return null;
  }
  const format = new Intl.NumberFormat(i18n.locale);
  const count = format.format(entries);
  const limit = format.format(ceiling);
  return (
    <p className="flex items-start gap-2 text-sm" data-warning="entry-ceiling">
      <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 break-words">
        <Trans>
          This backup contains {count} files and folders, more than a restore can process (at most{" "}
          {limit}). Restoring it will fail. Exclude folders you do not need, for example with a
          .halvoignore file, and create a new backup.
        </Trans>
      </span>
    </p>
  );
}

function BackupStateNotice({ backup }: { backup: Backup }) {
  const { t, i18n } = useLingui();
  const code = errorCode(backup.error_type);
  if (backup.state === "failed") {
    return (
      <p className="flex items-start gap-2 text-sm text-destructive" data-notice="failed">
        <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        <span className="min-w-0 break-words">
          {code !== undefined ? problemMessage(i18n, code) : t`The backup failed.`}
        </span>
      </p>
    );
  }
  if (backup.state === "uncertain") {
    return (
      <p className="flex items-start gap-2 text-sm" data-notice="uncertain">
        <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
        <span className="min-w-0 break-words">
          <Trans>
            The node has not reported the result yet. The backup is counted until the node confirms
            it or the panel proves it stopped; then it finishes, is retried once or fails.
          </Trans>
        </span>
      </p>
    );
  }
  if (backup.incomplete) {
    const files = new Intl.NumberFormat(i18n.locale).format(backup.unreadable_files ?? 0);
    return (
      <p className="flex items-start gap-2 text-sm" data-notice="incomplete">
        <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
        <span className="min-w-0 break-words">
          <Trans>
            {files} files could not be read and are missing from this backup. Everything else was
            saved.
          </Trans>
        </span>
      </p>
    );
  }
  if (backup.attempts > 1 && backup.state === "running") {
    return (
      <p className="text-sm text-muted-foreground" data-notice="second-attempt">
        <Trans>
          The first attempt was interrupted by a node restart; this is the second attempt.
        </Trans>
      </p>
    );
  }
  return null;
}

/** The "no protection" note of node-local targets (ADR-0022, D2). */
export function NodeLocalWarning() {
  return (
    <p className="flex items-start gap-2 text-sm" data-warning="node-local">
      <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 break-words">
        <Trans>
          No protection if the node is compromised: backups are stored on the node itself, where a
          compromised node can delete or change them.
        </Trans>
      </span>
    </p>
  );
}

/**
 * The restore banner of every client server page (D32, P-SRV-04): while a
 * restore is pending or running the server cannot be started, files cannot be
 * changed and no backup can be created; a failed restore says how to recover.
 */
export function RestoreBanner({
  server,
}: {
  server: Pick<Server, "restore_state" | "node_online" | "restore_progress" | "restore_result">;
}) {
  const { t } = useLingui();
  if (server.restore_state === "failed") {
    return (
      <Alert variant="destructive" className="mb-6" data-banner="restore-failed">
        <CircleAlertIcon aria-hidden="true" />
        <AlertTitle>
          <Trans>The last restore failed</Trans>
        </AlertTitle>
        <AlertDescription>
          <Trans>
            The files may be incomplete. If the server cannot be started, restore a backup again.
          </Trans>
        </AlertDescription>
      </Alert>
    );
  }
  if (server.restore_state !== "pending" && server.restore_state !== "running") return null;
  // TASK-0456 review S3: not an assertive alert: the progress changes all the
  // time. A polite status names each phase once; the bar is read on demand.
  const phase =
    server.restore_state === "pending"
      ? t`A restore is about to start`
      : t`A backup is being restored`;
  return (
    <Alert className="mb-6" data-banner="restoring" role="region" aria-label={phase}>
      <ArchiveRestoreIcon aria-hidden="true" />
      <AlertTitle role="status">{phase}</AlertTitle>
      <AlertDescription className="flex flex-col gap-2">
        <span>
          <Trans>
            Until it has finished, the server cannot be started or stopped, files and startup
            settings cannot be changed and no backup can be created. The console stays readable.
          </Trans>
        </span>
        {server.restore_result?.pre_backup_id != null ? (
          <SafetyRestoreSteps server={server} />
        ) : (
          server.restore_state === "running" && (
            <OperationProgress
              progress={server.restore_progress}
              label={t`Restore progress`}
              silent={!server.node_online}
            />
          )
        )}
      </AlertDescription>
    </Alert>
  );
}

/**
 * SPEC-0015 D39 (TASK-0456): a restore with the safety rope in two steps —
 * the pre-backup first (the restore stays pending until it is usable), then
 * the restore itself with its progress.
 */
function SafetyRestoreSteps({
  server,
}: {
  server: Pick<Server, "node_online" | "restore_state" | "restore_progress">;
}) {
  const { t } = useLingui();
  const backingUp = server.restore_state === "pending";
  return (
    <ol data-slot="safety-steps" className="grid list-none gap-2.5">
      <li className="grid grid-cols-[1rem_minmax(0,1fr)] items-center gap-2.5">
        <StepMark state={backingUp ? "active" : "done"} />
        <span>
          {backingUp ? t`Backing up the current state…` : t`Current state backed up`}
          <span className="sr-only">{backingUp ? t`(in progress)` : t`(done)`}</span>
        </span>
      </li>
      <li className="grid grid-cols-[1rem_minmax(0,1fr)] items-center gap-2.5">
        <StepMark state={backingUp ? "waiting" : "active"} />
        <span className={backingUp ? "text-muted-foreground" : undefined}>
          {t`Restore the backup`}
          <span className="sr-only">{backingUp ? t`(waiting)` : t`(in progress)`}</span>
        </span>
        {!backingUp && (
          <div className="col-start-2">
            <OperationProgress
              progress={server.restore_progress}
              label={t`Restore progress`}
              silent={!server.node_online}
            />
          </div>
        )}
      </li>
    </ol>
  );
}

/** A step's map mark: filled when done, dashed while active, an empty ring while waiting. */
function StepMark({ state }: { state: "done" | "active" | "waiting" }) {
  return (
    <svg
      viewBox="0 0 12 12"
      aria-hidden="true"
      className={cn(
        "size-3",
        state === "done" && "text-success-solid",
        state === "active" && "text-info-solid motion-safe:animate-[spin_4s_linear_infinite]",
        state === "waiting" && "text-neutral-solid",
      )}
    >
      {state === "done" ? (
        <circle cx="6" cy="6" r="4.5" fill="currentColor" />
      ) : (
        <circle
          cx="6"
          cy="6"
          r="4.25"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeDasharray={state === "active" ? "2.2 1.6" : undefined}
        />
      )}
    </svg>
  );
}

/** The daemon reports at most this many sample paths (D112); more are never shown. */
export const SKIPPED_SAMPLE_MAX = 16;

/**
 * The skip warning of the latest restore (D112): absolute symlinks are never
 * restored, also when the restore succeeded. A null or zero count (older
 * results, no outcome yet) shows nothing. The sample paths are informational
 * text, never links or file-manager targets (T-B07).
 */
export function RestoreSkipWarning({
  result,
}: {
  result: Pick<Restore, "skipped_absolute_symlinks" | "skipped_sample"> | null | undefined;
}) {
  const { t } = useLingui();
  const titleId = useId();
  const count = result?.skipped_absolute_symlinks;
  if (count === null || count === undefined || !Number.isFinite(count) || count <= 0) return null;
  const sample = (result?.skipped_sample ?? []).slice(0, Math.min(SKIPPED_SAMPLE_MAX, count));
  const hidden = count - sample.length;
  return (
    <Alert role="status" aria-labelledby={titleId} data-warning="restore-skipped-symlinks">
      <TriangleAlertIcon aria-hidden="true" />
      <AlertTitle id={titleId} className="break-words">
        <Trans>Absolute symbolic links were not restored</Trans>
      </AlertTitle>
      <AlertDescription className="flex min-w-0 flex-col gap-2 break-words">
        <p>
          <Plural
            value={count}
            one="The last restore skipped # absolute symbolic link because absolute links cannot be restored safely. Recreate it yourself if the server needs it."
            other="The last restore skipped # absolute symbolic links because absolute links cannot be restored safely. Recreate them yourself if the server needs them."
          />
        </p>
        {sample.length > 0 ? (
          <div className="flex min-w-0 flex-col gap-1">
            <p className="font-medium text-foreground">
              <Trans>Skipped links</Trans>
            </p>
            <ul
              aria-label={t`Skipped links`}
              className="flex min-w-0 flex-col gap-0.5 font-mono text-xs break-all"
              translate="no"
            >
              {sample.map((path, index) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: paths may repeat; order is stable.
                <li key={index}>{path}</li>
              ))}
            </ul>
            {hidden > 0 && (
              <p data-fact="skipped-hidden">
                <Plural
                  value={hidden}
                  one="# more skipped link is not shown."
                  other="# more skipped links are not shown."
                />
              </p>
            )}
          </div>
        ) : (
          <p data-fact="skipped-no-sample">
            <Trans>The node did not report the paths of the skipped links.</Trans>
          </p>
        )}
      </AlertDescription>
    </Alert>
  );
}

/** Why an active backup cannot be deleted (v1 has no cancel). */
export function ActiveBackupNote({ id }: { id: string }) {
  return (
    <p id={id} className="text-sm text-muted-foreground" data-notice="delete-active">
      <Trans>
        A backup that is still waiting, running or without a result cannot be deleted. Delete it
        when it has finished or failed.
      </Trans>
    </p>
  );
}
