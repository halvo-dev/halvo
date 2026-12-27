// `/servers/$serverId/backups` (SPEC-0006 AC-28, P-UI-07): the backups of a
// server with their states and progress (D98), create with name, ignore list
// and lock (D17), rename and lock (D39), delete (D27), restore with merge or
// replace (D32), download (D37, D82, D124) and the checksums (D125). Actions follow the caller's
// effective_permissions; the panel decides every request (S-01).

import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ArchiveRestoreIcon,
  ChevronDownIcon,
  CircleAlertIcon,
  DownloadIcon,
  InfoIcon,
  LockIcon,
  LockOpenIcon,
  PencilIcon,
  PlusIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "lucide-react";
import {
  type FormEvent,
  type ReactNode,
  type RefObject,
  use,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import { Skeleton } from "@/components/ui/skeleton";
import {
  stackedTable,
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Disclosure, Mono } from "@/features/admin/admin-ui";
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import {
  adminBackupDurationSeconds,
  formatAdminBackupDuration,
  formatAdminBackupTime,
} from "@/features/backups/admin-backups-model";
import { AdminServerBackups } from "@/features/backups/admin-server-backups";
import { BackupChecksums, FileChecksumHelp } from "@/features/backups/backup-checksums";
import { type DownloadFile, useBackupDownload } from "@/features/backups/backup-download";
import {
  BACKUP_NAME_MAX,
  BACKUP_POLL_MS,
  backupKeys,
  checkIgnored,
  countsTowardLimit,
  IGNORE_PATTERN_BYTES_MAX,
  IGNORE_PATTERNS_MAX,
  isBackupActive,
  isBackupSettling,
  nameLength,
  parseIgnored,
  shortSnapshotId,
} from "@/features/backups/backup-model";
import { BackupNotifications } from "@/features/backups/backup-notifications";
import {
  ActiveBackupNote,
  BackupBadges,
  BackupNotice,
  BackupStateBadge,
  OperationProgress,
  RestoreSkipWarning,
} from "@/features/backups/backup-ui";
import { DeleteAllBackups } from "@/features/backups/delete-all-backups";
import {
  ComparisonDisclosure,
  type RestoreFlow,
  RestoreFlowContext,
  RopeOption,
  SafetyOutcomeNotice,
  Waymarks,
  wrapTab,
} from "@/features/backups/safety-rope";
import { type Rope, ropeFor, safetyOutcome } from "@/features/backups/safety-rope-model";
import { AdminSections } from "@/features/eggs/admin-server-page";
import { checkboxClass, textareaClass } from "@/features/eggs/form-fields";
import { rowToggle } from "@/features/servers/row-toggle";
import { SectionHead } from "@/features/servers/section-head";
import { ServerFrame } from "@/features/servers/server-frame";
import { isRestoring, serverKeys } from "@/features/servers/server-queries";
import {
  type FocusTarget,
  type RemovalFocus,
  useFocusKeeper,
  useFocusTarget,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, type Backup, type Server, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import {
  formatBytes,
  formatDateTime,
  getDisplayTimeZone,
  getUnitSystem,
  subscribeDisplayTimeZone,
  subscribeUnitSystem,
} from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function ServerBackupsPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <BackupsTab server={server} />}</ServerFrame>
  );
}

/** TASK-0435: the admin's backup limit below the server's backups. */
function BackupsTab({ server }: { server: Server }) {
  const user = useCurrentUser();
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {/* A delegated node admin has no backups of their own to see. */}
      {(canPerform(user, "server.backups.read", server) ||
        !canPerform(user, "admin.servers.read", server)) && <ServerBackups server={server} />}
      {canPerform(user, "admin.servers.read", server) && (
        <AdminSections server={server}>
          {(admin, view) => (
            <AdminServerSection id="server-backups" report={view.report}>
              <AdminServerBackups
                admin={admin}
                deleting={view.deleting}
                onChanged={view.onChanged}
              />
            </AdminServerSection>
          )}
        </AdminSections>
      )}
    </div>
  );
}

export function backupListQueryOptions(serverId: string, enabled: boolean) {
  return queryOptions({
    queryKey: backupKeys.server(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/backups", {
          params: { path: { server_id: serverId } },
        }),
      ),
    enabled,
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.data.some(isBackupSettling) === true ? BACKUP_POLL_MS : false,
  });
}

