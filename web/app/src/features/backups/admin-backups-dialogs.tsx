// The dialogs of one row of `/admin/backups` (SPEC-0006 AC-29, D36, D84):
// rename/lock, restore into a server on the same node and the confirmations
// (delete, force-fail, rotate). TASK-0290: the row menu opens them, so they
// are controlled; `finalFocus` returns the focus to the row's menu button.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, type RefObject, useId, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { adminKeys, adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import { BACKUP_NAME_MAX, nameLength } from "@/features/backups/backup-model";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import { serverKeys, useAllPages } from "@/features/servers/server-queries";
import { type AdminBackup, api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

interface ControlledProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Where the focus goes when the dialog closes: the row's menu button. */
  finalFocus: RefObject<HTMLButtonElement | null>;
}

/** A confirmation opened from the row menu: the shared ConfirmDialog in controlled mode. */
export function AdminBackupsConfirmDialog({
  open,
  onOpenChange,
  finalFocus,
  title,
  description,
  confirmLabel,
  pendingLabel,
  destructive,
  onConfirm,
}: ControlledProps & {
  title: string;
  description: ReactNode;
  confirmLabel: string;
  pendingLabel: string;
  destructive?: boolean;
  /** Resolves to an error text to show, or undefined when done (the dialog closes). */
  onConfirm: () => Promise<string | undefined>;
}) {
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      finalFocus={finalFocus}
      title={title}
      description={description}
      confirmLabel={confirmLabel}
      pendingLabel={pendingLabel}
      destructive={destructive ?? false}
      onConfirm={onConfirm}
    />
  );
}

