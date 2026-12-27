// TASK-0458 (review 0458 B1, B2, S1, S2): the upload safety of the signed-in
// shell, in the static bundle. It never waits for the lazily loaded tray:
// - leaving a server whose uploads run asks first (TASK-0444 AC-02), with the
//   tray's three-choice dialog once that chunk is in and a plain confirmation
//   until then (or if it fails to load), never by letting the navigation pass;
// - a reload or a closed tab asks while uploads run;
// - leaving the signed-in area (sign-out, expired session) ends every upload;
// - opening it removes expired drafts and those of other accounts (TASK-0588).
// The queue's state comes from `features/files/upload-session.ts`.
import { useLingui } from "@lingui/react/macro";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { loadedTrayModule, loadTrayModule } from "@/components/upload-tray/lazy-upload-tray";
import { tidyFileDrafts } from "@/features/files/draft-session";
import {
  cancelSessionBatch,
  endUploadSession,
  isSessionUploadActive,
  type SessionUpload,
  sessionUploads,
  subscribeUploadSession,
  uploadsLeftBehind,
} from "@/features/files/upload-session";
import { useCurrentUser } from "@/lib/session";
import { useLeaveGuard } from "@/lib/unsaved";

const NONE: readonly SessionUpload[] = [];

/** A reload or a closed tab ends running uploads, so the browser asks first. */
function useLeaveWarning(active: boolean): void {
  useEffect(() => {
    if (!active) return;
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      // Older browsers need a return value to ask.
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, [active]);
}

let pendingEnd: ReturnType<typeof setTimeout> | undefined;

/**
 * Ends the uploads when the signed-in area closes. The reset waits one task:
 * React's Strict Mode unmounts and remounts every new component once in
 * development, and that must not end a queue (review 0458 S2).
 */
function useEndOnLeave(): void {
  useEffect(() => {
    if (pendingEnd !== undefined) {
      clearTimeout(pendingEnd);
      pendingEnd = undefined;
    }
    return () => {
      pendingEnd = setTimeout(() => {
        pendingEnd = undefined;
        endUploadSession();
      }, 0);
    };
  }, []);
}

/** Until the tray's dialog is loaded: the same question with two plain choices. */
function PlainLeaveConfirm({ onStay, onLeave }: { onStay: () => void; onLeave: () => void }) {
  const { t } = useLingui();
  const left = useRef(false);
  return (
    <ConfirmDialog
      open
      title={t`Uploads are still running`}
      description={t`They keep running if you leave this server. Choose Cancel to stay on this page.`}
      confirmLabel={t`Leave anyway`}
      pendingLabel={t`Leave anyway`}
      onConfirm={async () => {
        left.current = true;
        onLeave();
        return undefined;
      }}
      onOpenChange={(open) => {
        if (!open && !left.current) onStay();
      }}
    />
  );
}

export function UploadGuard() {
  const uploads = useSyncExternalStore(subscribeUploadSession, sessionUploads, () => NONE);
  useLeaveWarning(uploads.some((item) => isSessionUploadActive(item.status)));
  useEndOnLeave();
  const userId = useCurrentUser()?.id;
  useEffect(() => {
    if (userId !== undefined) tidyFileDrafts(userId, Date.now());
  }, [userId]);

  const [kept] = useState(() => new Set<number>());
  const held = useLeaveGuard(
    (_from, to) => uploadsLeftBehind(sessionUploads(), kept, to).length > 0,
  );
  // A held navigation shows the full dialog if its chunk can still arrive.
  useEffect(() => {
    if (held !== undefined) void loadTrayModule().catch(() => undefined);
  }, [held]);
  if (held === undefined) return null;

  const behind = uploadsLeftBehind(uploads, kept, held.to);
  const batches = [...new Set(behind.map((item) => item.batch))];
  const keepUploading = () => {
    for (const batch of batches) kept.add(batch);
    held.proceed();
  };
  const cancelUploads = () => {
    for (const batch of batches) cancelSessionBatch(batch);
    held.proceed();
  };
  const Dialog = loadedTrayModule()?.NamedLeaveDialog;
  if (Dialog === undefined) return <PlainLeaveConfirm onStay={held.stay} onLeave={keepUploading} />;
  return (
    <Dialog
      serverIds={[...new Set(behind.map((item) => item.serverId))]}
      onStay={held.stay}
      onCancelUploads={cancelUploads}
      onKeepUploading={keepUploading}
    />
  );
}