function ServerBackups({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const canRead = canPerform(user, "server.backups.read", server);
  const canCreate = canPerform(user, "server.backups.create", server);
  const query = useQuery(backupListQueryOptions(server.id, canRead));
  const restoring = isRestoring(server);
  const blockedId = useId();
  const activeNoteId = useId();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const removal = useRemovalFocus(headingRef);
  // TASK-0456 review B2/B4: one restore start per server at a time, and one
  // status line that every restore dialog (rows and the way back) reports to
  // and moves focus to after a start.
  const restoreStatusRef = useRef<HTMLParagraphElement>(null);
  const restoreInFlight = useRef(false);
  const [restoreStatus, setRestoreStatus] = useState("");
  const flow: RestoreFlow = {
    statusRef: restoreStatusRef,
    inFlight: restoreInFlight,
    announce: setRestoreStatus,
  };

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: backupKeys.server(server.id) });
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }

  if (!canRead) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the backups of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }

  const limit = server.backup_limit;
  const backups = query.data?.data ?? [];
  const counted = backups.filter(countsTowardLimit).length;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const disabled = limit === 0;
  const canDeleteAll =
    canPerform(user, "server.backups.delete", server) && query.isSuccess && backups.length > 0;

  return (
    <RestoreFlowContext value={flow}>
      <div className="flex flex-col gap-4">
        <AdminBackupNotices />
        <RestoreSkipWarning result={server.restore_result} />
        {query.isSuccess && (
          <SafetyOutcomeNotice
            server={server}
            outcome={safetyOutcome(server, backups)}
            wayBack={(pre, label) =>
              canPerform(user, "server.backups.restore", server) && (
                <RestoreDialog
                  server={server}
                  backup={pre}
                  backups={backups}
                  disabled={restoring}
                  describedBy={undefined}
                  onRestored={refresh}
                  triggerLabel={label}
                />
              )
            }
          />
        )}
        <section aria-labelledby={headingId} className="flex flex-col gap-4">
          {/* TASK-0306 (density rules 2 and 8): one row: heading, count and the
            explanation behind an info button; notifications and the one
            primary action on the right. */}
          <SectionHead
            id={headingId}
            headingRef={headingRef}
            title={t`Backups`}
            count={
              limit !== undefined &&
              !disabled &&
              query.isSuccess && (
                <p data-fact="backup-limit" className="text-muted-foreground tabular-nums">
                  {t`${n(counted)} of ${n(limit)} backups used`}
                </p>
              )
            }
            aboutLabel={t`About backups`}
            about={
              <Trans>
                A backup saves all files of the server. Restoring one can replace the current files;
                downloading one gives you every file of the server.
              </Trans>
            }
            action={
              (!disabled || canDeleteAll) && (
                <div className="flex flex-wrap items-start gap-2">
                  {!disabled && <BackupNotifications server={server} />}
                  {!disabled && canCreate && (
                    <CreateBackupDialog
                      server={server}
                      disabled={restoring}
                      describedBy={restoring ? blockedId : undefined}
                      onCreated={refresh}
                    />
                  )}
                  {canDeleteAll && (
                    <DeleteAllBackups
                      server={server}
                      backups={backups}
                      restoring={restoring}
                      blockedId={blockedId}
                      removal={removal}
                      onDeleted={async (count) => {
                        setRestoreStatus(
                          t`${plural(count, {
                            one: "The deletion of # backup has started.",
                            other: "The deletion of # backups has started.",
                          })}`,
                        );
                        await refresh();
                      }}
                    />
                  )}
                </div>
              )
            }
          />
          {/* §3.10 (TASK-0298): with no backups the empty state says it once. */}
          {disabled && !(query.isSuccess && backups.length === 0) && (
            <Alert data-notice="backups-disabled">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription>
                <Trans>
                  Backups are turned off for this server (backup limit 0). An admin can set a backup
                  limit.
                </Trans>
              </AlertDescription>
            </Alert>
          )}
          {restoring && (
            <p id={blockedId} className="text-sm text-muted-foreground">
              <Trans>
                New backups, restores and deletions are possible again after the restore.
              </Trans>
            </p>
          )}
          <p
            ref={restoreStatusRef}
            tabIndex={-1}
            role="status"
            data-restore-status=""
            className="text-sm outline-none empty:sr-only focus-visible:ring-2 focus-visible:ring-ring"
          >
            {restoreStatus}
          </p>
          {query.isPending ? (
            <div aria-busy="true" className="flex flex-col divide-y rounded-xl border bg-card">
              <p role="status" className="sr-only">
                {t`Loading the backups…`}
              </p>
              {[0, 1, 2].map((row) => (
                <div key={row} aria-hidden="true" className="flex items-center gap-6 px-3 py-2.5">
                  <Skeleton className="h-4 w-20" />
                  <Skeleton className="h-4 w-56 max-w-full" />
                  <Skeleton className="ml-auto h-4 w-24" />
                </div>
              ))}
            </div>
          ) : query.isError ? (
            <LoadError
              title={<Trans>The backups could not be loaded</Trans>}
              error={query.error}
              onRetry={() => query.refetch()}
            />
          ) : backups.length === 0 ? (
            <EmptyState
              data-empty={disabled ? "backups-off" : "backups"}
              vignette="backups"
              titleAs="h3"
              title={
                disabled ? <Trans>Backups are turned off</Trans> : <Trans>No backups yet</Trans>
              }
              description={
                disabled ? (
                  <Trans>
                    Backups are turned off for this server (backup limit 0). An admin can set a
                    backup limit.
                  </Trans>
                ) : canCreate ? (
                  <Trans>Create the first backup to be able to restore the files later.</Trans>
                ) : (
                  <Trans>There are no backups of this server.</Trans>
                )
              }
            />
          ) : (
            <BackupTable
              server={server}
              backups={backups}
              restoring={restoring}
              blockedId={blockedId}
              removal={removal}
              onChanged={refresh}
            />
          )}
          {canPerform(user, "server.backups.delete", server) &&
            backups.some((backup) => isBackupActive(backup) && backup.deletion_state === null) && (
              <ActiveBackupNote id={activeNoteId} />
            )}
        </section>
      </div>
    </RestoreFlowContext>
  );
}

/**
 * The admin-only notices of AC-28: no backup target at all (D2) and
 * repositories without a recovery key (D11). Shown only to callers who can
 * read the admin endpoints; a failure there shows nothing. TASK-0306: each is
 * one line with a link, not a card.
 */
function AdminBackupNotices() {
  const user = useCurrentUser();
  const canTargets = canPerform(user, "admin.backup_targets.manage");
  const canRecovery = canPerform(user, "admin.backups.read");
  const targets = useQuery({
    queryKey: backupKeys.targets(),
    queryFn: () => unwrap(api.GET("/api/application/backup-targets")),
    enabled: canTargets,
    retry: false,
  });
  const recovery = useQuery({
    queryKey: backupKeys.recovery(),
    queryFn: () => unwrap(api.GET("/api/application/recovery")),
    enabled: canRecovery,
    retry: false,
  });
  const noTarget = targets.isSuccess && targets.data.data.length === 0;
  const recoveryMissing =
    recovery.isSuccess &&
    (!recovery.data.configured || recovery.data.repositories_without_recovery > 0);
  if (!noTarget && !recoveryMissing) return null;
  return (
    <div className="flex flex-col gap-2">
      {noTarget && (
        <NoticeLine
          notice="no-target"
          link={
            <Link to="/admin/backups/targets" className={noticeLinkClass}>
              <Trans>Set up backup targets</Trans>
            </Link>
          }
        >
          <Trans>No backup target is set up: backups are unavailable on this instance.</Trans>
        </NoticeLine>
      )}
      {recoveryMissing && (
        <NoticeLine
          notice="recovery-missing"
          link={
            <Link to="/admin/backups/recovery" className={noticeLinkClass}>
              <Trans>Open the recovery status</Trans>
            </Link>
          }
        >
          {recovery.data?.configured === false ? (
            <Trans>
              The instance has no recovery words. Without them, backups cannot be opened if the
              panel database is lost.
            </Trans>
          ) : (
            <Trans>Some backup repositories cannot be opened with the recovery words yet.</Trans>
          )}
        </NoticeLine>
      )}
    </div>
  );
}

