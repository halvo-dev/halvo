import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, type ReactNode, type RefObject, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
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
import type { ArchiveFormat, ExtractionMode } from "@/features/files/daemon";
import { fileErrorMessage, refusedField } from "@/features/files/file-messages";
import {
  archiveStem,
  folderPathProblem,
  type NameProblem,
  nameProblem,
  newerArchiveSuffix,
  ROOT_PATH,
  visibleName,
} from "@/features/files/paths";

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

/** Thrown by `onSubmit` when a field below the text field already shows the refusal. */
export class ShownInField extends Error {}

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
  /** Where the focus goes on close; empty: back to the control that opened the dialog. */
  finalFocus?: RefObject<HTMLElement | null>;
  inputMode?: "text" | "numeric";
  monospace?: boolean;
  children?: ReactNode;
}

/** A modal form with one text field (new folder, rename, move, permissions, …). */
export function InputDialog(props: InputDialogProps) {
  const { i18n } = useLingui();
  const id = useId();
  const [value, setValue] = useState(props.initialValue);
  // What the field itself refuses, or the answer of the node to this value.
  const [error, setError] = useState<string | undefined>(undefined);
  const inputRef = useRef<HTMLInputElement>(null);
  const [pending, setPending] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const problem = props.validate(value);
    setError(problem);
    if (problem !== undefined) {
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    try {
      await props.onSubmit(value);
      props.onClose();
    } catch (submitError) {
      if (!(submitError instanceof ShownInField)) {
        setError(fileErrorMessage(i18n, submitError));
        inputRef.current?.focus();
      }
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
      <DialogContent size="sm" finalFocus={props.finalFocus}>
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
              ref={inputRef}
              id={`${id}-value`}
              value={value}
              onChange={(event) => setValue(event.target.value)}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              inputMode={props.inputMode}
              className={props.monospace === true ? "h-10 font-mono" : "h-10"}
              aria-invalid={error !== undefined}
              aria-describedby={error !== undefined ? errorId : undefined}
            />
            {error !== undefined && (
              <p id={errorId} role="alert" className="text-sm break-words text-destructive">
                {error}
              </p>
            )}
          </div>
          {props.children}
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? props.pendingLabel : props.submitLabel}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** Every node writes these; the others came with SPEC-0003 D59. */
const BASIC_FORMATS: readonly ArchiveFormat[] = ["tar.gz", "zip"];
const ALL_FORMATS: readonly ArchiveFormat[] = ["tar.gz", "zip", "tar.bz2", "tar.xz"];

/**
 * The archive format choice of the compress dialog (TASK-0588 AC-04). No API
 * says which formats a node writes, so the newer ones are offered on a current
 * node, and one the node refused is marked and explained here.
 */
export function ArchiveFormatField({
  value,
  onChange,
  newer,
  refused,
  error,
  selectRef,
}: {
  value: ArchiveFormat;
  onChange: (value: ArchiveFormat) => void;
  /** Offer the formats only newer nodes write. */
  newer: boolean;
  /** Formats this node has refused. */
  refused: ReadonlySet<ArchiveFormat>;
  error: string | undefined;
  selectRef: RefObject<HTMLSelectElement | null>;
}) {
  const { t } = useLingui();
  const id = useId();
  const formats = newer ? ALL_FORMATS : BASIC_FORMATS;
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>
        <Trans>Format</Trans>
      </Label>
      <select
        ref={selectRef}
        id={id}
        className={selectClass}
        value={value}
        onChange={(event) => {
          const next = formats.find((format) => format === event.target.value);
          if (next !== undefined) onChange(next);
        }}
        aria-invalid={error !== undefined}
        aria-describedby={error !== undefined ? `${id}-error` : undefined}
      >
        {formats.map((format) => (
          <option key={format} value={format}>
            {refused.has(format) ? t`${format} (not available on this node)` : format}
          </option>
        ))}
      </select>
      {error !== undefined && (
        <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

const radioClass = "mt-0.5 size-4 shrink-0 accent-primary";

/**
 * Extracts an archive into a new folder or, on a current node, into an existing
 * one (merge, SPEC-0003 D58; TASK-0588 AC-04).
 */
export function ExtractDialog({
  name,
  folder,
  newer,
  mergeRefused,
  onMergeRefused,
  onSubmit,
  onClose,
}: {
  /** The archive's name. */
  name: string;
  /** The open folder, the first choice for a merge. */
  folder: string;
  /** Offer what only newer nodes do. */
  newer: boolean;
  mergeRefused: boolean;
  onMergeRefused: () => void;
  /** A folder name (new) or a folder path relative to the server files (merge). */
  onSubmit: (target: string, mode: ExtractionMode) => Promise<void>;
  onClose: () => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const nameText = useNameProblemText();
  const [mode, setMode] = useState<ExtractionMode>("new");
  const [newName, setNewName] = useState(archiveStem(name));
  const [target, setTarget] = useState(folder);
  const [error, setError] = useState<string | undefined>(undefined);
  const [modeError, setModeError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const mergeRef = useRef<HTMLInputElement>(null);
  const merge = mode === "merge";
  const suffix = newerArchiveSuffix(name);
  const noMerge = t`This node cannot extract into an existing folder yet. Choose a new folder.`;

  function choose(next: ExtractionMode) {
    setMode(next);
    setError(undefined);
    setModeError(undefined);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (merge && mergeRefused) {
      setModeError(noMerge);
      mergeRef.current?.focus();
      return;
    }
    const value = merge ? target : newName;
    const problem = nameText(merge ? folderPathProblem(value) : nameProblem(value));
    setError(problem);
    setModeError(undefined);
    if (problem !== undefined) {
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    try {
      await onSubmit(value, mode);
      onClose();
    } catch (failure) {
      // A node without merge checks the destination before the mode, and the top
      // folder is no destination for a new extraction.
      const noMode =
        refusedField(failure, "/mode") ||
        (value === ROOT_PATH && refusedField(failure, "/destination"));
      if (merge && noMode) {
        onMergeRefused();
        setModeError(noMerge);
        mergeRef.current?.focus();
      } else {
        setError(fileErrorMessage(i18n, failure));
        inputRef.current?.focus();
      }
    }
    setPending(false);
  }

  const shownName = visibleName(name);
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) onClose();
      }}
    >
      <DialogContent size="sm">
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
          <DialogTitle>{t`Extract ${shownName}`}</DialogTitle>
          <DialogDescription>
            {merge
              ? t`The files are extracted into a folder that already exists.`
              : t`The files are extracted into a new folder in this folder. The folder must not exist yet.`}
          </DialogDescription>
          {newer && (
            <fieldset
              className="flex min-w-0 flex-col gap-2"
              aria-describedby={modeError !== undefined ? `${id}-mode-error` : undefined}
            >
              <legend className="mb-2 text-sm font-medium">
                <Trans>Extract into</Trans>
              </legend>
              <label className="flex min-h-6 items-start gap-2 text-sm">
                <input
                  type="radio"
                  name={`${id}-mode`}
                  className={radioClass}
                  checked={!merge}
                  onChange={() => choose("new")}
                />
                <Trans>A new folder</Trans>
              </label>
              <label className="flex min-h-6 items-start gap-2 text-sm">
                <input
                  ref={mergeRef}
                  type="radio"
                  name={`${id}-mode`}
                  className={radioClass}
                  checked={merge}
                  onChange={() => choose("merge")}
                />
                {mergeRefused ? (
                  <Trans>An existing folder (not available on this node)</Trans>
                ) : (
                  <Trans>An existing folder</Trans>
                )}
              </label>
              {modeError !== undefined && (
                <p
                  id={`${id}-mode-error`}
                  role="alert"
                  className="text-sm break-words text-destructive"
                >
                  {modeError}
                </p>
              )}
            </fieldset>
          )}
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-value`}>{merge ? t`Target folder` : t`New folder name`}</Label>
            <Input
              ref={inputRef}
              id={`${id}-value`}
              value={merge ? target : newName}
              onChange={(event) => {
                if (merge) setTarget(event.target.value);
                else setNewName(event.target.value);
              }}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              className={merge ? "h-10 font-mono" : "h-10"}
              aria-invalid={error !== undefined}
              aria-describedby={
                error !== undefined ? `${id}-error` : merge ? `${id}-hint` : undefined
              }
            />
            {error !== undefined && (
              <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
                {error}
              </p>
            )}
            {merge && (
              <p id={`${id}-hint`} className="text-xs text-muted-foreground">
                <Trans>
                  Relative to the server files, "." is the top folder. Files with the same name are
                  replaced. If the extraction stops early, the files written so far stay.
                </Trans>
              </p>
            )}
          </div>
          {suffix !== undefined && (
            <p className="text-xs text-muted-foreground" data-newer-format="">
              <Trans>
                Not every node can extract {suffix} files yet. If this one cannot, the operation
                fails and your files stay as they are.
              </Trans>
            </p>
          )}
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Starting…</Trans> : <Trans>Extract</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** Confirms a deletion of one or more entries (the shared ConfirmDialog). */
export function DeleteDialog({
  names,
  onConfirm,
  onClose,
  finalFocus,
}: {
  names: readonly string[];
  finalFocus: RefObject<HTMLElement | null>;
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
      finalFocus={finalFocus}
      title={count === 1 ? t`Delete ${single}?` : t`Delete ${count} entries?`}
      description={
        <Trans>Folders are deleted with everything in them. This cannot be undone.</Trans>
      }
      confirmLabel={count === 1 ? t`Delete entry` : t`Delete entries`}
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
