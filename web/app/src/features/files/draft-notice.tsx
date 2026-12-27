// TASK-0588 (AC-02): the offers to continue or discard the kept text of a new
// file, in the editor and above the file list.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { DownloadIcon, FileClockIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { DRAFT_MAX_AGE_DAYS } from "@/features/files/draft-session";
import type { DraftOutcome, FileDraft } from "@/features/files/file-drafts";
import { visibleName } from "@/features/files/paths";
import { formatDateTime } from "@/lib/format";

function DraftNotice({
  title,
  children,
  actions,
}: {
  title: ReactNode;
  children: ReactNode;
  actions: ReactNode;
}) {
  return (
    // "status", not "alert": it is there when the page opens and interrupts nothing.
    <Alert variant="info" role="status" data-file-draft="">
      <FileClockIcon aria-hidden="true" />
      <AlertTitle className="break-words">{title}</AlertTitle>
      <AlertDescription>{children}</AlertDescription>
      <div className="col-start-2 mt-2 flex flex-wrap gap-2">{actions}</div>
    </Alert>
  );
}

/** In the editor: the file has a kept text that was never saved. */
export function EditorDraftNotice({
  draft,
  missing,
  hasContent,
  onRestore,
  onDownload,
  onDiscard,
}: {
  draft: FileDraft;
  /** The file itself is gone. */
  missing: boolean;
  /** The file got content from somewhere else since. */
  hasContent: boolean;
  /** Undefined without the permission to save or without an editor to restore into. */
  onRestore: (() => void) | undefined;
  onDownload: () => void;
  onDiscard: () => void;
}) {
  const { i18n } = useLingui();
  const when = formatDateTime(new Date(draft.at).toISOString(), i18n.locale);
  return (
    <DraftNotice
      title={<Trans>There is an unsaved version of this file</Trans>}
      actions={
        <>
          {onRestore !== undefined && (
            <Button onClick={onRestore}>
              <Trans>Restore</Trans>
            </Button>
          )}
          <Button variant="outline" onClick={onDownload}>
            <DownloadIcon aria-hidden="true" />
            <Trans>Download my version</Trans>
          </Button>
          <Button variant="outline" onClick={onDiscard}>
            <Trans>Discard</Trans>
          </Button>
        </>
      }
    >
      {missing ? (
        <Trans>
          This browser kept your text from {when}, but the file does not exist any more. Download
          the text to keep it.
        </Trans>
      ) : hasContent ? (
        <Trans>
          This browser kept your text from {when}. The file has content by now; restoring shows your
          text instead, and nothing changes on the server until you save.
        </Trans>
      ) : (
        <Trans>This browser kept your text from {when}. It was not saved to the server.</Trans>
      )}
    </DraftNotice>
  );
}

/** Above the file list: the last new file of this server that was never saved. */
export function FolderDraftNotice({
  draft,
  more,
  onDiscard,
}: {
  draft: FileDraft;
  /** How many older drafts follow. */
  more: number;
  onDiscard: () => void;
}) {
  const { t, i18n } = useLingui();
  const when = formatDateTime(new Date(draft.at).toISOString(), i18n.locale);
  const file = visibleName(draft.path);
  return (
    <DraftNotice
      title={t`Your new file ${file} was not saved`}
      actions={
        <>
          <Link
            to="/servers/$serverId/files/edit"
            params={{ serverId: draft.serverId }}
            search={{ path: draft.path }}
            className={buttonVariants({ variant: "outline" })}
          >
            <Trans>Continue editing</Trans>
          </Link>
          <Button variant="outline" onClick={onDiscard}>
            <Trans>Discard</Trans>
          </Button>
        </>
      }
    >
      <Trans>This browser kept your text from {when}.</Trans>
      {more > 0 && (
        <>
          {" "}
          <Trans>Older unsaved files follow after this one.</Trans>
        </>
      )}
    </DraftNotice>
  );
}

/** Below the editor of a new file: whether a copy is kept, and why not. */
export function DraftHint({ outcome }: { outcome: DraftOutcome }) {
  switch (outcome) {
    case "stored":
      return (
        <Trans>
          Until you save, this browser keeps a copy of the new file for up to {DRAFT_MAX_AGE_DAYS}{" "}
          days.
        </Trans>
      );
    case "secret":
      return (
        <Trans>
          The name suggests a secret, so this browser keeps no copy of the unsaved text.
        </Trans>
      );
    case "too_large":
      return (
        <Trans>The text is too large for a copy in this browser. Save it so it is not lost.</Trans>
      );
    case "unavailable":
      return <Trans>This browser could not keep a copy. Save the text so it is not lost.</Trans>;
    case "offer_open":
      return (
        <Trans>New text is not kept until you restore or discard the unsaved version above.</Trans>
      );
    case "signed_out":
      return <Trans>You signed out, so this browser keeps no copy of the unsaved text.</Trans>;
  }
}