/**
 * The shared stacked rows; on phones the three short facts (size, created,
 * duration) stand in one line where they fit, so no fact is left alone below.
 */
const stack = {
  ...stackedTable,
  row: cn(
    stackedTable.row,
    "@min-[22rem]/rows:@max-3xl/rows:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)]",
  ),
  wide: "@max-3xl/rows:col-span-full",
};

/** A column needs its dash; a stacked row leaves out what is not known yet. */
const unknownFact = "@max-3xl/rows:hidden";

const noticeLinkClass =
  "rounded-sm font-medium whitespace-nowrap underline underline-offset-4 hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/** A one-line warning banner with a link (TASK-0306, density rule 8). */
function NoticeLine({
  notice,
  link,
  children,
}: {
  notice: string;
  link: ReactNode;
  children: ReactNode;
}) {
  return (
    <div
      data-notice={notice}
      className="flex min-w-0 items-start gap-2.5 rounded-lg border border-warning-solid/50 bg-warning-soft px-3 py-2 text-sm text-foreground"
    >
      <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <p className="min-w-0 break-words">
        {children} {link}
      </p>
    </div>
  );
}

/**
 * TASK-0306 (density rules 4 and 5): one table row per backup — state, name,
 * size, creation time, duration, one primary action (restore) and the row
 * menu — like the admin backups table. Snapshot, left-out paths, warnings and
 * errors sit in the row's expansion. Below a 48 rem wide container the table
 * stacks (MWG responsive-table); the column heads stick under the app header.
 */
function BackupTable({
  server,
  backups,
  restoring,
  blockedId,
  removal,
  onChanged,
}: {
  server: Server;
  backups: readonly Backup[];
  restoring: boolean;
  blockedId: string;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const captionId = useId();
  return (
    <div className={stack.container}>
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`Backups of ${server.name}`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`State`}</TableHead>
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col" numeric>
                {t`Size`}
              </TableHead>
              <TableHead scope="col">{t`Created`}</TableHead>
              <TableHead scope="col" numeric>
                {t`Duration`}
              </TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {backups.map((backup) => (
              <BackupRow
                key={backup.id}
                server={server}
                backup={backup}
                backups={backups}
                restoring={restoring}
                blockedId={blockedId}
                removal={removal}
                onChanged={onChanged}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

/** A warning the expansion explains; the row marks it with a symbol. */
function hasWarning(backup: Backup): boolean {
  const entries = backup.entries;
  const ceiling = backup.restorable_entry_ceiling;
  return (
    backup.state === "uncertain" ||
    backup.incomplete ||
    (backup.state === "succeeded" && entries != null && ceiling != null && entries > ceiling)
  );
}

function BackupRow({
  server,
  backup,
  backups,
  restoring,
  blockedId,
  removal,
  onChanged,
}: {
  server: Server;
  backup: Backup;
  backups: readonly Backup[];
  restoring: boolean;
  blockedId: string;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const timeZone = useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone);
  const canDelete = canPerform(user, "server.backups.delete", server);
  const canDownload = canPerform(user, "server.backups.download", server);
  const canRestore = canPerform(user, "server.backups.restore", server);
  const download = useBackupDownload(server.id, backup.id);
  const lockedId = useId();
  const activeId = useId();
  const detailsId = useId();
  const menuRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, menuRef);
  const flow = use(RestoreFlowContext);
  const [expanded, setExpanded] = useState(false);
  const [dialog, setDialog] = useState<"edit" | "delete" | undefined>(undefined);
  const succeeded = backup.state === "succeeded";
  const deleting = backup.deletion_state !== null;
  const running = backup.state === "pending" || backup.state === "running";
  const active = isBackupActive(backup);
  const deleteBlocked = backup.locked || restoring || active;
  const name = backup.name;
  const duration = adminBackupDurationSeconds(backup);
  const dash = <span className="text-muted-foreground">–</span>;
  const failed = backup.state === "failed";
  const warning = hasWarning(backup);
  const offerDownload = canDownload && succeeded;
  const hasMenu = !deleting && (canDelete || offerDownload);

  return (
    <>
      <TableRow data-backup={backup.id} className={cn(stack.row, expanded && "border-b-0")}>
        <TableCell className={cn(stack.cell, stack.wide, "whitespace-nowrap")}>
          <BackupStateBadge state={backup.state} />
        </TableCell>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.wide,
            "min-w-44 py-2 text-sm font-normal whitespace-normal text-foreground",
          )}
        >
          <span className="flex min-w-0 items-start gap-x-2">
            <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
              <span className="font-semibold break-words" data-backup-name="">
                {name}
              </span>
              <BackupBadges backup={backup} withState={false} />
            </span>
            {/* Outside the wrapping group, so it never stands alone on a line. */}
            {(warning || failed) && (
              <span className="mt-0.5 inline-flex shrink-0 items-center" data-row-flag="">
                {failed ? (
                  <CircleAlertIcon aria-hidden="true" className="size-4 text-destructive" />
                ) : (
                  <TriangleAlertIcon aria-hidden="true" className="size-4 text-warning" />
                )}
                <span className="sr-only">
                  {failed ? t`The details say why it failed.` : t`The details hold a warning.`}
                </span>
              </span>
            )}
          </span>
          {backup.state === "running" && (
            <div className="mt-1.5 max-w-72">
              <OperationProgress
                progress={backup.progress}
                label={t`Progress of ${name}`}
                silent={!server.node_online}
              />
            </div>
          )}
          {offerDownload && <DownloadStatus name={name} download={download} menuRef={menuRef} />}
          {/* §3.7 (TASK-0290): the list says this once below; here it only describes the menu entry. */}
          {canDelete && active && !deleting && (
            <div className="sr-only">
              <ActiveBackupNote id={activeId} />
            </div>
          )}
          {canDelete && backup.locked && !active && !deleting && (
            <span id={lockedId} className="sr-only">
              <Trans>Unlock it to delete it.</Trans>
            </span>
          )}
        </TableHead>
        <TableCell
          data-label={t`Size`}
          numeric
          className={cn(stack.cell, !(succeeded && backup.total_bytes !== null) && unknownFact)}
        >
          {succeeded && backup.total_bytes !== null
            ? formatBytes(backup.total_bytes, i18n.locale, units)
            : dash}
        </TableCell>
        <TableCell
          data-label={t`Created`}
          className={cn(
            stack.cell,
            "whitespace-nowrap",
            !(succeeded && backup.total_bytes !== null) &&
              "@min-[22rem]/rows:@max-3xl/rows:col-span-2",
          )}
        >
          <time dateTime={backup.created_at}>
            {formatAdminBackupTime(backup.created_at, i18n.locale, timeZone)}
          </time>
        </TableCell>
        <TableCell
          data-label={t`Duration`}
          numeric
          className={cn(stack.cell, duration === null && unknownFact)}
        >
          {duration !== null ? formatAdminBackupDuration(duration, i18n.locale) : dash}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.wide, stack.actions)}>
          <span className={stack.actionsRow}>
            {!deleting && canRestore && succeeded && (
              <span className={rowToggle.mainAction}>
                <RestoreDialog
                  server={server}
                  backup={backup}
                  backups={backups}
                  disabled={restoring}
                  describedBy={restoring ? blockedId : undefined}
                  onRestored={onChanged}
                />
              </span>
            )}
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => setExpanded((open) => !open)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), rowToggle.button)}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
              <span aria-hidden="true" className={rowToggle.label}>
                {t`Details`}
              </span>
            </button>
            {hasMenu && (
              <span className="contents" {...removal.control(backup.id)}>
                <RowMenu label={t`More actions for ${name}`} triggerRef={menuRef}>
                  {offerDownload && (
                    <DropdownMenuItem
                      disabled={download.state.kind === "preparing"}
                      onClick={() => void download.prepare()}
                    >
                      <DownloadIcon aria-hidden="true" />
                      {download.state.kind === "preparing" ? (
                        <Trans>Preparing…</Trans>
                      ) : (
                        <Trans>Download</Trans>
                      )}
                    </DropdownMenuItem>
                  )}
                  {canDelete && !running && (
                    <DropdownMenuItem onClick={() => setDialog("edit")}>
                      {backup.locked ? (
                        <LockIcon aria-hidden="true" />
                      ) : (
                        <PencilIcon aria-hidden="true" />
                      )}
                      <Trans>Rename or lock</Trans>
                    </DropdownMenuItem>
                  )}
                  {canDelete && (offerDownload || !running) && <DropdownMenuSeparator />}
                  {canDelete && (
                    <DropdownMenuItem
                      variant="destructive"
                      disabled={deleteBlocked}
                      aria-describedby={
                        active
                          ? activeId
                          : backup.locked
                            ? lockedId
                            : restoring
                              ? blockedId
                              : undefined
                      }
                      onClick={() => setDialog("delete")}
                    >
                      <Trash2Icon aria-hidden="true" />
                      <Trans>Delete</Trans>
                    </DropdownMenuItem>
                  )}
                </RowMenu>
              </span>
            )}
          </span>
          {canDelete && !running && !deleting && (
            <EditBackupDialog
              server={server}
              backup={backup}
              onSaved={onChanged}
              open={dialog === "edit"}
              onOpenChange={(open) => setDialog(open ? "edit" : undefined)}
              finalFocus={menuRef}
            />
          )}
          {canDelete && !deleting && (
            <DeleteBackup
              server={server}
              backup={backup}
              onDeleted={async () => {
                removal.removed(backup.id);
                flow.announce(t`The deletion of “${name}” has started.`);
                await onChanged();
              }}
              open={dialog === "delete"}
              onOpenChange={(open) => setDialog(open ? "delete" : undefined)}
              finalFocus={afterRemoval}
            />
          )}
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-backup-details={backup.id}
        className={stack.details}
      >
        <TableCell colSpan={6} className={stack.detailsCell}>
          {expanded && (
            <BackupDetails backup={backup} lockedHint={canDelete && backup.locked && !active} />
          )}
        </TableCell>
      </TableRow>
    </>
  );
}

