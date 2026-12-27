// Deletes every backup of a server at once (TASK-0589). The panel refuses the
// batch as a whole when one backup is locked or still in work, or when their
// storage is in use; nothing is deleted then. Its answer names no backup, so
// the dialog reads the list again and names the ones in the way.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { LockIcon, TimerIcon, Trash2Icon } from "lucide-react";
import { useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { DropdownMenuItem } from "@/components/ui/dropdown-menu";
import { RowMenu } from "@/components/ui/row-menu";
import { backupKeys, deletionBlockers } from "@/features/backups/backup-model";
import {
  pageHeading,
  type RemovalFocus,
  useFocusTarget,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, type Backup, type Server, unwrap } from "@/lib/api";
import { failureText, outcomeUnknown } from "@/lib/form-errors";

/** So many backups in the way are named; the rest is counted. */
const NAMED_MAX = 10;

export function DeleteAllBackups({
  server,
  backups,
  restoring,
  blockedId,
  removal,
  onDeleted,
}: {
  server: Server;
  backups: readonly Backup[];
  restoring: boolean;
  /** The text that explains why nothing can be deleted during a restore. */
  blockedId: string;
  removal: RemovalFocus;
  onDeleted: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const menuRef = useRef<HTMLButtonElement>(null);
  const rowFocus = useRowRemovalFocus(removal, menuRef);
  // After a lost answer the menu can be gone without a confirmed deletion.
  const finalFocus = useFocusTarget(() => rowFocus.current ?? pageHeading.current);
  const [open, setOpen] = useState(false);
  const count = backups.filter((backup) => backup.deletion_state === null).length;
  const blockers = deletionBlockers(backups);
  const more = blockers.length - NAMED_MAX;
  // The dialog keeps its number while it closes over the emptied list.
  const [asked, setAsked] = useState(count);
  if (count > 0 && count !== asked) setAsked(count);
  const listed = new Intl.NumberFormat(i18n.locale).format(asked);
  // After a refusal the button stays usable, so it keeps the focus and tries again.
  const [refused, setRefused] = useState(false);

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/backups", {
          params: { path: { server_id: server.id } },
        }),
      );
    } catch (error) {
      const code = error instanceof ApiError ? error.code : undefined;
      // Whatever went wrong, the list may be older than the answer.
      const reading = queryClient.invalidateQueries({ queryKey: backupKeys.server(server.id) });
      if (outcomeUnknown(error)) {
        return t`No answer came from the panel, so it is unknown whether the deletion has started. Check the list before you try again.`;
      }
      if (code === "backup_locked" || code === "backup_busy") {
        setRefused(true);
        // The list names the ones in the way.
        await reading;
        return t`Nothing was deleted: at least one backup is locked or still in progress.`;
      }
      if (code === "backup_repository_busy") {
        return t`Nothing was deleted: the storage of these backups is in use, for example by a download or maintenance. Try again in a few minutes.`;
      }
      return failureText(i18n, error, t`The backups could not be deleted. Try again.`);
    }
    removal.removed();
    await onDeleted();
    return undefined;
  }

  return (
    <>
      {count > 0 && (
        <RowMenu label={t`More actions for all backups`} triggerRef={menuRef}>
          <DropdownMenuItem
            variant="destructive"
            disabled={restoring}
            aria-describedby={restoring ? blockedId : undefined}
            onClick={() => {
              setRefused(false);
              setOpen(true);
              void queryClient.invalidateQueries({ queryKey: backupKeys.server(server.id) });
            }}
          >
            <Trash2Icon aria-hidden="true" />
            <Trans>Delete all backups</Trans>
          </DropdownMenuItem>
        </RowMenu>
      )}
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        finalFocus={finalFocus}
        title={t`Delete all backups of ${server.name}?`}
        description={
          <Trans>
            Every backup of this server is removed from the backup storage: {listed} at the moment,
            and any that is added before the deletion starts. This cannot be undone.
          </Trans>
        }
        confirmLabel={t`Delete all backups`}
        pendingLabel={t`Deleting…`}
        confirmDisabled={blockers.length > 0 && !refused}
        destructive
        onConfirm={remove}
      >
        {blockers.length > 0 && (
          <div className="flex min-w-0 flex-col gap-1.5 text-sm" data-delete-blockers="">
            <p>
              <Trans>
                Not possible yet: all backups are deleted together or none. These are in the way:
              </Trans>
            </p>
            <ul className="flex min-w-0 flex-col gap-1">
              {blockers.slice(0, NAMED_MAX).map(({ backup, reason }) => (
                <li key={backup.id} className="flex min-w-0 items-start gap-1.5">
                  {reason === "locked" ? (
                    <LockIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                  ) : (
                    <TimerIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                  )}
                  <span className="min-w-0 break-words">
                    <span className="font-medium">{backup.name}</span>{" "}
                    <span className="text-muted-foreground">
                      {reason === "locked" ? (
                        <Trans>(locked: unlock it first)</Trans>
                      ) : (
                        <Trans>(still in progress: wait until it has finished)</Trans>
                      )}
                    </span>
                  </span>
                </li>
              ))}
              {more > 0 && (
                <li className="text-muted-foreground">
                  <Trans>and {more} more</Trans>
                </li>
              )}
            </ul>
          </div>
        )}
      </ConfirmDialog>
    </>
  );
}
