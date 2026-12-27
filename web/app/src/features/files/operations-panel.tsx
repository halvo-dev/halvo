import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { Button } from "@/components/ui/button";
import { type FileOperation, itemErrorCode } from "@/features/files/daemon";
import { fileErrorMessage, fileProblemMessage } from "@/features/files/file-messages";
import type { FilesApi } from "@/features/files/files-api";
import { filesKeys } from "@/features/files/files-queries";
import { newerArchiveSuffix, visibleName } from "@/features/files/paths";
import { progressClass } from "@/features/files/uploads-panel";
import { isOperationFinal, type useOperations } from "@/features/files/use-operations";
import { formatBytes } from "@/lib/format";

const STATE_TEXT: Record<FileOperation["state"], MessageDescriptor> = {
  queued: msg`Waiting to start`,
  running: msg`Running`,
  cleaning: msg`Cleaning up`,
  succeeded: msg`Done`,
  failed: msg`Failed`,
  canceled: msg`Canceled`,
};

function stateText(operation: FileOperation, i18n: I18n): string {
  // SPEC-0003 D58: the archive is unpacked and checked; now its files are put in place.
  if (operation.state === "running" && operation.phase === "publishing") {
    return i18n._(msg`Writing the files`);
  }
  return i18n._(STATE_TEXT[operation.state]);
}

/** What was left out, by reason where the node reports it (SPEC-0003 D58). */
function skippedTexts(operation: FileOperation, i18n: I18n): string[] {
  const reasons = operation.skipped_by_reason;
  if (reasons === undefined) {
    const skipped = operation.skipped_entries;
    return skipped > 0 ? [i18n._(msg`${skipped} links or special files skipped`)] : [];
  }
  const { links, specials, conflicts, denied } = reasons;
  return [
    ...(links > 0 ? [i18n._(msg`links skipped: ${links}`)] : []),
    ...(specials > 0 ? [i18n._(msg`special files skipped: ${specials}`)] : []),
    ...(conflicts > 0
      ? [i18n._(msg`skipped because a folder or link is in the way: ${conflicts}`)]
      : []),
    ...(denied > 0 ? [i18n._(msg`skipped because the egg protects them: ${denied}`)] : []),
  ];
}

/** Compress, extract and pull operations with progress and cancel (§ 7.7, SPEC-0014 D13). */
export function OperationsPanel({
  api,
  operations,
}: {
  api: FilesApi;
  operations: ReturnType<typeof useOperations>;
}) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const queryClient = useQueryClient();
  const [cancelError, setCancelError] = useState<string | undefined>(undefined);
  if (operations.operations.length === 0) return null;

  async function cancel(operation: FileOperation) {
    setCancelError(undefined);
    try {
      const updated = await api.cancelOperation(operation.id);
      queryClient.setQueryData(filesKeys.operation(api.serverId, operation.id), updated);
    } catch (error) {
      setCancelError(fileErrorMessage(i18n, error));
    }
  }

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-2 rounded-lg border p-3">
      <h3 id={headingId} className="font-semibold">
        <Trans>File operations</Trans>
      </h3>
      {cancelError !== undefined && (
        <p role="alert" className="text-sm text-destructive">
          {cancelError}
        </p>
      )}
      <ul className="flex flex-col gap-3">
        {operations.operations.map((operation) => {
          const kind =
            operation.kind === "compress"
              ? t`Compress`
              : operation.kind === "pull"
                ? t`Download from URL`
                : t`Extract`;
          const file = operation.target ?? operations.sources[operation.id];
          const newer =
            operation.kind === "extract" &&
            operation.error_type !== null &&
            itemErrorCode(operation.error_type) === "archive_invalid" &&
            file !== undefined
              ? newerArchiveSuffix(file)
              : undefined;
          const total = operation.progress.total_bytes;
          const processed = formatBytes(operation.progress.processed_bytes, i18n.locale);
          const count = operation.progress.entries;
          const final = isOperationFinal(operation);
          return (
            <li key={operation.id} data-state={operation.state} className="flex flex-col gap-1">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-sm font-medium">
                  {kind}: {stateText(operation, i18n)}
                </span>
                {final ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => operations.dismiss(operation.id)}
                  >
                    <Trans>Dismiss</Trans>
                  </Button>
                ) : (
                  operation.state !== "cleaning" && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => void cancel(operation)}
                      aria-label={t`Cancel the ${kind} operation`}
                    >
                      <Trans>Cancel</Trans>
                    </Button>
                  )
                )}
              </div>
              {!final && (
                <progress
                  className={progressClass}
                  aria-label={t`Progress of the ${kind} operation`}
                  {...(total !== null && total > 0
                    ? { max: total, value: operation.progress.processed_bytes }
                    : {})}
                />
              )}
              {file !== undefined && (
                <span className="font-mono text-xs break-all">{visibleName(file)}</span>
              )}
              <span className="text-xs text-muted-foreground">
                {operation.kind === "pull"
                  ? processed
                  : t`${plural(count, { one: "# entry", other: "# entries" })}, ${processed}`}
                {skippedTexts(operation, i18n).map((text) => ` · ${text}`)}
              </span>
              {operation.error_type !== null && (
                <span className="text-xs text-destructive">
                  {fileProblemMessage(i18n, operation.error_type)}
                </span>
              )}
              {newer !== undefined && (
                <span className="text-xs text-destructive">
                  {t`This node may not support ${newer} files yet.`}
                </span>
              )}
              {operation.partial === true && (
                <span className="text-xs text-destructive">
                  <Trans>Some files were already written and stay in the folder.</Trans>
                </span>
              )}
            </li>
          );
        })}
      </ul>
      <p role="status" className="sr-only">
        {operations.operations.map((op) => stateText(op, i18n)).join(", ")}
      </p>
    </section>
  );
}