/** The expansion of one row: notices, facts, left-out paths and the identifiers behind a disclosure. */
function BackupDetails({ backup, lockedHint }: { backup: Backup; lockedHint: boolean }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const number = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const facts: { key: string; label: string; value: ReactNode }[] = [
    {
      key: "created",
      label: t`Created`,
      value: (
        <time dateTime={backup.created_at}>{formatDateTime(backup.created_at, i18n.locale)}</time>
      ),
    },
  ];
  if (backup.finished_at !== null) {
    facts.push({
      key: "finished",
      label: t`Finished`,
      value: (
        <time dateTime={backup.finished_at}>{formatDateTime(backup.finished_at, i18n.locale)}</time>
      ),
    });
  }
  if (backup.state === "succeeded") {
    if (backup.bytes_added !== null) {
      facts.push({
        key: "added",
        label: t`New data`,
        value: formatBytes(backup.bytes_added, i18n.locale, units),
      });
    }
    if (backup.files !== null) {
      facts.push({ key: "files", label: t`Files`, value: number(backup.files) });
    }
  }
  if (backup.snapshot_id !== null) {
    facts.push({
      key: "snapshot",
      label: t`Snapshot`,
      value: <Mono>{shortSnapshotId(backup.snapshot_id)}</Mono>,
    });
  }
  if (backup.attempts > 1) {
    facts.push({ key: "attempts", label: t`Attempts`, value: number(backup.attempts) });
  }
  const shownPatterns = backup.ignored.slice(0, 20);
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm" data-slot="backup-details">
      <BackupNotice backup={backup} />
      {lockedHint && (
        <p className="flex items-center gap-1.5 text-muted-foreground">
          <LockOpenIcon aria-hidden="true" className="size-4 shrink-0" />
          <Trans>Unlock it to delete it.</Trans>
        </p>
      )}
      <dl className="flex flex-wrap gap-x-8 gap-y-2 tabular-nums">
        {facts.map((fact) => (
          <div key={fact.key} className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-xs text-muted-foreground">{fact.label}</dt>
            <dd className="min-w-0 break-words">{fact.value}</dd>
          </div>
        ))}
      </dl>
      <div className="flex min-w-0 flex-col gap-1">
        <p className="text-xs text-muted-foreground">{t`Left out`}</p>
        {backup.ignored.length === 0 ? (
          <p className="text-muted-foreground">{t`No paths were left out.`}</p>
        ) : (
          <ul className="flex min-w-0 flex-wrap gap-1.5" aria-label={t`Left out`}>
            {shownPatterns.map((pattern, index) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: patterns may repeat; order is stable.
              <li key={index} className="max-w-full rounded-sm border bg-card px-1.5 py-0.5">
                <Mono>{pattern}</Mono>
              </li>
            ))}
            {backup.ignored.length > shownPatterns.length && (
              <li className="px-1.5 py-0.5 text-xs text-muted-foreground">
                {t`and ${number(backup.ignored.length - shownPatterns.length)} more`}
              </li>
            )}
          </ul>
        )}
      </div>
      {backup.state === "succeeded" && <BackupChecksums backup={backup} />}
      <Disclosure label={<Trans>Technical details</Trans>}>
        <dl className="grid pt-2 pl-5.5 min-w-0 gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)]">
          <dt className="text-xs text-muted-foreground">{t`Backup ID`}</dt>
          <dd className="min-w-0">
            <Mono>{backup.id}</Mono>
          </dd>
          {backup.snapshot_id !== null && (
            <>
              <dt className="text-xs text-muted-foreground">{t`Snapshot ID`}</dt>
              <dd className="min-w-0">
                <Mono>{backup.snapshot_id}</Mono>
              </dd>
            </>
          )}
        </dl>
      </Disclosure>
    </div>
  );
}

