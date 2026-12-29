// Building blocks of the account security, API key and identity provider
// pages: a titled section, the loading/error frame of one query and a
// confirmation dialog whose action may fail (the failure stays in the dialog).
import { Trans, useLingui } from "@lingui/react/macro";
import { type ComponentProps, type ReactNode, type Ref, useId, useState } from "react";
import { useMinuteNow } from "@/components/incident-callout";
import { LoadError, RetryingNote } from "@/components/load-error";
import {
  AlertDialog,
  AlertDialogClose,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge as UiBadge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { stepFailureText } from "@/features/auth/auth-state";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { headingFocusClass } from "@/lib/focus";
import { formatDateMinute, formatDateTime, formatListTime } from "@/lib/format";
import { cn } from "@/lib/utils";

export function SectionCard({
  title,
  description,
  action,
  headingRef,
  children,
}: {
  title: string;
  description?: ReactNode;
  action?: ReactNode;
  /** A heading that takes programmatic focus (a dismissed panel's focus return). */
  headingRef?: Ref<HTMLHeadingElement>;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <Card className="min-w-0" aria-labelledby={`${id}-title`} role="region">
      <CardHeader>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-col gap-1">
            <CardTitle>
              <h2
                id={`${id}-title`}
                ref={headingRef}
                tabIndex={headingRef !== undefined ? -1 : undefined}
                className={cn(
                  "text-section break-words",
                  headingRef !== undefined && headingFocusClass,
                )}
              >
                {title}
              </h2>
            </CardTitle>
            {description !== undefined && (
              <CardDescription className="break-words">{description}</CardDescription>
            )}
          </div>
          {action !== undefined && <div className="shrink-0">{action}</div>}
        </div>
      </CardHeader>
      <CardContent className="flex min-w-0 flex-col gap-4">{children}</CardContent>
    </Card>
  );
}

/**
 * The sections of an account tab (density rule 3): one column below 1280 px,
 * two columns side by side from 1280 px, each column a stack with the 20 px
 * panel gap. The columns are filled by the page so related sections stay
 * together and the reading and focus order is column by column.
 */
export function AccountColumns({
  first,
  second,
  className,
}: {
  first: ReactNode;
  second: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn("card-row grid min-w-0 gap-5 xl:grid-cols-2", className)}
      data-account-columns=""
    >
      <div className="flex min-w-0 flex-col gap-5">{first}</div>
      <div className="flex min-w-0 flex-col gap-5">{second}</div>
    </div>
  );
}

/**
 * One item of a section's list: what it is on the left, its actions on the
 * right, level with the name. On phones the actions stand below the text.
 */
export function SectionRow({
  icon,
  actions,
  inline,
  children,
}: {
  icon?: ReactNode;
  actions?: ReactNode;
  /** Small icon actions stay at the right on phones too. */
  inline?: boolean;
  children: ReactNode;
}) {
  return (
    <li
      className={cn(
        "flex min-w-0 gap-3 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:justify-between sm:gap-5",
        inline ? "items-start justify-between" : "flex-col",
      )}
    >
      <div className="flex min-w-0 flex-1 items-start gap-3">
        {icon !== undefined && (
          <span className="mt-0.5 text-muted-foreground [&_svg]:size-5">{icon}</span>
        )}
        <div className="flex min-w-0 flex-1 flex-col gap-1">{children}</div>
      </div>
      {actions !== undefined && actions !== false && (
        <div className={cn("flex shrink-0 items-center gap-1 sm:-my-1", inline && "-my-1 -me-2")}>
          {actions}
        </div>
      )}
    </li>
  );
}

const DAY_MS = 86_400_000;

/**
 * A moment on the account pages. The last day reads like every list ("5 min.
 * ago", "today 14:05"); anything older keeps its time of day, because it tells
 * a foreign sign-in from an own one and a tooltip reaches neither touch nor
 * keyboard. The seconds stay in the title.
 */
export function ListTime({ at }: { at: string }) {
  const { i18n } = useLingui();
  const now = useMinuteNow();
  const recent = now - Date.parse(at) < DAY_MS;
  return (
    <time dateTime={at} title={formatDateTime(at, i18n.locale)}>
      {recent ? formatListTime(at, i18n.locale, now) : formatDateMinute(at, i18n.locale)}
    </time>
  );
}

/**
 * The moment that tells two entries of a security list apart (two sign-ins
 * from the same device, two passkeys of the same name): always in full, in the
 * row and in the confirmation, never only in a tooltip.
 */
export function FullTime({ at, id }: { at: string; id?: string }) {
  const { i18n } = useLingui();
  return (
    <time id={id} dateTime={at}>
      {formatDateTime(at, i18n.locale)}
    </time>
  );
}

/**
 * The empty state inside a section panel: one quiet line on the sunken
 * surface, sized for a list that has no rows yet.
 */
export function EmptyNote({ children }: { children: ReactNode }) {
  return (
    <p className="rounded-lg border bg-subtle px-4 py-3 text-sm break-words text-muted-foreground">
      {children}
    </p>
  );
}

interface QueryLike<T> {
  isPending: boolean;
  /** Failed tries so far; from the first, the loading state says it retries (TASK-0434). */
  failureCount?: number;
  isError: boolean;
  error: unknown;
  data: T | undefined;
  refetch: () => unknown;
}

