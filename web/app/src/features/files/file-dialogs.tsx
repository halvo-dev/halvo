import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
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
import type { ArchiveFormat } from "@/features/files/daemon";
import { fileErrorMessage } from "@/features/files/file-messages";
import type { NameProblem } from "@/features/files/paths";

const selectClass =
  "h-10 w-full min-w-0 rounded-lg border border-input bg-background px-2.5 text-base outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 md:text-sm dark:bg-input/30";

export function useNameProblemText() {
  const { t } = useLingui();
  return (problem: NameProblem | undefined): string | undefined => {
    switch (problem) {
      case undefined:
        return undefined;
      case "empty":
        return t`Enter a name.`;
      case "dot":
        return t`"." and ".." cannot be used as names.`;
      case "slash":
        return t`A name cannot contain "/" or "\\".`;
      case "control":
        return t`A name cannot contain control characters.`;
      case "too_long":
        return t`The name is too long.`;
      case "reserved":
        return t`This name is reserved for the node.`;
    }
  };
}

export interface InputDialogProps {
  title: string;
  description?: ReactNode;
  label: string;
  initialValue: string;
  submitLabel: string;
  pendingLabel: string;
  /** A field error text, or undefined when the value can be sent. */
  validate: (value: string) => string | undefined;
  /** Sends the value; a thrown error is shown in the dialog. */
  onSubmit: (value: string) => Promise<void>;
  onClose: () => void;
  inputMode?: "text" | "numeric";
  monospace?: boolean;
  children?: ReactNode;
}

/** A modal form with one text field (new folder, rename, move, permissions, …). */
export function InputDialog(props: InputDialogProps) {
  const { i18n } = useLingui();
  const id = useId();
  const [value, setValue] = useState(props.initialValue);
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const error = props.validate(value);
    setFieldError(error);
    setFailure(undefined);
    if (error !== undefined) return;
    setPending(true);
    try {
      await props.onSubmit(value);
      props.onClose();
    } catch (submitError) {
      setFailure(fileErrorMessage(i18n, submitError));
    } finally {
      setPending(false);
    }
  }

  const errorId = `${id}-error`;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) props.onClose();
      }}
    >
      <DialogContent size="sm">
        <form
          noValidate
          onSubmit={(event) => void handleSubmit(event)}
          className="flex flex-col gap-4"
        >
          <DialogTitle>{props.title}</DialogTitle>
          {props.description !== undefined && (
            <DialogDescription>{props.description}</DialogDescription>
          )}
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-value`}>{props.label}</Label>
            <Input
              id={`${id}-value`}
              value={value}
              onChange={(event) => setValue(event.target.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              inputMode={props.inputMode}
              className={props.monospace === true ? "h-10 font-mono" : "h-10"}
              aria-invalid={fieldError !== undefined}
              aria-describedby={fieldError !== undefined ? errorId : undefined}
            />
            {fieldError !== undefined && (
              <p id={errorId} className="text-sm text-destructive">
                {fieldError}
              </p>
            )}
          </div>
          {props.children}
          {failure !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {failure}
            </p>
          )}
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} disabled={pending}>
              {pending ? props.pendingLabel : props.submitLabel}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** The archive format choice of the compress dialog. */
export function ArchiveFormatField({
  value,
  onChange,
}: {
  value: ArchiveFormat;
  onChange: (value: ArchiveFormat) => void;
}) {
  const id = useId();
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>
        <Trans>Format</Trans>
      </Label>
      <select
        id={id}
        className={selectClass}
        value={value}
        onChange={(event) => onChange(event.target.value === "zip" ? "zip" : "tar.gz")}
      >
        <option value="tar.gz">tar.gz</option>
        <option value="zip">zip</option>
      </select>
    </div>
  );
}

/** Confirms a deletion of one or more entries (the shared ConfirmDialog). */
export function DeleteDialog({
  names,
  onConfirm,
  onClose,
}: {
  names: readonly string[];
  onConfirm: () => Promise<void>;
  onClose: () => void;
}) {
  const { t, i18n } = useLingui();
  const count = names.length;
  const single = names[0] ?? "";
  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      title={count === 1 ? t`Delete ${single}?` : t`Delete ${count} entries?`}
      description={
        <Trans>Folders are deleted with everything in them. This cannot be undone.</Trans>
      }
      confirmLabel={t`Delete`}
      pendingLabel={t`Deleting…`}
      destructive
      onConfirm={async () => {
        try {
          await onConfirm();
          return undefined;
        } catch (error) {
          return fileErrorMessage(i18n, error);
        }
      }}
    >
      {count > 1 && (
        <ul className="flex max-h-40 list-disc flex-col gap-1 overflow-y-auto ps-5">
          {names.map((name) => (
            <li key={name} className="break-all">
              {name}
            </li>
          ))}
        </ul>
      )}
    </ConfirmDialog>
  );
}

/** "Replace" (only with `files.update`) or "Skip" for an upload that hit `file_exists` (§ 7.4). */
export function UploadConflictDialog({
  name,
  canReplace,
  onChoose,
}: {
  name: string;
  canReplace: boolean;
  onChoose: (choice: "replace" | "skip") => void;
}) {
  const { t } = useLingui();
  return (
    <AlertDialog
      open
      onOpenChange={(open) => {
        if (!open) onChoose("skip");
      }}
    >
      <AlertDialogContent size="sm">
        <AlertDialogTitle>{t`${name} already exists`}</AlertDialogTitle>
        <AlertDialogDescription>
          {canReplace ? (
            <Trans>Replace the existing file with the uploaded one, or skip this file.</Trans>
          ) : (
            <Trans>You cannot replace existing files, so this file is skipped.</Trans>
          )}
        </AlertDialogDescription>
        <AlertDialogFooter>
          <Button variant="outline" onClick={() => onChoose("skip")}>
            <Trans>Skip</Trans>
          </Button>
          {canReplace && (
            <Button onClick={() => onChoose("replace")}>
              <Trans>Replace</Trans>
            </Button>
          )}
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