/**
 * The download of one backup (D37, D82) starts from the row menu; preparing,
 * the save button and its expiry show under the name. The status line is
 * always mounted so screen readers hear each change.
 */
function DownloadStatus({
  name,
  download,
  menuRef,
}: {
  name: string;
  download: ReturnType<typeof useBackupDownload>;
  menuRef: FocusTarget;
}) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const { state, prepare, save, cancel } = download;
  // The button of a state goes away with it: Cancel, Save the file.
  const actionRef = useRef<HTMLSpanElement>(null);
  const action = useFocusTarget(() => actionRef.current?.querySelector("button") ?? null);
  const keeper = useFocusKeeper(action, menuRef);
  let status = "";
  let control: ReactNode = null;
  let note: ReactNode = null;
  let file: DownloadFile | undefined;
  switch (state.kind) {
    case "idle":
      break;
    case "started":
      status = state.file.resumable
        ? t`The download has started. If it breaks off, continue it in your browser's download list.`
        : t`The download has started.`;
      file = state.file;
      break;
    case "preparing":
      control = state.cancelable && (
        <Button
          size="sm"
          variant="outline"
          onClick={() => void cancel()}
          aria-label={t`Cancel the preparation of ${name}`}
        >
          <Trans>Cancel</Trans>
        </Button>
      );
      status = state.cancelError ?? t`The node is preparing the download of ${name}.`;
      // Outside the status line: it changes every second.
      if (state.written !== undefined) {
        const written = formatBytes(state.written, i18n.locale, units);
        note = <span data-download-progress="">{t`${written} written so far.`}</span>;
      }
      break;
    case "canceled":
      status = state.onNode
        ? t`The preparation was canceled.`
        : t`This panel cannot stop the node yet: it finishes the preparation, and the unused link expires.`;
      break;
    case "ready": {
      const until = formatDateTime(state.expiresAt, i18n.locale);
      file = state.file;
      control = (
        <Button size="sm" onClick={save} aria-label={t`Save the file of ${name}`}>
          <DownloadIcon aria-hidden="true" />
          <Trans>Save the file</Trans>
        </Button>
      );
      status = t`The download of ${name} is ready until ${until}.`;
      if (file.resumable) {
        const size = file.bytes !== undefined ? formatBytes(file.bytes, i18n.locale, units) : "";
        note = (
          <span data-download-resumable="true">
            {size !== "" && <>{size}. </>}
            <Trans>An interrupted download can be continued.</Trans>
          </span>
        );
      } else {
        note = (
          <span data-download-resumable="false">
            <Trans>If the download breaks off, it starts again from the beginning.</Trans>
          </span>
        );
      }
      break;
    }
    case "expired":
      control = (
        <Button size="sm" variant="outline" onClick={() => void prepare()}>
          <DownloadIcon aria-hidden="true" />
          <Trans>Prepare again</Trans>
        </Button>
      );
      status = t`The download link of ${name} expired. Prepare it again.`;
      break;
    case "failed":
      control = (
        <Button size="sm" variant="outline" onClick={() => void prepare()}>
          <DownloadIcon aria-hidden="true" />
          <Trans>Try the download again</Trans>
        </Button>
      );
      status = state.message;
      break;
  }
  const failed =
    state.kind === "failed" || (state.kind === "preparing" && state.cancelError !== undefined);
  return (
    <div className={cn("flex min-w-0 flex-col gap-1", state.kind !== "idle" && "mt-1.5")}>
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1" {...keeper}>
        <span ref={actionRef} className="contents">
          {control}
        </span>
        <p
          role="status"
          className={cn(
            "text-xs break-words empty:sr-only",
            failed ? "text-destructive" : "text-muted-foreground",
          )}
        >
          {status}
        </p>
        {note !== null && <p className="text-xs text-muted-foreground tabular-nums">{note}</p>}
      </div>
      {file?.sha256 !== undefined && (
        <div className="flex min-w-0 flex-col gap-0.5 text-xs text-muted-foreground">
          <p className="flex min-w-0 items-start gap-1.5" data-download-sha256="">
            <span className="min-w-0">
              SHA-256: <Mono>{file.sha256}</Mono>
            </span>
            <CopyButton
              value={file.sha256}
              label={t`Copy the checksum of the download file`}
              iconOnly
              className="-my-1.5"
            />
          </p>
          <p className="max-w-[70ch]">
            <FileChecksumHelp />
          </p>
        </div>
      )}
    </div>
  );
}

const ignoredHelp = (count: number, bytes: number) => ({ count, bytes });

