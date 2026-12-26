// TASK-0290 (P-08): every backup of the instance as one framed table instead
// of a stack of cards. A summary strip on top, one row per backup with its
// state, name, server, target, size, files, creation time and duration, a
// row menu with the admin actions and an expansion with the details
// (snapshot, left-out paths, unreadable files, notices). Raw identifiers sit
// behind a disclosure (audit §3.2). Below a 48 rem wide container the table
// stacks into one block per backup (MWG responsive-table); the size and the
// creation time sort the loaded rows (MWG sortable-table); the row menu is
// Base UI's menu (MWG menu).

import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import {
  ArchiveRestoreIcon,
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  CircleAlertIcon,
  KeyRoundIcon,
  PencilIcon,
  ServerIcon,
  Trash2Icon,
  XCircleIcon,
} from "lucide-react";
import { type ReactNode, useId, useRef, useState, useSyncExternalStore } from "react";
import { buttonVariants } from "@/components/ui/button";
import {
  DropdownMenuItem,
  DropdownMenuLinkItem,
  DropdownMenuSeparator,
} from "@/components/ui/dropdown-menu";
import { RowMenu } from "@/components/ui/row-menu";
import { StateMark } from "@/components/ui/state-mark";
import {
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
import {
  AdminBackupsConfirmDialog,
  AdminBackupsEditDialog,
  AdminBackupsRestoreDialog,
} from "@/features/backups/admin-backups-dialogs";
import {
  type AdminBackupsSort,
  type AdminBackupsSortKey,
  type AdminBackupsSummary,
  adminBackupDurationSeconds,
  adminBackupSize,
  formatAdminBackupDuration,
  formatAdminBackupTime,
} from "@/features/backups/admin-backups-model";
import { canForceFail, isBackupActive, shortSnapshotId } from "@/features/backups/backup-model";
import {
  BackupBadges,
  BackupNotice,
  BackupStateBadge,
  useTargetKindLabel,
} from "@/features/backups/backup-ui";
import {
  isNodeLost,
  MoveRepositoryDialog,
  useCanMoveRepositories,
} from "@/features/backups/move-repository";
import { useAllNodes } from "@/features/nodes/node-queries";
import { Pill } from "@/features/resources/resource-ui";
import {
  pageHeading,
  type RemovalFocus,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { type AdminBackup, api, unwrap } from "@/lib/api";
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

// The stacked layout (MWG responsive-table): below 48 rem of container width
// the head row is hidden and a row reads as two lines: the name with the
// actions on the right, then state, server, size and time in one wrapping
// line. Everything else, and every value a row does not have, is left to the
// details, so a phone shows a list and not a form per entry.
// TASK-0306: the backup targets table stacks the same way.
export const backupTableStack = {
  table: "@max-3xl/backups:block",
  head: "@max-3xl/backups:hidden",
  body: "@max-3xl/backups:block",
  row: "@max-3xl/backups:relative @max-3xl/backups:flex @max-3xl/backups:flex-wrap @max-3xl/backups:items-center @max-3xl/backups:gap-x-3 @max-3xl/backups:gap-y-1 @max-3xl/backups:px-4 @max-3xl/backups:py-3",
  cell: "@max-3xl/backups:block @max-3xl/backups:w-auto @max-3xl/backups:min-w-0 @max-3xl/backups:max-w-full @max-3xl/backups:p-0 pointer-coarse:@max-3xl/backups:p-0 @max-3xl/backups:text-left @max-3xl/backups:text-[13px] @max-3xl/backups:whitespace-normal",
  /** The first line; it leaves room for the actions beside it. */
  name: "@max-3xl/backups:-order-1 @max-3xl/backups:min-h-7 @max-3xl/backups:w-full @max-3xl/backups:pr-24 pointer-coarse:@max-3xl/backups:min-h-8 pointer-coarse:@max-3xl/backups:pr-26",
  actions:
    "@max-3xl/backups:absolute @max-3xl/backups:top-1 @max-3xl/backups:right-2 @max-3xl/backups:w-auto",
  /** Columns that only the details show in the stacked layout. */
  away: "@max-3xl/backups:hidden",
} as const;
const stack = {
  ...backupTableStack,
  // Nine columns: a tighter table keeps the row menu inside the frame at 1440 px in German.
  cell: cn(
    backupTableStack.cell,
    "@3xl/backups:px-2 @3xl/backups:first:pl-4 xl:@3xl/backups:first:pl-5.75",
  ),
};
// Between the stacked list and the full table (1024 and 1280 px screens) these
// columns leave first, so the row menu stays in view; the row's details show
// them then, and in the stacked list.
const column = {
  extra: "@3xl/backups:@max-[67rem]/backups:hidden",
  target: "@3xl/backups:@max-[56rem]/backups:hidden",
};
const detailOnly = {
  extra: "@min-[67rem]/backups:hidden",
  target: "@min-[56rem]/backups:hidden",
};
const headClass = "@3xl/backups:px-2 @3xl/backups:first:pl-4 xl:@3xl/backups:first:pl-5.75";

/**
 * What the listed backups add up to, at the end of the result line: quiet
 * label and value pairs; only failed backups stand out.
 */
export function AdminBackupsSummaryLine({ summary }: { summary: AdminBackupsSummary }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const number = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const items: {
    key: string;
    label: string;
    value: string;
    mark?: "installing" | "error" | undefined;
    zero: boolean;
    bad?: boolean;
  }[] = [
    {
      key: "size",
      label: t`Total size`,
      value: formatBytes(summary.totalBytes, i18n.locale, units),
      zero: summary.totalBytes === 0,
    },
    {
      key: "active",
      label: t`In progress`,
      value: number(summary.active),
      mark: summary.active > 0 ? "installing" : undefined,
      zero: summary.active === 0,
    },
    {
      key: "failed",
      label: t`Failed`,
      value: number(summary.failed),
      mark: summary.failed > 0 ? "error" : undefined,
      zero: summary.failed === 0,
      bad: summary.failed > 0,
    },
    { key: "locked", label: t`Locked`, value: number(summary.locked), zero: summary.locked === 0 },
  ];
  return (
    <section aria-label={t`Summary`} data-summary-line="" className="min-w-0">
      <dl className="flex min-w-0 flex-wrap gap-x-5 gap-y-1 text-sm">
        {items.map((item) => (
          <div key={item.key} className="flex min-w-0 items-center gap-1.5" data-summary={item.key}>
            {item.mark !== undefined && <StateMark state={item.mark} />}
            <dt className="min-w-0 break-words text-muted-foreground">{item.label}</dt>
            <dd
              className={cn(
                "font-semibold",
                item.zero && "font-normal text-muted-foreground",
                item.bad === true && "text-destructive",
              )}
            >
              {item.value}
            </dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

export function AdminBackupsTable({
  backups,
  sort,
  onSort,
  partial,
  onChanged,
  onAnnounce,
}: {
  backups: readonly AdminBackup[];
  sort: AdminBackupsSort;
  onSort: (key: AdminBackupsSortKey) => void;
  partial: boolean;
  onChanged: () => Promise<void>;
  onAnnounce: (message: string) => void;
}) {
  const { t } = useLingui();
  const captionId = useId();
  const removal = useRemovalFocus(pageHeading);
  const sortHeader = (key: AdminBackupsSortKey, label: string, numeric: boolean) => {
    const active = sort.key === key;
    const Icon = sort.direction === "ascending" ? ArrowUpIcon : ArrowDownIcon;
    return (
      <TableHead
        scope="col"
        numeric={numeric}
        aria-sort={active ? sort.direction : undefined}
        className="px-0 py-0"
      >
        <button
          type="button"
          onClick={() => onSort(key)}
          data-sort-key={key}
          className={cn(
            "inline-flex min-h-8 w-full items-center gap-1 rounded-sm px-3 py-2 text-[13px] leading-5 font-medium whitespace-nowrap @3xl/backups:px-2 text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-[-2px] focus-visible:outline-ring",
            // The arrow stands on the inner side: the label ends where the numbers end.
            numeric && "flex-row-reverse justify-start",
            active && "text-foreground",
          )}
        >
          {label}
          <Icon
            aria-hidden="true"
            className={cn("size-3.5 shrink-0", active ? "opacity-100" : "opacity-0")}
          />
        </button>
      </TableHead>
    );
  };
  return (
    <div className="@container/backups min-w-0">
      <TableFrame role="region" aria-labelledby={captionId} tabIndex={0}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {partial ? t`Backups, sorting covers the loaded rows` : t`Backups`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col" className={headClass}>{t`State`}</TableHead>
              <TableHead scope="col" className={headClass}>{t`Name`}</TableHead>
              <TableHead scope="col" className={headClass}>{t`Server`}</TableHead>
              <TableHead scope="col" className={cn(headClass, column.target)}>
                {t`Target`}
              </TableHead>
              {sortHeader("size", t`Size`, true)}
              <TableHead scope="col" numeric className={cn(headClass, column.extra)}>
                {t`Files`}
              </TableHead>
              {sortHeader("created", t`Created`, false)}
              <TableHead scope="col" numeric className={cn(headClass, column.extra)}>
                {t`Duration`}
              </TableHead>
              <TableHead scope="col" className={headClass}>
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {backups.map((backup) => (
              <AdminBackupsRow
                key={backup.id}
                backup={backup}
                removal={removal}
                onChanged={onChanged}
                onAnnounce={onAnnounce}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function AdminBackupsRow({
  backup,
  removal,
  onChanged,
  onAnnounce,
}: {
  backup: AdminBackup;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
  onAnnounce: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const timeZone = useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone);
  const kindLabel = useTargetKindLabel();
  const [expanded, setExpanded] = useState(false);
  const detailsId = useId();
  const name = backup.name;
  const size = adminBackupSize(backup);
  const files = backup.state === "succeeded" ? backup.files : null;
  const duration = adminBackupDurationSeconds(backup);
  const orphan = backup.orphaned || backup.server_id === null;
  const dash = <span className="text-muted-foreground">–</span>;
  // D115: an orphaned gateway repository of a lost node can move to another node;
  // the row says so where it is seen, not only in the expansion.
  const movableKind =
    useCanMoveRepositories() && backup.orphaned && backup.target_kind !== "node_local";
  const nodes = useAllNodes(movableKind);
  const node = nodes.nodes.find((candidate) => candidate.id === backup.node_id);
  const movable =
    movableKind &&
    node !== undefined &&
    isNodeLost(node, Date.now()) &&
    backup.deletion_state === null;

  return (
    <>
      <TableRow data-backup={backup.id} className={cn(stack.row, expanded && "border-b-0")}>
        <TableCell className={cn(stack.cell, "whitespace-nowrap")}>
          <BackupStateBadge state={backup.state} />
        </TableCell>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.name,
            "min-w-44 py-2 text-sm font-normal @max-3xl/backups:text-sm whitespace-normal text-foreground",
          )}
        >
          {/* TASK-0314: one line like the server's backup table; why it
              failed is in the details (the row flag says so). */}
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <span className="font-semibold break-words">{name}</span>
            <BackupBadges backup={backup} withState={false} />
            {backup.state === "failed" && (
              <span className="inline-flex items-center" data-row-flag="">
                <CircleAlertIcon aria-hidden="true" className="size-4 text-destructive" />
                <span className="sr-only">{t`The details say why it failed.`}</span>
              </span>
            )}
          </span>
          {movable && (
            <div
              className="mt-2 flex flex-col items-start gap-1.5 @max-3xl/backups:-mr-20"
              data-node-lost=""
            >
              <span className="block text-xs break-words text-muted-foreground">
                <Trans>The node of this backup is lost.</Trans>
              </span>
              <MoveRepositoryDialog
                repositoryId={backup.repository_id}
                nodeId={backup.node_id}
                label={name}
                onMoved={onAnnounce}
              />
            </div>
          )}
        </TableHead>
        <TableCell className={cn(stack.cell, "max-w-56 min-w-28")}>
          <span className="flex min-w-0 flex-wrap items-center gap-1.5">
            {orphan ? (
              <span className="break-words hyphens-manual">{backup.origin_server_name}</span>
            ) : (
              <Link
                to="/admin/servers/$serverId"
                params={{ serverId: backup.server_id ?? "" }}
                className="inline-block rounded-sm py-0.5 @max-3xl/backups:py-[3px] font-medium break-words underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
              >
                {backup.origin_server_name}
              </Link>
            )}
            {backup.orphaned && (
              <Pill tone="warn" data-badge="orphaned">
                {t`Deleted`}
              </Pill>
            )}
          </span>
        </TableCell>
        <TableCell
          className={cn(
            stack.cell,
            column.target,
            stack.away,
            "whitespace-nowrap text-muted-foreground",
          )}
        >
          {kindLabel(backup.target_kind)}
        </TableCell>
        <TableCell
          numeric
          className={cn(
            stack.cell,
            size === null && stack.away,
            "@max-3xl/backups:text-muted-foreground",
          )}
        >
          {size !== null ? formatBytes(size, i18n.locale, units) : dash}
        </TableCell>
        <TableCell numeric className={cn(stack.cell, column.extra, stack.away)}>
          {files !== null ? new Intl.NumberFormat(i18n.locale).format(files) : dash}
        </TableCell>
        <TableCell
          className={cn(stack.cell, "whitespace-nowrap @max-3xl/backups:text-muted-foreground")}
        >
          <time dateTime={backup.created_at}>
            {formatAdminBackupTime(backup.created_at, i18n.locale, timeZone)}
          </time>
        </TableCell>
        <TableCell numeric className={cn(stack.cell, column.extra, stack.away)}>
          {duration !== null ? formatAdminBackupDuration(duration, i18n.locale) : dash}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.actions, "w-0 py-1.5")}>
          <span className="flex items-center justify-end gap-1">
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => setExpanded((open) => !open)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), "size-10")}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
            </button>
            <AdminBackupsRowMenu
              backup={backup}
              removal={removal}
              onChanged={onChanged}
              onAnnounce={onAnnounce}
            />
          </span>
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-backup-details={backup.id}
        className="bg-subtle hover:bg-subtle @max-3xl/backups:block"
      >
        <TableCell colSpan={9} className="pt-3 pb-4 @max-3xl/backups:block @max-3xl/backups:px-4">
          {expanded && <AdminBackupsDetails backup={backup} />}
        </TableCell>
      </TableRow>
    </>
  );
}

/** The expansion of one row: notices, facts and the identifiers behind a disclosure. */
function AdminBackupsDetails({ backup }: { backup: AdminBackup }) {
  const { t, i18n } = useLingui();
  const units = useSyncExternalStore(subscribeUnitSystem, getUnitSystem);
  const number = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const targetLabel = useTargetKindLabel();
  const duration = adminBackupDurationSeconds(backup);
  const facts: { key: string; label: string; value: ReactNode; className?: string }[] = [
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
  facts.push({
    key: "target",
    label: t`Target`,
    value: targetLabel(backup.target_kind),
    className: detailOnly.target,
  });
  if (duration !== null) {
    facts.push({
      key: "duration",
      label: t`Duration`,
      value: formatAdminBackupDuration(duration, i18n.locale),
      className: detailOnly.extra,
    });
  }
  if (backup.state === "succeeded" && backup.files !== null) {
    facts.push({
      key: "files",
      label: t`Files`,
      value: number(backup.files),
      className: detailOnly.extra,
    });
  }
  if (backup.state === "succeeded" && backup.bytes_added !== null) {
    facts.push({
      key: "added",
      label: t`New data`,
      value: formatBytes(backup.bytes_added, i18n.locale, units),
    });
  }
  if (backup.snapshot_id !== null) {
    facts.push({
      key: "snapshot",
      label: t`Snapshot`,
      value: <Mono>{shortSnapshotId(backup.snapshot_id)}</Mono>,
    });
  }
  if (backup.incomplete && backup.unreadable_files !== null) {
    facts.push({
      key: "unreadable",
      label: t`Unreadable files`,
      value: number(backup.unreadable_files),
    });
  }
  if (backup.attempts > 1) {
    facts.push({ key: "attempts", label: t`Attempts`, value: number(backup.attempts) });
  }
  const shownPatterns = backup.ignored.slice(0, 20);
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm" data-slot="backup-details">
      <BackupNotice backup={backup} />
      {facts.length > 0 && (
        <dl className="flex flex-wrap gap-x-8 gap-y-2 tabular-nums">
          {facts.map((fact) => (
            <div key={fact.key} className={cn("flex min-w-0 flex-col gap-0.5", fact.className)}>
              <dt className="text-xs text-muted-foreground">{fact.label}</dt>
              <dd className="min-w-0 break-words">{fact.value}</dd>
            </div>
          ))}
        </dl>
      )}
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
      <Disclosure label={<Trans>Technical details</Trans>}>
        <dl className="mt-2 grid min-w-0 gap-x-6 gap-y-1.5 sm:grid-cols-[auto_minmax(0,1fr)]">
          <TechnicalFact label={t`Backup ID`} value={backup.id} />
          {backup.snapshot_id !== null && (
            <TechnicalFact label={t`Snapshot ID`} value={backup.snapshot_id} />
          )}
          <TechnicalFact label={t`Repository ID`} value={backup.repository_id} />
          <TechnicalFact label={t`Node ID`} value={backup.node_id} />
          {backup.origin_server_id !== null && (
            <TechnicalFact label={t`Server ID`} value={backup.origin_server_id} />
          )}
        </dl>
      </Disclosure>
    </div>
  );
}

function TechnicalFact({ label, value }: { label: string; value: string }) {
  return (
    <>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0">
        <Mono>{value}</Mono>
      </dd>
    </>
  );
}

type RowDialog = "restore" | "edit" | "force-fail" | "delete" | "rotate";

/** The row menu: every admin action of one backup; the dialogs open from here. */
function AdminBackupsRowMenu({
  backup,
  removal,
  onChanged,
  onAnnounce,
}: {
  backup: AdminBackup;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
  onAnnounce: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const triggerRef = useRef<HTMLButtonElement>(null);
  // A backup that is being deleted has no menu any more.
  const finalFocus = useRowRemovalFocus(removal, triggerRef);
  const [dialog, setDialog] = useState<RowDialog | undefined>(undefined);
  // Per the backup's node (SPEC-0010 D27, D53); creating a server from it
  // picks its node later, so any node with the key suffices there.
  const onNode = { nodeId: backup.node_id };
  const canManage = canPerform(user, "admin.backups.manage", onNode);
  const canRestore = canManage && canPerform(user, "admin.servers.read", onNode);
  const canCreateServer = canManage && canPerform(user, "admin.servers.create");
  const canRotate = canManage && canPerform(user, "admin.backup_targets.manage");
  const succeeded = backup.state === "succeeded";
  const active = isBackupActive(backup);
  const name = backup.name;
  if (!canManage || backup.deletion_state !== null) return null;

  const dialogProps = (kind: RowDialog) => ({
    open: dialog === kind,
    onOpenChange: (open: boolean) => setDialog(open ? kind : undefined),
    finalFocus,
  });

  async function forceFail(): Promise<string | undefined> {
    try {
      await unwrap(
        api.POST("/api/application/backups/{backup_id}/force-fail", {
          params: { path: { backup_id: backup.id } },
        }),
      );
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The backup could not be marked as failed. Try again.`);
    }
  }

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/application/backups/{backup_id}", {
          params: { path: { backup_id: backup.id } },
        }),
      );
      removal.removed(backup.id);
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The backup could not be deleted. Try again.`);
    }
  }

  async function rotate(): Promise<string | undefined> {
    try {
      await unwrap(
        api.POST("/api/application/backup-repositories/{repository_id}/rotate-credential", {
          params: { path: { repository_id: backup.repository_id } },
        }),
      );
      onAnnounce(t`The credential of the repository of “${name}” was rotated.`);
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The credential could not be rotated. Try again.`);
    }
  }

  // §3.7: why delete is not possible is said once, in the menu item itself.
  const deleteBlocked = active
    ? t`possible once it has finished or failed`
    : backup.locked
      ? t`unlock it first`
      : undefined;

  return (
    <>
      <span className="contents" {...removal.control(backup.id)}>
        <RowMenu
          label={t`Actions for ${name}`}
          triggerRef={triggerRef}
          contentClassName="max-w-[min(20rem,calc(100vw-2rem))] min-w-56"
        >
          {canRestore && succeeded && (
            <DropdownMenuItem onClick={() => setDialog("restore")}>
              <ArchiveRestoreIcon aria-hidden="true" />
              <Trans>Restore into a server</Trans>
            </DropdownMenuItem>
          )}
          {canCreateServer && succeeded && (
            <DropdownMenuLinkItem
              render={<Link to="/admin/servers/new" search={{ from_backup: backup.id }} />}
            >
              <ServerIcon aria-hidden="true" />
              <Trans>Create a server from it</Trans>
            </DropdownMenuLinkItem>
          )}
          {(backup.state === "succeeded" || backup.state === "failed") && (
            <DropdownMenuItem onClick={() => setDialog("edit")}>
              <PencilIcon aria-hidden="true" />
              {backup.locked ? <Trans>Rename or unlock</Trans> : <Trans>Rename or lock</Trans>}
            </DropdownMenuItem>
          )}
          {canRotate && backup.target_kind !== "node_local" && (
            <DropdownMenuItem onClick={() => setDialog("rotate")}>
              <KeyRoundIcon aria-hidden="true" />
              <Trans>Rotate the credential</Trans>
            </DropdownMenuItem>
          )}
          {canForceFail(backup) && (
            <DropdownMenuItem onClick={() => setDialog("force-fail")}>
              <XCircleIcon aria-hidden="true" />
              <Trans>Mark as failed</Trans>
            </DropdownMenuItem>
          )}
          <DropdownMenuSeparator />
          <DropdownMenuItem
            variant="destructive"
            disabled={deleteBlocked !== undefined}
            onClick={() => setDialog("delete")}
            className="items-start"
          >
            <Trash2Icon aria-hidden="true" className="mt-0.5" />
            <span className="flex min-w-0 flex-col">
              <span>
                <Trans>Delete</Trans>
              </span>
              {deleteBlocked !== undefined && (
                <span className="text-xs break-words text-muted-foreground">{deleteBlocked}</span>
              )}
            </span>
          </DropdownMenuItem>
        </RowMenu>
      </span>
      {canRestore && succeeded && (
        <AdminBackupsRestoreDialog
          backup={backup}
          {...dialogProps("restore")}
          onRestored={onChanged}
          onStarted={onAnnounce}
        />
      )}
      {(backup.state === "succeeded" || backup.state === "failed") && (
        <AdminBackupsEditDialog backup={backup} {...dialogProps("edit")} onSaved={onChanged} />
      )}
      {canForceFail(backup) && (
        <AdminBackupsConfirmDialog
          {...dialogProps("force-fail")}
          title={t`Mark ${name} as failed?`}
          description={
            <Trans>
              Only possible when the node has reported the end of the attempt, the attempt was
              fenced after a node restart or its lease has provably expired. Otherwise the panel
              refuses, because the backup may still be running.
            </Trans>
          }
          confirmLabel={t`Mark as failed`}
          pendingLabel={t`Marking…`}
          destructive
          onConfirm={forceFail}
        />
      )}
      <AdminBackupsConfirmDialog
        {...dialogProps("delete")}
        title={t`Delete ${name}?`}
        description={
          <Trans>
            Only the snapshot of this backup is removed from the repository. This cannot be undone.
          </Trans>
        }
        confirmLabel={t`Delete backup`}
        pendingLabel={t`Deleting…`}
        destructive
        onConfirm={remove}
      />
      {canRotate && backup.target_kind !== "node_local" && (
        <AdminBackupsConfirmDialog
          {...dialogProps("rotate")}
          title={t`Rotate the gateway credential?`}
          description={
            <Trans>
              The repository gets a new gateway password; the old one stops working once the gateway
              has reloaded. Backups stay as they are.
            </Trans>
          }
          confirmLabel={t`Rotate`}
          pendingLabel={t`Rotating…`}
          onConfirm={rotate}
        />
      )}
    </>
  );
}
