import type { I18n } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { useLingui } from "@lingui/react/macro";
import { ApiError, isApiError } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatWait } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

/** The panel's limit for the source text (EggImportRequest.content). */
export const IMPORT_MAX_BYTES = 2 * 1024 * 1024;

/** Someone deleted the egg this page still shows; the catalog text speaks of a server. */
export const EGG_GONE = msg`This egg no longer exists.`;

/** `failureText` for an action on one egg. */
export function eggFailureText(i18n: I18n, error: unknown, fallback: string): string {
  return isApiError(error, "not_found") ? i18n._(EGG_GONE) : failureText(i18n, error, fallback);
}

/**
 * Text for a failed import or refresh (AC-36): `egg_source_invalid` with the
 * panel's fixed detail (it names the violated limit, never source text),
 * `egg_fetch_failed` with what the panel fetches at all, and 429 with the wait.
 */
export function useImportErrorText() {
  const { t, i18n } = useLingui();
  const max = formatBytes(IMPORT_MAX_BYTES, i18n.locale);
  return (error: unknown): string => {
    if (!(error instanceof ApiError) || error.code === undefined) {
      return t`The egg could not be imported. Check your connection and try again.`;
    }
    switch (error.code) {
      case "egg_source_invalid": {
        const base = problemMessage(i18n, "egg_source_invalid");
        const accepted = t`Halvo imports PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2 and PLCN_v3 eggs and Halvo export files (JSON or YAML) and halvo.egg/v1 (JSON), up to ${max}, without YAML anchors, aliases or tags.`;
        return error.detail !== undefined
          ? `${base} ${error.detail} ${accepted}`
          : `${base} ${accepted}`;
      }
      case "egg_fetch_failed":
        return `${problemMessage(i18n, "egg_fetch_failed")} ${t`The panel only fetches public https addresses, follows at most 3 redirects, waits at most 20 seconds and reads at most ${max}.`}`;
      case "rate_limited": {
        const limits = t`At most 20 open previews and 30 imports per minute are allowed.`;
        if (error.retryAfterSeconds === undefined) {
          return `${problemMessage(i18n, "rate_limited")} ${limits}`;
        }
        const wait = formatWait(error.retryAfterSeconds, i18n.locale);
        const tooMany = t`Too many imports. Try again in ${wait}.`;
        return `${tooMany} ${limits}`;
      }
      case "conflict":
        return t`This egg has no source URL to refresh from.`;
      case "not_found":
        return i18n._(EGG_GONE);
      default:
        return problemMessage(i18n, error.code);
    }
  };
}