function CreateBackupDialog({
  server,
  disabled,
  describedBy,
  onCreated,
}: {
  server: Server;
  disabled: boolean;
  describedBy: string | undefined;
  onCreated: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const id = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const canLock = canPerform(user, "server.backups.delete", server);
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState<{ name?: string; ignored?: string; locked?: string }>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const limits = ignoredHelp(IGNORE_PATTERNS_MAX, IGNORE_PATTERN_BYTES_MAX);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const name = String(data.get("name") ?? "").trim();
    const ignored = parseIgnored(String(data.get("ignored") ?? ""));
    const locked = canLock && data.get("locked") === "on";
    const next: typeof errors = {};
    if (nameLength(name) > BACKUP_NAME_MAX) next.name = t`Enter at most 191 characters.`;
    const ignoredProblem = checkIgnored(ignored);
    if (ignoredProblem?.kind === "too_many") {
      next.ignored = t`Enter at most ${n(limits.count)} patterns.`;
    } else if (ignoredProblem?.kind === "too_long") {
      const line = n(ignoredProblem.line);
      next.ignored = t`Line ${line} is longer than ${n(limits.bytes)} bytes.`;
    }
    setErrors(next);
    setFormError(undefined);
    if (Object.keys(next).length > 0) {
      const field = next.name !== undefined ? "name" : "ignored";
      event.currentTarget.querySelector<HTMLElement>(`[name="${field}"]`)?.focus();
      return;
    }
    setPending(true);
    try {
      const created = await unwrap(
        api.POST("/api/client/servers/{server_id}/backups", {
          params: { path: { server_id: server.id } },
          body: {
            ...(name !== "" ? { name } : {}),
            ...(ignored.length > 0 ? { ignored } : {}),
            ...(locked ? { locked: true } : {}),
          },
        }),
      );
      setOpen(false);
      setStatus(t`The backup “${created.name}” was started.`);
      await onCreated();
    } catch (error) {
      if (error instanceof ApiError && error.code === "validation_failed") {
        const mapped: typeof errors = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          if (fieldError.pointer === "/name")
            mapped.name = t`Enter a name with 1 to 191 characters.`;
          else if (fieldError.pointer.startsWith("/ignored")) {
            const index = /^\/ignored\/(\d+)$/.exec(fieldError.pointer)?.[1];
            mapped.ignored =
              index !== undefined
                ? t`Line ${n(Number(index) + 1)} is not a valid pattern.`
                : t`The ignore list is not valid.`;
          } else if (fieldError.pointer === "/locked") {
            mapped.locked = t`You may not lock backups.`;
          } else unmapped = true;
        }
        setErrors(mapped);
        if (unmapped || Object.keys(mapped).length === 0) {
          setFormError(failureText(i18n, error, ""));
        }
      } else {
        setFormError(
          failureText(
            i18n,
            error,
            t`The backup could not be created. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  const described = (field: "name" | "ignored" | "locked", hint = true) =>
    [
      hint ? `${id}-${field}-hint` : undefined,
      errors[field] !== undefined ? `${id}-${field}-error` : undefined,
    ]
      .filter((value) => value !== undefined)
      .join(" ") || undefined;

  return (
    <div className="flex flex-col items-start gap-1 sm:items-end">
      <Dialog
        open={open}
        onOpenChange={(next) => {
          setOpen(next);
          if (next) {
            setErrors({});
            setFormError(undefined);
            setStatus("");
          }
        }}
      >
        <DialogTrigger
          ref={triggerRef}
          disabled={disabled}
          {...(describedBy !== undefined ? { "aria-describedby": describedBy } : {})}
          render={<Button />}
        >
          <PlusIcon aria-hidden="true" />
          <Trans>Create backup</Trans>
        </DialogTrigger>
        <DialogContent size="md" finalFocus={triggerRef}>
          <DialogTitle>{t`Create a backup of ${server.name}`}</DialogTitle>
          <DialogDescription>
            <Trans>
              The backup runs on the node in the background; the server keeps running. Files that
              change while it runs may be saved in an intermediate state.
            </Trans>
          </DialogDescription>
          <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
            {formError !== undefined && (
              <Alert variant="destructive">
                <CircleAlertIcon aria-hidden="true" />
                <AlertDescription>{formError}</AlertDescription>
              </Alert>
            )}
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-name`}>
                <Trans>Name (optional)</Trans>
              </Label>
              <Input
                id={`${id}-name`}
                name="name"
                autoComplete="off"
                maxLength={BACKUP_NAME_MAX * 2}
                className="h-10"
                aria-invalid={errors.name !== undefined}
                aria-describedby={described("name")}
              />
              <p id={`${id}-name-hint`} className="text-sm text-muted-foreground">
                <Trans>Up to 191 characters. Empty: “Backup at” with the current time (UTC).</Trans>
              </p>
              {errors.name !== undefined && (
                <p id={`${id}-name-error`} className="text-sm text-destructive">
                  {errors.name}
                </p>
              )}
            </div>
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-ignored`}>
                <Trans>Files to leave out (optional)</Trans>
              </Label>
              <textarea
                id={`${id}-ignored`}
                name="ignored"
                rows={4}
                spellCheck={false}
                autoComplete="off"
                translate="no"
                placeholder={"logs/\n*.tmp"}
                className={`${textareaClass} font-mono`}
                aria-invalid={errors.ignored !== undefined}
                aria-describedby={described("ignored")}
              />
              <p id={`${id}-ignored-hint`} className="text-sm text-muted-foreground">
                <Trans>
                  One pattern per line, like in .gitignore; a line starting with ! keeps files.
                  Patterns of the server's .halvoignore file apply too.
                </Trans>
              </p>
              {errors.ignored !== undefined && (
                <p id={`${id}-ignored-error`} className="text-sm text-destructive">
                  {errors.ignored}
                </p>
              )}
            </div>
            {canLock && (
              <div className="flex flex-col gap-1">
                <Label htmlFor={`${id}-locked`} className="w-fit cursor-pointer leading-snug">
                  <input
                    id={`${id}-locked`}
                    name="locked"
                    type="checkbox"
                    className={checkboxClass}
                    aria-describedby={described("locked")}
                  />
                  <Trans>Lock the backup</Trans>
                </Label>
                <p id={`${id}-locked-hint`} className="text-sm text-muted-foreground">
                  <Trans>A locked backup cannot be deleted until it is unlocked.</Trans>
                </p>
                {errors.locked !== undefined && (
                  <p id={`${id}-locked-error`} className="text-sm text-destructive">
                    {errors.locked}
                  </p>
                )}
              </div>
            )}
            <DialogFooter>
              <DialogClose render={<Button type="button" variant="outline" />}>
                <Trans>Cancel</Trans>
              </DialogClose>
              <Button type="submit" aria-disabled={pending} aria-busy={pending}>
                {pending ? <Trans>Starting…</Trans> : <Trans>Start backup</Trans>}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </div>
  );
}

function EditBackupDialog({
  server,
  backup,
  onSaved,
  open,
  onOpenChange,
  finalFocus,
}: {
  server: Server;
  backup: Backup;
  onSaved: () => Promise<void>;
  /** TASK-0303: opened from the row menu, so the dialog is controlled. */
  open: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: RefObject<HTMLElement | null>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const setOpen = onOpenChange;
  const [pending, setPending] = useState(false);
  const [nameError, setNameError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const name = backup.name;

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const nextName = String(data.get("name") ?? "").trim();
    const locked = data.get("locked") === "on";
    if (nextName === "" || nameLength(nextName) > BACKUP_NAME_MAX) {
      setNameError(t`Enter a name with 1 to 191 characters.`);
      event.currentTarget.querySelector<HTMLElement>('[name="name"]')?.focus();
      return;
    }
    setNameError(undefined);
    setFormError(undefined);
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/client/servers/{server_id}/backups/{backup_id}", {
          params: { path: { server_id: server.id, backup_id: backup.id } },
          body: {
            ...(nextName !== backup.name ? { name: nextName } : {}),
            ...(locked !== backup.locked ? { locked } : {}),
          },
        }),
      );
      setOpen(false);
      await onSaved();
    } catch (error) {
      if (error instanceof ApiError && error.fieldErrors.some((f) => f.pointer === "/name")) {
        setNameError(t`Enter a name with 1 to 191 characters.`);
      } else {
        setFormError(failureText(i18n, error, t`The change could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        setNameError(undefined);
        setFormError(undefined);
      }}
    >
      <DialogContent size="sm" finalFocus={finalFocus}>
        <DialogTitle>{t`Edit ${name}`}</DialogTitle>
        <DialogDescription>
          <Trans>A locked backup cannot be deleted and is never removed to make room.</Trans>
        </DialogDescription>
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
          {formError !== undefined && (
            <Alert variant="destructive">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription>{formError}</AlertDescription>
            </Alert>
          )}
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-name`}>
              <Trans>Name</Trans>
            </Label>
            <Input
              id={`${id}-name`}
              name="name"
              defaultValue={backup.name}
              autoComplete="off"
              className="h-10"
              aria-invalid={nameError !== undefined}
              aria-describedby={nameError !== undefined ? `${id}-name-error` : undefined}
            />
            {nameError !== undefined && (
              <p id={`${id}-name-error`} className="text-sm text-destructive">
                {nameError}
              </p>
            )}
          </div>
          <Label htmlFor={`${id}-locked`} className="w-fit cursor-pointer leading-snug">
            <input
              id={`${id}-locked`}
              name="locked"
              type="checkbox"
              defaultChecked={backup.locked}
              className={checkboxClass}
            />
            <Trans>Locked</Trans>
          </Label>
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-disabled={pending} aria-busy={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function DeleteBackup({
  server,
  backup,
  onDeleted,
  open,
  onOpenChange,
  finalFocus,
}: {
  server: Server;
  backup: Backup;
  onDeleted: () => Promise<void>;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: FocusTarget;
}) {
  const { t, i18n } = useLingui();
  const name = backup.name;

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/backups/{backup_id}", {
          params: { path: { server_id: server.id, backup_id: backup.id } },
        }),
      );
      await onDeleted();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The backup could not be deleted. Try again.`);
    }
  }

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      finalFocus={finalFocus}
      title={t`Delete ${name}?`}
      description={
        <Trans>The backup is removed from the backup storage. This cannot be undone.</Trans>
      }
      confirmLabel={t`Delete backup`}
      pendingLabel={t`Deleting…`}
      destructive
      onConfirm={remove}
    />
  );
}

