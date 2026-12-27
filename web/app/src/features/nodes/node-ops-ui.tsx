// TASK-0596: the sentences the node operations share: why one is not offered,
// and what a failed request or run says.
import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { useLingui } from "@lingui/react/macro";
import { type Unavailable, unavailableReason } from "@/features/nodes/node-ops-queries";
import { problemCode } from "@/features/resources/resource-model";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

export function unavailableText(i18n: I18n, reason: Unavailable): string {
  switch (reason) {
    case "panel":
      return i18n._(msg`This is not available on this panel yet.`);
    case "node":
      return i18n._(msg`The node's daemon does not support this yet. Update the node to use it.`);
  }
}

/** The one sentence at the place of an operation that is not there; never an error state. */
export function UnavailableNote({ reason }: { reason: Unavailable }) {
  const { i18n } = useLingui();
  return (
    <p className="text-sm break-words text-muted-foreground" data-unavailable={reason}>
      {unavailableText(i18n, reason)}
    </p>
  );
}

/** What a refused request says. */
export function requestFailure(i18n: I18n, error: unknown, fallback: string): string {
  const reason = unavailableReason(error);
  if (reason !== undefined) return unavailableText(i18n, reason);
  return failureText(i18n, error, fallback);
}

/**
 * What a failed run says; the panel sends the type of the problem. The codes a
 * run of the node shares with a server have their own words here: the messages
 * of the catalog speak of "the server".
 */
export function runFailure(i18n: I18n, errorType: string | null): string {
  const code = problemCode(errorType);
  switch (code) {
    case "storage_failed":
      return i18n._(msg`The daemon could not read its own data on the node.`);
    case "server_busy":
      return i18n._(msg`The node was still busy with another run, or its daemon was stopping.`);
    case "command_lost":
      return i18n._(msg`The node did not report a usable result.`);
    case "command_expired":
      return i18n._(msg`The node did not report a result in time.`);
    case "validation_failed":
      return i18n._(msg`The node could not use the request.`);
  }
  return code === undefined ? i18n._(msg`The node reported an error.`) : problemMessage(i18n, code);
}
