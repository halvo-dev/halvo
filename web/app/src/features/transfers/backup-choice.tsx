// Which backups move along with a server (TASK-0589, SPEC-0011 D51). Backups on
// a gateway always do. The node-local ones move together, not at all, or, on a
// panel that can do it, as a selection; the others are deleted after the move.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { LockIcon, TriangleAlertIcon } from "lucide-react";
import { use } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { backupKeys } from "@/features/backups/backup-model";
import { checkboxClass, FieldErrorsContext, fieldId } from "@/features/eggs/form-fields";
import { visibleName } from "@/features/files/paths";
import { RepositoryChoice } from "@/features/transfers/repository-choice";
import { REPOSITORY_POINTER, type TransferCreate } from "@/features/transfers/transfer-model";
import { type AdminBackup, api, type Server, unwrap } from "@/lib/api";
import { formatBytes, formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const PAGE_SIZE = 100;
/** The contract's bound for a selection, and far above any backup limit. */
const LISTED_MAX = 1000;

/** Every backup of a server, over all pages: a selection needs the whole list. */
export function transferBackupsQueryOptions(serverId: string) {
  return queryOptions({
    queryKey: [...backupKeys.admin(), "transfer", serverId] as const,
    queryFn: async () => {
      const found: AdminBackup[] = [];
      let cursor: string | undefined;
      do {
        const page = await unwrap(
          api.GET("/api/application/backups", {
            params: {
              query: {
                server_id: serverId,
                limit: PAGE_SIZE,
                ...(cursor !== undefined ? { cursor } : {}),
              },
            },
          }),
        );
        found.push(...page.data);
        cursor = page.next_cursor ?? undefined;
      } while (cursor !== undefined && found.length < LISTED_MAX);
      return { backups: found, complete: cursor === undefined };
    },
    retry: false,
  });
}

export interface BackupSelection {
  /** Whether node-local backups move along at all. */
  take: boolean;
  /** The node-local backups the admin took out of the selection. */
  left: ReadonlySet<string>;
}

export const NO_BACKUPS: BackupSelection = { take: false, left: new Set() };

/** The backups of the list that can be chosen: saved on the server's node, and there to stay. */
export function selectableBackups(backups: readonly AdminBackup[], nodeId: string): AdminBackup[] {
  return backups.filter(
    (backup) =>
      backup.target_kind === "node_local" &&
      backup.node_id === nodeId &&
      backup.state === "succeeded" &&
      backup.deletion_state === null,
  );
}

/**
 * The request for a selection. "All" and "none" use the switch every panel
 * knows; only a real selection sends IDs.
 */
export function backupRequest(
  selection: BackupSelection,
  selectable: readonly AdminBackup[],
): Pick<TransferCreate, "take_node_local_repository" | "take_backup_ids"> {
  if (!selection.take) return { take_node_local_repository: false };
  // A locked backup cannot be left behind.
  const taken = selectable.filter((backup) => backup.locked || !selection.left.has(backup.id));
  if (taken.length === selectable.length) return { take_node_local_repository: true };
  if (taken.length === 0) return { take_node_local_repository: false };
  return { take_node_local_repository: true, take_backup_ids: taken.map((backup) => backup.id) };
}

/**
 * Whether two lists offer the same choice. A selection names what moves along
 * and the rest is deleted, so it holds only for the list it was made from.
 */
export function sameChoice(before: readonly AdminBackup[], now: readonly AdminBackup[]): boolean {
  const key = (backups: readonly AdminBackup[]) =>
    backups
      .map((backup) => `${backup.id}:${backup.locked}`)
      .toSorted()
      .join();
  return key(before) === key(now);
}

export const BACKUPS_POINTER = "/take_backup_ids";

export function useTransferBackups(server: Server) {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.backups.read", server);
  const query = useQuery({ ...transferBackupsQueryOptions(server.id), enabled: allowed });
  // A selection made from a part of the list would delete what it does not show.
  const backups = query.data?.complete === true ? query.data.backups : [];
  return {
    allowed,
    loading: query.isLoading,
    failed: query.isError && query.data === undefined,
    tooMany: query.data?.complete === false,
    selectable: selectableBackups(backups, server.node_id),
    gateway: backups.filter(
      (backup) => backup.target_kind !== "node_local" && backup.state === "succeeded",
    ),
  };
}

export function BackupChoice({
  source,
  selection,
  onChange,
}: {
  source: ReturnType<typeof useTransferBackups>;
  selection: BackupSelection;
  onChange: (selection: BackupSelection) => void;
}) {
  const { t, i18n } = useLingui();
  const listedMax = new Intl.NumberFormat(i18n.locale).format(LISTED_MAX);
  const { formId, errors } = use(FieldErrorsContext);
  const { selectable, gateway } = source;
  const id = fieldId(formId, BACKUPS_POINTER);
  // The panel names the list or one entry of it (`/take_backup_ids/3`).
  const error = [...errors].find(([pointer]) => pointer.startsWith(BACKUPS_POINTER))?.[1];
  const request = backupRequest(selection, selectable);
  const lost = request.take_backup_ids
    ? selectable.length - request.take_backup_ids.length
    : request.take_node_local_repository === true
      ? 0
      : selectable.length;
  const described = [`${id}-hint`, error !== undefined ? `${id}-error` : undefined]
    .filter((value) => value !== undefined)
    .join(" ");
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <RepositoryChoice
        pointer={REPOSITORY_POINTER}
        checked={selection.take}
        onChange={(take) => onChange({ take, left: new Set() })}
      />
      {source.loading && (
        <p role="status" className="text-sm text-muted-foreground">
          <Trans>Loading the backups…</Trans>
        </p>
      )}
      {source.failed && (
        <p className="text-sm break-words text-muted-foreground" data-reason="backups-failed">
          <Trans>
            The backups could not be loaded, so you can only move all node-local backups or none.
          </Trans>
        </p>
      )}
      {!source.allowed && (
        <p className="text-sm break-words text-muted-foreground" data-reason="backups-forbidden">
          <Trans>
            Choosing single backups needs the permission to see backups. Without it you can only
            move all node-local backups or none.
          </Trans>
        </p>
      )}
      {source.tooMany && (
        <p className="text-sm break-words text-muted-foreground" data-reason="backups-too-many">
          <Trans>
            This server has more than {listedMax} backups. That is too many to choose single ones,
            so you can only move all node-local backups or none.
          </Trans>
        </p>
      )}
      {selection.take && selectable.length > 0 && (
        <fieldset
          id={id}
          tabIndex={-1}
          aria-describedby={described}
          className="-mx-2 flex min-w-0 flex-col gap-2 rounded-md p-2 outline-none focus-visible:ring-2 focus-visible:ring-ring sm:ms-4"
          data-backup-choice=""
        >
          {/* Floated, a legend is an ordinary flex item, so the focus ring goes around it. */}
          <legend className="float-start mb-1 text-sm leading-none font-medium">
            {t`Backups that move along`}
          </legend>
          <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              Backups you do not select are deleted after the transfer. A selection does not make
              the transfer smaller. If this panel can only move all of them or none, it says so and
              starts nothing.
            </Trans>
          </p>
          <ul className="-mx-1.5 flex max-h-72 min-w-0 flex-col gap-2 overflow-y-auto p-1.5">
            {selectable.map((backup) => (
              <BackupOption
                key={backup.id}
                backup={backup}
                checked={backup.locked || !selection.left.has(backup.id)}
                fixed={backup.locked ? "locked" : undefined}
                onChange={(checked) => {
                  const left = new Set(selection.left);
                  if (checked) left.delete(backup.id);
                  else left.add(backup.id);
                  onChange({ take: true, left });
                }}
              />
            ))}
            {gateway.map((backup) => (
              <BackupOption key={backup.id} backup={backup} checked fixed="gateway" />
            ))}
          </ul>
          {error !== undefined && (
            <p id={`${id}-error`} className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          {lost > 0 && (
            <Alert role="note" data-warning="backups-left-out">
              <TriangleAlertIcon aria-hidden="true" />
              <AlertTitle className="break-words">
                <Plural
                  value={lost}
                  one="# backup will be deleted"
                  other="# backups will be deleted"
                />
              </AlertTitle>
              <AlertDescription className="break-words">
                <Trans>
                  What you leave out is removed from the source node once the transfer has finished.
                  This cannot be undone.
                </Trans>
              </AlertDescription>
            </Alert>
          )}
        </fieldset>
      )}
    </div>
  );
}

function BackupOption({
  backup,
  checked,
  fixed,
  onChange,
}: {
  backup: AdminBackup;
  checked: boolean;
  /** Why the choice cannot be changed. */
  fixed: "locked" | "gateway" | undefined;
  onChange?: (checked: boolean) => void;
}) {
  const { i18n } = useLingui();
  return (
    <li className="min-w-0" data-backup-option={backup.id}>
      <label className="flex min-w-0 items-start gap-2 text-sm">
        <input
          type="checkbox"
          className={checkboxClass}
          checked={checked}
          disabled={fixed !== undefined}
          onChange={(event) => onChange?.(event.currentTarget.checked)}
        />
        <span className="flex min-w-0 flex-col">
          <span className="break-words">{visibleName(backup.name)}</span>
          <span className="flex flex-wrap items-center gap-x-2 text-muted-foreground tabular-nums">
            <time dateTime={backup.created_at}>
              {formatDateTime(backup.created_at, i18n.locale)}
            </time>
            {backup.total_bytes !== null && (
              <span>{formatBytes(backup.total_bytes, i18n.locale)}</span>
            )}
            {fixed === "locked" && (
              <span className="inline-flex items-center gap-1">
                <LockIcon aria-hidden="true" className="size-3.5" />
                <Trans>Locked: always moves along</Trans>
              </span>
            )}
            {fixed === "gateway" && (
              <span>
                <Trans>On a backup gateway: always moves along</Trans>
              </span>
            )}
          </span>
        </span>
      </label>
    </li>
  );
}