/** Rename, lock or unlock a finished or failed backup. */
export function AdminBackupsEditDialog({
  backup,
  open,
  onOpenChange,
  finalFocus,
  onSaved,
}: ControlledProps & {
  backup: AdminBackup;
  onSaved: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const [nameError, setNameError] = useState<string | undefined>(undefined);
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
    setError(undefined);
    setPending(true);
    await attempt(
      async () => {
        await unwrap(
          api.PATCH("/api/application/backups/{backup_id}", {
            params: { path: { backup_id: backup.id } },
            body: {
              ...(nextName !== backup.name ? { name: nextName } : {}),
              ...(locked !== backup.locked ? { locked } : {}),
            },
          }),
        );
        onOpenChange(false);
        await onSaved();
      },
      {
        onError: (failure) => {
          setError(failureText(i18n, failure, t`The change could not be saved. Try again.`));
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        onOpenChange(next);
        setError(undefined);
        setNameError(undefined);
      }}
    >
      <DialogContent size="sm" finalFocus={finalFocus}>
        <DialogTitle>{t`Edit ${name}`}</DialogTitle>
        <DialogDescription>
          <Trans>A locked backup cannot be deleted, also not by the server's users.</Trans>
        </DialogDescription>
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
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
          {error !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/**
 * Restore any finished backup into a server on the same node (D36): the
 * picker lists only servers of the backup's node; the panel checks the node
 * rule again (409 backup_wrong_node). The success message goes to the page's
 * status line through `onStarted`, because the menu that opened it is gone.
 */
export function AdminBackupsRestoreDialog({
  backup,
  open,
  onOpenChange,
  finalFocus,
  onRestored,
  onStarted,
}: ControlledProps & {
  backup: AdminBackup;
  onRestored: () => Promise<void>;
  onStarted: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [serverId, setServerId] = useState("");
  const [mode, setMode] = useState<"merge" | "replace">("replace");
  const [confirmed, setConfirmed] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const queryClient = useQueryClient();
  const servers = useAllPages(
    useInfiniteQuery({ ...adminServerListQueryOptions("", backup.node_id), enabled: open }),
  );
  const candidates = (servers.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (candidate) => candidate.deletion_state === null,
  );
  const selected = serverId !== "" ? serverId : (backup.server_id ?? candidates[0]?.id ?? "");
  const name = backup.name;

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (selected === "") {
      setError(t`Select the server to restore into.`);
      return;
    }
    if (mode === "replace" && !confirmed) {
      setError(t`Confirm that all current files are replaced.`);
      return;
    }
    setPending(true);
    setError(undefined);
    await attempt(
      async () => {
        await unwrap(
          api.POST("/api/application/backups/{backup_id}/restore", {
            params: { path: { backup_id: backup.id } },
            body: { server_id: selected, mode },
          }),
        );
        onOpenChange(false);
        const target = candidates.find((candidate) => candidate.id === selected)?.name ?? selected;
        onStarted(t`The restore of “${name}” into ${target} was started.`);
        // D32: the receiving server is now restoring; its cached pages must show that.
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: serverKeys.detail(selected) }),
          queryClient.invalidateQueries({ queryKey: serverKeys.list() }),
          queryClient.invalidateQueries({ queryKey: adminKeys.allServers }),
        ]);
        await onRestored();
      },
      {
        onError: (failure) => {
          setError(failureText(i18n, failure, t`The restore could not be started. Try again.`));
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        onOpenChange(next);
        if (next) {
          setServerId("");
          setMode("replace");
          setConfirmed(false);
          setError(undefined);
        }
      }}
    >
      <DialogContent size="md" finalFocus={finalFocus}>
        <DialogTitle>{t`Restore ${name}`}</DialogTitle>
        <DialogDescription>
          <Trans>
            Only servers on the node of this backup can receive it. The server is stopped first.
          </Trans>
        </DialogDescription>
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-server`}>
              <Trans>Server</Trans>
            </Label>
            {servers.isPending ? (
              <p role="status" className="text-sm text-muted-foreground">
                {t`Loading servers…`}
              </p>
            ) : candidates.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                <Trans>There is no server on this node. Create one from the backup instead.</Trans>
              </p>
            ) : (
              <select
                id={`${id}-server`}
                className={selectClass}
                value={selected}
                onChange={(event) => setServerId(event.currentTarget.value)}
              >
                {candidates.map((candidate) => (
                  <option key={candidate.id} value={candidate.id}>
                    {candidate.name}
                  </option>
                ))}
              </select>
            )}
          </div>
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-2 leading-none font-medium">
              <Trans>Mode</Trans>
            </legend>
            <Label
              htmlFor={`${id}-replace`}
              className="w-fit cursor-pointer items-start leading-snug"
            >
              <input
                id={`${id}-replace`}
                type="radio"
                name="mode"
                className={cn(checkboxClass, "mt-0.5")}
                checked={mode === "replace"}
                onChange={() => setMode("replace")}
              />
              <Trans>Replace: all current files are replaced</Trans>
            </Label>
            <Label
              htmlFor={`${id}-merge`}
              className="w-fit cursor-pointer items-start leading-snug"
            >
              <input
                id={`${id}-merge`}
                type="radio"
                name="mode"
                className={cn(checkboxClass, "mt-0.5")}
                checked={mode === "merge"}
                onChange={() => setMode("merge")}
              />
              <Trans>Merge: files of the backup overwrite files with the same name</Trans>
            </Label>
          </fieldset>
          {mode === "replace" && (
            <Label
              htmlFor={`${id}-confirm`}
              className="w-fit cursor-pointer items-start leading-snug"
            >
              <input
                id={`${id}-confirm`}
                type="checkbox"
                className={cn(checkboxClass, "mt-0.5")}
                checked={confirmed}
                onChange={(event) => setConfirmed(event.currentTarget.checked)}
              />
              <Trans>I understand that all current files are replaced.</Trans>
            </Label>
          )}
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
              variant={mode === "replace" ? "destructive" : "default"}
              aria-busy={pending}
              aria-disabled={pending || candidates.length === 0}
            >
              {pending ? <Trans>Starting…</Trans> : <Trans>Start the restore</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
