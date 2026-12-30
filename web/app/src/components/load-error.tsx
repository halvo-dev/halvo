// A failed load (TASK-0314, docs/design/patterns.md "Empty, loading and error
// states"): a destructive Alert that says what failed (the title), why (the
// problem text of the error, or `description`), and offers "Try again". A
// page that cannot recover (not found) leaves out `onRetry` and may offer
// `actions` instead (a link back). The mockup's error state. `compact` is the
// same inside a rail, a panel row or a form field: the cause in one
// destructive line and a small "Try again", announced as an alert. While the
// next try runs, the message and the focus stay (`RetryButton`).
import { useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { RetryButton } from "@/components/retry-button";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { isApiError } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

export function LoadError({
  title,
  error,
  fallback,
  description,
  onRetry,
  retrying,
  actions,
  compact,
  className,
  ...rest
}: {
  title: ReactNode;
  /** The failure; its problem text is the cause line. */
  error?: unknown;
  /**
   * The cause when the error has no text of its own. Default: "Check your
   * connection …" only if nothing answered, otherwise that the panel failed.
   */
  fallback?: string;
  /** A cause of the caller's own instead of the error's text. */
  description?: ReactNode;
  /** Leave out when retrying cannot help (not found, no access). */
  onRetry?: () => unknown;
  /** The next try runs; only for a load outside the query client (`RetryButton`). */
  retrying?: boolean | undefined;
  /** More actions after "Try again", e.g. a link back. */
  actions?: ReactNode;
  /** Inside a rail, a row or a form field (`title` is then the cause's fallback). */
  compact?: boolean;
  className?: string;
} & { [data: `data-${string}`]: string | undefined }) {
  const { t, i18n } = useLingui();
  const cause =
    description ??
    (error !== undefined
      ? failureText(
          i18n,
          error,
          fallback ??
            (isApiError(error)
              ? t`The panel answered with an error. Try again in a moment.`
              : t`Check your connection and try again.`),
        )
      : undefined);
  const hasActions = onRetry !== undefined || actions !== undefined;
  if (compact === true) {
    return (
      <div
        role="alert"
        className={cn("flex flex-col items-start gap-2", className)}
        data-load-error="compact"
        {...rest}
      >
        <p className="text-sm break-words text-destructive">{cause ?? title}</p>
        {hasActions && (
          <div className="flex flex-wrap items-center gap-2">
            {onRetry !== undefined && (
              <RetryButton size="sm" onRetry={onRetry} retrying={retrying} />
            )}
            {actions}
          </div>
        )}
      </div>
    );
  }
  return (
    <Alert variant="destructive" className={className} data-load-error="" {...rest}>
      <CircleAlertIcon aria-hidden="true" />
      <AlertTitle className="break-words">{title}</AlertTitle>
      {(cause !== undefined || hasActions) && (
        <AlertDescription className="flex flex-col items-start gap-3">
          {cause !== undefined && <p>{cause}</p>}
          {hasActions && (
            <div className="flex flex-wrap items-center gap-2">
              {onRetry !== undefined && <RetryButton onRetry={onRetry} retrying={retrying} />}
              {actions}
            </div>
          )}
        </AlertDescription>
      )}
    </Alert>
  );
}

/**
 * TASK-0434 AC-05: a load failed once and is being retried (the query
 * client's retry budget, lib/query-client.ts). One quiet status line in the
 * loading state, so the wait is explained; nothing when the first try is
 * still running. The error state follows if the retries fail too.
 */
export function RetryingNote({
  failureCount,
  className,
}: {
  /** The query's `failureCount`; the note shows from the first failure. */
  failureCount: number | undefined;
  className?: string;
}) {
  const { t } = useLingui();
  if ((failureCount ?? 0) === 0) return null;
  return (
    <p
      role="status"
      className={cn("text-sm text-muted-foreground", className)}
      data-load-retrying=""
    >
      {t`Retrying the connection…`}
    </p>
  );
}
