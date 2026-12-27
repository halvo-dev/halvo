// TASK-0599 (F2-UI-04): upload, replace and remove the account's own console
// font, one row of the "Server console" preferences. It acts at once, like the
// pictures of servers and eggs (features/icons/picture-field.tsx); whether the
// console uses the font is a preference of the page's save bar.
import { useLingui } from "@lingui/react/macro";
import { Trash2Icon, UploadIcon } from "lucide-react";
import { type ChangeEvent, type ReactNode, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import {
  CONSOLE_FONT_ACCEPT,
  CONSOLE_FONT_MAX_BYTES,
  consoleFontProblem,
  removeConsoleFont,
  uploadConsoleFont,
} from "@/features/account/console-font";
import { useRemovalFocus } from "@/lib/action-focus";
import { isApiError } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";

export function ConsoleFontRow({
  uploaded,
  uploadId,
  problem,
  note,
  onChanged,
}: {
  /** The account has a font of its own (`has_custom_console_font`). */
  uploaded: boolean;
  /** The id of the upload button, so that the page can move the focus there. */
  uploadId: string;
  /** Why a saved choice needs an upload, e.g. that the font is gone. */
  problem?: string | undefined;
  /** Shown with the description, e.g. that the console does not use the font yet. */
  note?: ReactNode;
  /** The panel stored (true) or removed (false) the font. */
  onChanged: (uploaded: boolean) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const fileRef = useRef<HTMLInputElement>(null);
  const uploadRef = useRef<HTMLButtonElement>(null);
  const busyRef = useRef(false);
  const removal = useRemovalFocus(uploadRef);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [removing, setRemoving] = useState(false);
  const size = formatBytes(CONSOLE_FONT_MAX_BYTES, i18n.locale);

  async function chooseFile(event: ChangeEvent<HTMLInputElement>) {
    const input = event.currentTarget;
    const file = input.files?.[0];
    if (file === undefined || busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    setError(undefined);
    setStatus("");
    await attempt(
      async () => {
        const problem = await consoleFontProblem(file);
        if (problem === "size") {
          setError(t`The file is larger than ${size}. Choose a smaller font file.`);
          return;
        }
        if (problem === "type") {
          setError(t`This file is not a TTF or WOFF2 font. Choose another file.`);
          return;
        }
        await uploadConsoleFont(file);
        await onChanged(true);
        setStatus(uploaded ? t`Your font was replaced.` : t`Your font was uploaded.`);
      },
      {
        onError: (failure) =>
          setError(
            isApiError(failure, "validation_failed")
              ? t`The panel could not read this file as a font, so nothing was saved. Choose another TTF or WOFF2 file.`
              : failureText(
                  i18n,
                  failure,
                  t`The font could not be uploaded. Check your connection and try again.`,
                ),
          ),
        onSettled: () => {
          // The same file can be chosen again after a failure.
          input.value = "";
          busyRef.current = false;
          setBusy(false);
        },
      },
    );
  }

  const describedBy = [
    `${id}-hint`,
    note !== undefined && `${id}-note`,
    problem !== undefined && `${id}-problem`,
    error !== undefined && `${id}-error`,
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <SettingsRow
      data-console-font={uploaded ? "uploaded" : "none"}
      label={<h3 className="text-sm leading-snug font-medium">{t`Your own font`}</h3>}
      description={
        <>
          <p id={`${id}-hint`}>
            {t`A TTF or WOFF2 file of at most ${size}. Choose a monospaced font, so that columns line up. Only you see it.`}
          </p>
          {note !== undefined && <div id={`${id}-note`}>{note}</div>}
        </>
      }
    >
      <p className="text-sm break-words">
        {uploaded ? t`A font is uploaded.` : t`No font is uploaded.`}
      </p>
      <div className="flex flex-wrap gap-2">
        <input
          ref={fileRef}
          type="file"
          accept={CONSOLE_FONT_ACCEPT}
          // Opened by the button; the input itself is not shown or focusable.
          className="hidden"
          tabIndex={-1}
          aria-hidden="true"
          onChange={(event) => void chooseFile(event)}
        />
        <Button
          ref={uploadRef}
          id={uploadId}
          type="button"
          variant="outline"
          aria-busy={busy}
          aria-disabled={busy || undefined}
          aria-describedby={describedBy}
          onClick={() => {
            if (!busy) fileRef.current?.click();
          }}
        >
          <UploadIcon aria-hidden="true" />
          {busy ? t`Uploading…` : uploaded ? t`Replace the font` : t`Upload a font`}
        </Button>
        {uploaded && (
          <Button
            type="button"
            variant="outline"
            aria-disabled={busy || undefined}
            onClick={() => {
              if (!busy) setRemoving(true);
            }}
          >
            <Trash2Icon aria-hidden="true" />
            {t`Remove the font`}
          </Button>
        )}
      </div>
      {problem !== undefined && (
        <p id={`${id}-problem`} className="text-sm break-words text-destructive">
          {problem}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
      <ConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t`Remove your font?`}
        description={t`The panel deletes the file. The console uses the font from the list.`}
        confirmLabel={t`Remove the font`}
        pendingLabel={t`Removing…`}
        destructive
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          try {
            await removeConsoleFont();
          } catch (failure) {
            return failureText(
              i18n,
              failure,
              t`The font could not be removed. Check your connection and try again.`,
            );
          }
          // The remove button goes with the font.
          removal.removed();
          setError(undefined);
          await onChanged(false);
          setStatus(t`Your font was removed.`);
          return undefined;
        }}
      />
    </SettingsRow>
  );
}