/**
 * The restore dialog (SPEC-0006 D32; SPEC-0015 D38/D39, TASK-0456): the route
 * from now back to the backup's waymark, how the files are restored, the
 * preselected safety rope (restoreBackupWithSafetyBackup) and "what changes".
 * Without the rope it is the plain restore, drawn as the destructive action.
 */
function RestoreDialog({
  server,
  backup,
  backups,
  disabled,
  describedBy,
  onRestored,
  triggerLabel,
}: {
  server: Server;
  backup: Backup;
  /** The server's backups: the rope needs a free slot. */
  backups: readonly Backup[];
  disabled: boolean;
  describedBy: string | undefined;
  onRestored: () => Promise<void>;
  /** A visible label instead of "Restore" (the way back after a safety restore). */
  triggerLabel?: string;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const id = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  // After a start the trigger is disabled (the server is restoring) or gone
  // (the way back): focus goes to the page's restore status line.
  const flow = use(RestoreFlowContext);
  const [started, setStarted] = useState(false);
  const [open, setOpen] = useState(false);
  const [mode, setMode] = useState<"merge" | "replace">("merge");
  const [confirmed, setConfirmed] = useState(false);
  // S1: the panel's 409 backup_limit_reached counts like a full list until
  // the dialog opens again.
  const [quotaFull, setQuotaFull] = useState(false);
  const listed = ropeFor(server, backups, canPerform(user, "server.backups.create", server));
  const rope: Rope =
    quotaFull && listed.kind === "available"
      ? { kind: "full", limit: server.backup_limit ?? listed.usedAfter - 1 }
      : listed;
  // The person's choice. B1: it never follows availability silently; when
  // the rope becomes unavailable after it was chosen, the submit is blocked
  // until the person explicitly continues without a backup.
  const [roped, setRoped] = useState(rope.kind === "available");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const name = backup.name;
  const running = server.runtime_state !== "offline";
  const withRope = roped;
  const ropeLost = roped && rope.kind !== "available";

  function chooseRope(next: boolean) {
    setRoped(next);
    // A replace confirmed with a safety backup is not confirmed without one.
    setConfirmed(false);
    setError(undefined);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (ropeLost) {
      setError(
        t`The current state can no longer be backed up first. Continue without a backup or cancel.`,
      );
      return;
    }
    if (mode === "replace" && !confirmed) {
      setError(t`Confirm that all current files are replaced.`);
      return;
    }
    // B2: one start per server, across every row and the way back.
    if (flow.inFlight.current) {
      setError(t`A restore of this server is being started. Wait until it has started.`);
      return;
    }
    flow.inFlight.current = true;
    setPending(true);
    setError(undefined);
    const path = { server_id: server.id, backup_id: backup.id };
    try {
      if (withRope) {
        await unwrap(
          api.POST("/api/client/servers/{server_id}/backups/{backup_id}/restore-with-backup", {
            params: { path },
            body: { mode },
          }),
        );
      } else {
        await unwrap(
          api.POST("/api/client/servers/{server_id}/backups/{backup_id}/restore", {
            params: { path },
            body: { mode },
          }),
        );
      }
      setStarted(true);
      setOpen(false);
      flow.announce(
        withRope
          ? t`The current state is being backed up; then “${name}” is restored.`
          : t`The restore of “${name}” was started.`,
      );
      // The way back's dialog unmounts with its notice: focus the status line
      // unless the dialog's close already put focus somewhere real.
      const active = document.activeElement;
      if (active === null || active === document.body || !active.isConnected) {
        flow.statusRef.current?.focus();
      }
      await onRestored();
      const after = document.activeElement;
      if (after === null || after === document.body || !after.isConnected) {
        flow.statusRef.current?.focus();
      }
    } catch (failure) {
      if (withRope && failure instanceof ApiError && failure.code === "backup_limit_reached") {
        setQuotaFull(true);
        void onRestored();
      }
      setError(failureText(i18n, failure, t`The restore could not be started. Try again.`));
    } finally {
      flow.inFlight.current = false;
      setPending(false);
    }
  }

  const label = triggerLabel ?? t`Restore`;
  return (
    <div className="flex flex-col items-start gap-1">
      <Dialog
        open={open}
        onOpenChange={(next) => {
          setOpen(next);
          if (next) {
            setMode("merge");
            setConfirmed(false);
            setQuotaFull(false);
            setRoped(listed.kind === "available");
            setError(undefined);
            setStarted(false);
          }
        }}
      >
        <DialogTrigger
          ref={triggerRef}
          disabled={disabled}
          aria-label={triggerLabel ?? t`Restore ${name}`}
          {...(describedBy !== undefined ? { "aria-describedby": describedBy } : {})}
          render={<Button variant="outline" size="sm" className="pointer-coarse:h-11" />}
        >
          <ArchiveRestoreIcon aria-hidden="true" />
          {label}
        </DialogTrigger>
        <DialogContent
          size="md"
          finalFocus={started ? flow.statusRef : triggerRef}
          onKeyDown={wrapTab}
          // Review B3: below sm the footer stacks its two buttons; keep a
          // focused field clear of it (WCAG 2.4.11).
          className="max-sm:scroll-pb-40"
        >
          {/* Review B3: a short title (as in the mockup); the backup's name, however
              long, is the waymark's heading, so the sticky title never grows over
              a focused field at 320 px. */}
          <DialogTitle>{t`Restore this backup?`}</DialogTitle>
          <DialogDescription>{t`${server.name} goes back to this waymark.`}</DialogDescription>
          <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
            <Waymarks server={server} backup={backup} />
            <fieldset className="flex flex-col gap-3">
              <legend className="mb-2 font-medium">
                <Trans>How should the files be restored?</Trans>
              </legend>
              <ModeOption
                id={`${id}-merge`}
                checked={mode === "merge"}
                onSelect={() => setMode("merge")}
                label={t`Merge`}
                hint={t`Files of the backup overwrite files with the same name. Files that are not in the backup stay.`}
              />
              <ModeOption
                id={`${id}-replace`}
                checked={mode === "replace"}
                onSelect={() => setMode("replace")}
                label={t`Replace`}
                hint={t`All current files are replaced: afterwards the server holds exactly the files of the backup. Files created since then are lost.`}
              />
            </fieldset>
            {mode === "replace" && (
              <Label htmlFor={`${id}-confirm`} className="w-fit cursor-pointer leading-snug">
                <input
                  id={`${id}-confirm`}
                  type="checkbox"
                  className={checkboxClass}
                  checked={confirmed}
                  onChange={(event) => setConfirmed(event.currentTarget.checked)}
                />
                <Trans>I understand that all current files are replaced.</Trans>
              </Label>
            )}
            <RopeOption
              id={`${id}-rope`}
              rope={rope}
              checked={roped && rope.kind === "available"}
              lost={ropeLost}
              onChange={chooseRope}
              onContinueWithout={() => chooseRope(false)}
              onManage={
                canPerform(user, "server.backups.delete", server) ? () => setOpen(false) : undefined
              }
            />
            <ComparisonDisclosure server={server} backup={backup} mode={mode} />
            <p className="flex gap-2 text-sm text-muted-foreground">
              <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <span>
                {running ? (
                  <Trans>
                    The server is stopped first. While the restore runs it cannot be started and its
                    files cannot be changed.
                  </Trans>
                ) : (
                  <Trans>
                    While the restore runs the server cannot be started and its files cannot be
                    changed.
                  </Trans>
                )}
              </span>
            </p>
            {error !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {error}
              </p>
            )}
            <DialogFooter>
              <DialogClose render={<Button type="button" variant="outline" />}>
                <Trans>Cancel</Trans>
              </DialogClose>
              <Button
                type="submit"
                variant={withRope ? "default" : "destructive-solid"}
                aria-disabled={pending}
                aria-busy={pending}
              >
                {pending ? (
                  <Trans>Starting…</Trans>
                ) : withRope ? (
                  mode === "replace" ? (
                    <Trans>Back up, then replace all files</Trans>
                  ) : (
                    <Trans>Back up, then merge files</Trans>
                  )
                ) : mode === "replace" ? (
                  <Trans>Replace all files without a backup</Trans>
                ) : (
                  <Trans>Merge files without a backup</Trans>
                )}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </div>
  );
}

function ModeOption({
  id,
  checked,
  onSelect,
  label,
  hint,
}: {
  id: string;
  checked: boolean;
  onSelect: () => void;
  label: string;
  hint: string;
}) {
  return (
    <div className="flex items-start gap-2">
      <input
        id={id}
        type="radio"
        name="mode"
        checked={checked}
        onChange={onSelect}
        className={`${checkboxClass} mt-0.5`}
        aria-describedby={`${id}-hint`}
      />
      <div className="flex min-w-0 flex-col gap-0.5">
        <Label htmlFor={id} className="cursor-pointer">
          {label}
        </Label>
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      </div>
    </div>
  );
}
