import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import {
  DaemonError,
  type FileOperation,
  isDaemonError,
  itemErrorCode,
} from "@/features/files/daemon";
import { ApiError } from "@/lib/api";
import { isNewNodeOrigin, isNodeCertificateError } from "@/lib/node-trust";
import { problemMessage } from "@/lib/problem-messages";

// Codes whose general text (problem-messages.ts) speaks about servers or the
// console; in the file manager they mean something about files.
const fileMessages: Record<string, MessageDescriptor> = {
  not_found: msg`The file or folder does not exist (any more).`,
  forbidden: msg`You do not have permission to do this with files.`,
  token_expired: msg`The file session expired. Reload the page to continue.`,
  token_invalid: msg`The node rejected the file session. Reload the page to continue.`,
  session_revoked: msg`Your file session was ended, for example by a password change. Reload the page to continue.`,
  validation_failed: msg`The name or path is not valid.`,
  // For uploads and the editor alike; the general text speaks about the editor only.
  file_too_large: msg`The file is larger than the node accepts.`,
  internal: msg`An unexpected error occurred on the node.`,
  bad_request: msg`The node rejected the request.`,
};

/** Text for a File API code or an item error (`ItemError`). */
export function fileProblemMessage(i18n: I18n, code: string): string {
  const plain = itemErrorCode(code);
  const descriptor = Object.hasOwn(fileMessages, plain) ? fileMessages[plain] : undefined;
  return descriptor === undefined ? problemMessage(i18n, plain) : i18n._(descriptor);
}

/** Why a file operation failed; the caller has checked that there is an error. */
export function operationProblemMessage(
  i18n: I18n,
  kind: FileOperation["kind"],
  code: string,
): string {
  // Packing and transfers have the same code when a file or the data changed
  // on the way; only an archive somebody brings along can have a password.
  if (kind === "extract" && itemErrorCode(code) === "archive_invalid") {
    return i18n._(
      msg`The archive is damaged, protected with a password, or of a type that this node does not support.`,
    );
  }
  return fileProblemMessage(i18n, code);
}

/** What the node answered for one entry of a batch, already in words. */
export class FileItemError extends Error {}

/** Text for any failure of a files call (daemon, panel or network). */
export function fileErrorMessage(i18n: I18n, error: unknown): string {
  if (error instanceof FileItemError) return error.message;
  if (isDaemonError(error) || error instanceof ApiError) {
    if (error.code !== undefined) return fileProblemMessage(i18n, error.code);
    return i18n._(msg`The request failed with status ${error.status}.`);
  }
  if (isNodeCertificateError(error)) {
    const host = new URL(error.origin).host;
    if (isNewNodeOrigin(error.origin)) {
      return i18n._(msg`The node has a new address, ${host}. Reload the page.`);
    }
    if (error.socketReached) {
      return i18n._(
        msg`The console reaches the node ${host}, but file requests to it fail. In Safari, trust the node's certificate in the keychain, then try again.`,
      );
    }
    return i18n._(
      msg`Your browser does not trust the node ${host} yet, or cannot reach it. Open https://${host} once in a new tab, accept its certificate, then try again.`,
    );
  }
  return i18n._(msg`The node could not be reached. Check your connection and try again.`);
}

/** Whether the node refused exactly this field of the request (422 with a pointer). */
export function refusedField(error: unknown, pointer: string): boolean {
  return (
    error instanceof DaemonError &&
    error.status === 422 &&
    error.fieldErrors.some((field) => field.pointer === pointer)
  );
}

/** The catalog code of a failure, if it has one. */
export function errorCode(error: unknown): string | undefined {
  return error instanceof DaemonError || error instanceof ApiError ? error.code : undefined;
}