/** Loading and error states of one query; `children` renders the data. */
export function QueryFrame<T>({
  query,
  loadingLabel,
  errorTitle,
  children,
}: {
  query: QueryLike<T>;
  loadingLabel: string;
  errorTitle: string;
  children: (data: T) => ReactNode;
}) {
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col divide-y">
        <p role="status" className="sr-only">
          {loadingLabel}
        </p>
        <RetryingNote failureCount={query.failureCount} className="pb-3" />
        {/* Shaped like the rows of the lists (name, then a line of facts). */}
        {[0, 1].map((row) => (
          <div key={row} className="flex items-start justify-between gap-4 py-3 first:pt-0">
            <div className="flex min-w-0 flex-1 flex-col gap-2">
              <Skeleton className="h-4 w-2/5" />
              <Skeleton className="h-3.5 w-3/4" />
            </div>
            <Skeleton className="h-10 w-24 shrink-0" />
          </div>
        ))}
      </div>
    );
  }
  if (query.isError) {
    return <LoadError title={errorTitle} error={query.error} onRetry={() => query.refetch()} />;
  }
  if (query.data === undefined) return null;
  return <>{children(query.data)}</>;
}

/** The text of a failed account change; a cancelled sudo dialog is no failure. */
export function changeFailureText(
  i18n: ReturnType<typeof useLingui>["i18n"],
  error: unknown,
): string | undefined {
  if (error instanceof SudoCancelled) return undefined;
  return stepFailureText(i18n, error);
}

/**
 * The confirmation for actions that need sudo mode (account and admin
 * changes): ConfirmDialog's look and behaviour, plus the sudo retry; it hides
 * while the sudo dialog asks. `onConfirm` throws to keep the dialog open with
 * the failure; it closes on success. See docs/design/patterns.md.
 */
export function SudoConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel,
  pendingLabel,
  dismissLabel,
  destructive = true,
  onConfirm,
  finalFocus,
  children,
  size = "sm",
  confirmDisabled = false,
  failureText,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  pendingLabel: string;
  /**
   * The button that closes without acting; default "Cancel". Name it when the
   * action itself is a cancel, so the two buttons cannot be confused.
   */
  dismissLabel?: string;
  destructive?: boolean;
  onConfirm: () => Promise<void>;
  /** `md` only for a confirmation with options or a typed name (rule 7). */
  size?: "sm" | "md";
  confirmDisabled?: boolean;
  /** The text of a failure; the default is the generic change failure. */
  failureText?: (error: unknown) => string;
  /** Where focus goes when the dialog closes (Base UI `finalFocus`); default: the trigger. */
  finalFocus?: ComponentProps<typeof AlertDialogContent>["finalFocus"];
  children?: ReactNode;
}) {
  const { i18n } = useLingui();
  const sudo = useSudo();
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  // Hidden while the sudo dialog asks again (the window ended meanwhile, F2).
  const [hidden, setHidden] = useState(false);

  async function confirm() {
    if (pending || confirmDisabled) return;
    setPending(true);
    setFailure(undefined);
    try {
      const done = await sudo.retryInDialog(
        async () => {
          await onConfirm();
          return true;
        },
        { setHidden, close: () => onOpenChange(false) },
      );
      if (done) onOpenChange(false);
    } catch (error) {
      if (error instanceof SudoCancelled) return;
      setFailure(failureText !== undefined ? failureText(error) : changeFailureText(i18n, error));
    } finally {
      setPending(false);
    }
  }

  return (
    <AlertDialog
      open={open && !hidden}
      onOpenChange={(next) => {
        if (!next && pending) return;
        if (!next) setFailure(undefined);
        onOpenChange(next);
      }}
    >
      {/* Hidden for the sudo dialog: closing must not pull focus out of it (the
          trigger lies behind that modal). The real close still uses finalFocus. */}
      <AlertDialogContent size={size} finalFocus={hidden ? false : finalFocus}>
        <AlertDialogTitle>{title}</AlertDialogTitle>
        <AlertDialogDescription render={<div className="flex flex-col gap-2" />}>
          {description}
        </AlertDialogDescription>
        {children}
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogClose render={<Button variant="outline" />}>
            {dismissLabel ?? <Trans>Cancel</Trans>}
          </AlertDialogClose>
          <Button
            size="wrap"
            variant={destructive ? "destructive-solid" : "default"}
            aria-busy={pending}
            aria-disabled={pending}
            // Not while it waits: the browser would take the focus away (TASK-0758).
            disabled={confirmDisabled && !pending}
            onClick={() => void confirm()}
          >
            {pending ? pendingLabel : confirmLabel}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

/**
 * A small status badge (enabled, current session, suspect passkey, …). A state
 * (any tone but neutral, or `state`) is drawn as a map symbol with its label;
 * a neutral badge stays a quiet tag (kinds, "Synced").
 */
export function Badge({
  tone = "neutral",
  state = tone !== "neutral",
  children,
}: {
  tone?: "neutral" | "success" | "warning" | "danger";
  /** Draw a neutral badge as a state (an "off" switch) instead of a tag. */
  state?: boolean;
  children: ReactNode;
}) {
  return (
    <UiBadge tone={tone} dot={state}>
      {children}
    </UiBadge>
  );
}
