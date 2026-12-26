// TASK-0444 AC-02: leaving the server whose uploads still run asks first.
// Pages of the same server do not ask (that is what the tray is for); another
// server or any other part of the panel holds the navigation until the person
// chose: keep uploading (remembered for these batches), cancel them, or stay.
// Signing out does not ask: the signed-in area closes and cancels everything.
//
// TASK-0458: this is the dialog only, loaded with the tray. Which navigation
// is held, and what each choice does, is decided by the shell's static
// `UploadGuard` (components/upload-tray/upload-guard.tsx), which shows a plain
// confirmation instead while this file is not loaded.
import { Trans, useLingui } from "@lingui/react/macro";
import { useRef } from "react";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";

export interface LeaveDialogProps {
  /** The servers whose uploads would be left behind. */
  serverIds: readonly string[];
  nameOf: (serverId: string) => string;
  onStay: () => void;
  onCancelUploads: () => void;
  onKeepUploading: () => void;
}

export function LeaveDialog({
  serverIds,
  nameOf,
  onStay,
  onCancelUploads,
  onKeepUploading,
}: LeaveDialogProps) {
  const { t, i18n } = useLingui();
  const stayRef = useRef<HTMLButtonElement>(null);
  const names = new Intl.ListFormat(i18n.locale, { type: "conjunction" }).format([
    ...new Set(serverIds.map(nameOf)),
  ]);

  return (
    <AlertDialog
      open
      onOpenChange={(open) => {
        if (!open) onStay();
      }}
    >
      <AlertDialogContent initialFocus={stayRef}>
        <AlertDialogTitle>{t`Uploads to ${names} are still running`}</AlertDialogTitle>
        <AlertDialogDescription>
          <Trans>
            They can keep running while you work elsewhere in the panel, or you cancel them. Please
            keep this tab open.
          </Trans>
        </AlertDialogDescription>
        <AlertDialogFooter>
          <Button ref={stayRef} variant="outline" onClick={onStay}>
            <Trans>Stay here</Trans>
          </Button>
          <Button variant="destructive-solid" onClick={onCancelUploads}>
            <Trans>Cancel uploads</Trans>
          </Button>
          <Button onClick={onKeepUploading}>
            <Trans>Keep uploading</Trans>
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
