// Building blocks of the SPEC-0010 admin pages (TASK-0095): the loading,
// error, no-access and not-found states of one query. The session does not
// carry an admin role's grants (only `root_admin`), so these pages ask the
// panel and show "no access" on its 403 instead of guessing from the session:
// a role holder sees what its roles allow, nothing is decided here (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { createLink } from "@tanstack/react-router";
import { ArrowLeftIcon, ChevronRightIcon, CircleAlertIcon } from "lucide-react";
import type { ComponentProps, ReactNode } from "react";
import { RetryingNote } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import {
  stackedTable,
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { QueryFrame } from "@/features/account/account-ui";
import type { Tone } from "@/features/resources/resource-ui";
import { isApiError } from "@/lib/api";
import { cn } from "@/lib/utils";

interface QueryLike<T> {
  isPending: boolean;
  /** Failed tries so far (TASK-0434: the loading state says it retries). */
  failureCount?: number;
  isError: boolean;
  error: unknown;
  data: T | undefined;
  refetch: () => unknown;
}

/** A plain notice (no permission, not found). */
export function Notice({ children }: { children: ReactNode }) {
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription className="break-words">{children}</AlertDescription>
    </Alert>
  );
}

export function NoAccess({ children }: { children?: ReactNode }) {
  return <Notice>{children ?? <Trans>You do not have permission to see this page.</Trans>}</Notice>;
}

/** Whether a failed query means "not allowed" (403) rather than a failure to retry. */
export function isForbidden(error: unknown): boolean {
  return isApiError(error, "forbidden") || isApiError(error, "api_key_not_allowed");
}

/**
 * `QueryFrame` with the admin outcomes: a 403 renders `noAccess` (no retry
 * button: retrying does not change a permission), a 404 renders `notFound`.
 */
export function AdminQueryFrame<T>({
  query,
  loadingLabel,
  errorTitle,
  noAccess,
  notFound,
  skeleton,
  children,
}: {
  query: QueryLike<T>;
  loadingLabel: string;
  errorTitle: string;
  noAccess?: ReactNode;
  notFound?: ReactNode;
  /** A loading placeholder shaped like the page (TASK-0269); the default is two bars. */
  skeleton?: ReactNode;
  children: (data: T) => ReactNode;
}) {
  if (query.isError && isForbidden(query.error)) return <NoAccess>{noAccess}</NoAccess>;
  if (query.isError && notFound !== undefined && isApiError(query.error, "not_found")) {
    return <Notice>{notFound}</Notice>;
  }
  if (query.isPending && skeleton !== undefined) {
    return (
      <LoadingFrame label={loadingLabel} failureCount={query.failureCount}>
        {skeleton}
      </LoadingFrame>
    );
  }
  return (
    <QueryFrame query={query} loadingLabel={loadingLabel} errorTitle={errorTitle}>
      {children}
    </QueryFrame>
  );
}

/**
 * `stackedTable` as a list on narrow screens: below 48 rem a row is its name
 * (with the actions in the corner beside it) and one wrapping line of values.
 * A value that does not explain itself carries its column name in front
 * (`named` with `data-label`); a value that is missing, or that the details
 * repeat, is `away`.
 */
export const stackedLines = {
  ...stackedTable,
  row: "@max-3xl/rows:relative @max-3xl/rows:flex @max-3xl/rows:flex-wrap @max-3xl/rows:items-center @max-3xl/rows:gap-x-3 @max-3xl/rows:gap-y-1 @max-3xl/rows:px-4 @max-3xl/rows:py-3",
  cell: "@max-3xl/rows:block @max-3xl/rows:w-auto @max-3xl/rows:min-w-0 @max-3xl/rows:max-w-full @max-3xl/rows:p-0 pointer-coarse:@max-3xl/rows:p-0 @max-3xl/rows:text-left @max-3xl/rows:text-[13px] @max-3xl/rows:whitespace-normal",
  named:
    "@max-3xl/rows:before:mr-1.5 @max-3xl/rows:before:text-muted-foreground @max-3xl/rows:before:content-[attr(data-label)]",
  /** The first line; add `besideOne` or `besideThree` for the actions in the corner. */
  name: "@max-3xl/rows:-order-1 @max-3xl/rows:w-full @max-3xl/rows:text-sm",
  // At least as high as the buttons, so that no value lies under them.
  besideOne:
    "@max-3xl/rows:min-h-7 pointer-coarse:@max-3xl/rows:min-h-8 @max-3xl/rows:pr-12 pointer-coarse:@max-3xl/rows:pr-13",
  besideThree:
    "@max-3xl/rows:min-h-7 pointer-coarse:@max-3xl/rows:min-h-8 @max-3xl/rows:pr-34 pointer-coarse:@max-3xl/rows:pr-37",
  actions:
    "w-0 py-1.5 @max-3xl/rows:absolute @max-3xl/rows:top-1 @max-3xl/rows:right-2 @max-3xl/rows:w-auto",
  /** An action with a text in the table that is only its icon in the corner. */
  cornerButton:
    "@max-3xl/rows:size-10 @max-3xl/rows:border-transparent @max-3xl/rows:bg-transparent @max-3xl/rows:px-0 pointer-coarse:@max-3xl/rows:size-11",
  away: "@max-3xl/rows:hidden",
  toggle: "size-10",
  toggleLabel: "hidden",
} as const;

/** Small "x of y" or count text with the locale's digits. */
export function useNumber(): (value: number) => string {
  const { i18n } = useLingui();
  return (value) => new Intl.NumberFormat(i18n.locale).format(value);
}

// TASK-0269: the shared shapes of the admin list pages. A list
// is one framed table (DESIGN.md §6); loading is the same frame with track
// bars where the rows will be, so nothing jumps when the data arrives.

/** A busy region with its `role=status` label and a layout-matched placeholder. */
export function LoadingFrame({
  label,
  failureCount,
  children,
}: {
  label: string;
  /** The query's failed tries; from the first, a quiet "Retrying" line (TASK-0434). */
  failureCount?: number | undefined;
  children: ReactNode;
}) {
  return (
    <div aria-busy="true" data-slot="loading-frame">
      <p role="status" className="sr-only">
        {label}
      </p>
      <RetryingNote failureCount={failureCount} className="pb-3" />
      {children}
    </div>
  );
}

/**
 * The placeholder of a framed table: a head row and `rows` rows of bars. The
 * first column is the wide one (the name); `columns` counts every column.
 */
export function TableSkeleton({
  columns,
  rows: rowsProp,
  className,
}: {
  columns: number;
  rows?: number;
  className?: string;
}) {
  const rows = rowsProp ?? 4;
  const cols = Array.from({ length: columns }, (_, index) => index);
  return (
    <TableFrame aria-hidden="true" className={className}>
      <Table>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            {cols.map((col) => (
              <TableHead key={col} className={cn(col > 1 && "hidden sm:table-cell")}>
                <Skeleton className="h-3 w-16" />
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {Array.from({ length: rows }, (_, index) => `row-${index}`).map((row) => (
            <TableRow key={row} className="hover:bg-transparent">
              {cols.map((col) => (
                <TableCell key={col} className={cn(col > 1 && "hidden sm:table-cell")}>
                  <Skeleton className={cn("h-4", col === 0 ? "w-40 max-w-full" : "w-20")} />
                  {col === 0 && <Skeleton className="mt-2 h-3 w-24" />}
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </TableFrame>
  );
}

export { LoadError } from "@/components/load-error";

/**
 * A touch area of at least 44 px for a line of text that is a link: it lies
 * around the middle of the text and takes no room, so a name of several lines
 * never moves onto its neighbours (a negative margin only fits one line).
 */
export const touchAreaClass =
  "relative pointer-coarse:after:absolute pointer-coarse:after:inset-x-0 pointer-coarse:after:top-1/2 pointer-coarse:after:h-full pointer-coarse:after:min-h-11 pointer-coarse:after:-translate-y-1/2";

/** The link that names a row: the row's first, strongest text; no underline at rest. */
export const rowLinkClass = cn(
  touchAreaClass,
  "inline-flex min-h-6 max-w-full min-w-0 items-center rounded-sm font-semibold break-words hyphens-manual text-foreground underline-offset-4 hover:underline focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring",
);

/** A secondary line under a row's name (kind, version, identifiers). */
export function RowMeta({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <p className={cn("mt-0.5 text-xs leading-5 break-words text-muted-foreground", className)}>
      {children}
    </p>
  );
}

/**
 * The way back to the list, above the page title: one quiet line with an
 * arrow on every detail and create page. Typed like the router's `Link`.
 */
export const BackLink = createLink(({ className, children, ...props }: ComponentProps<"a">) => (
  <a
    data-slot="back-link"
    className={cn(
      "-mb-1 inline-flex min-h-6 max-w-full items-center gap-1.5 self-start rounded-sm text-[13px] font-medium text-muted-foreground transition-colors hover:text-foreground pointer-coarse:min-h-11 motion-reduce:transition-none",
      className,
    )}
    {...props}
  >
    <ArrowLeftIcon aria-hidden="true" className="size-3.5 shrink-0" />
    <span className="min-w-0 break-words">{children}</span>
  </a>
));

/** The summary line of a disclosure; its `details` is a `group/disclosure`. */
export function DisclosureSummary({ className, children, ...props }: ComponentProps<"summary">) {
  return (
    <summary
      className={cn(
        "flex min-h-8 w-fit max-w-full cursor-pointer list-none items-start gap-1.5 rounded-sm py-1.5 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring pointer-coarse:min-h-11 pointer-coarse:py-3 motion-reduce:transition-none [&::-webkit-details-marker]:hidden",
        className,
      )}
      {...props}
    >
      <ChevronRightIcon
        aria-hidden="true"
        className="mt-0.5 size-4 shrink-0 transition-transform group-open/disclosure:rotate-90 motion-reduce:transition-none"
      />
      <span className="min-w-0 break-words">{children}</span>
    </summary>
  );
}

/** Secondary content behind one quiet line with a chevron. */
export function Disclosure({
  label,
  children,
  className,
  ...props
}: Omit<ComponentProps<"details">, "children"> & { label: ReactNode; children: ReactNode }) {
  return (
    <details className={cn("group/disclosure min-w-0", className)} {...props}>
      <DisclosureSummary>{label}</DisclosureSummary>
      {children}
    </details>
  );
}

/** An identifier in the mono font: never translated, never hyphenated, breaks anywhere. */
export function Mono({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <span translate="no" className={cn("font-mono text-xs break-all hyphens-none", className)}>
      {children}
    </span>
  );
}

/**
 * A list of things with several lines per entry (DESIGN.md §6 "Lists of
 * things"): one framed sheet like the table, hairlines between entries.
 */
export const framedListClass =
  "flex min-w-0 flex-col divide-y overflow-hidden rounded-xl border bg-card";

/** The same list inside a panel: hairlines only, no frame in a frame (entries take `px-0`). */
export const flushListClass = "flex min-w-0 flex-col divide-y border-t";

/** One entry of a framed list; the padding matches the table cells. */
export const framedItemClass =
  "flex min-w-0 flex-col gap-1 px-4 py-3 transition-colors hover:bg-secondary xl:px-[23px]";

/** The placeholder of a framed list. */
export function ListSkeleton({ rows: rowsProp }: { rows?: number }) {
  const rows = rowsProp ?? 3;
  return (
    <ul aria-hidden="true" className={framedListClass}>
      {Array.from({ length: rows }, (_, index) => `row-${index}`).map((row) => (
        <li key={row} className="flex flex-col gap-2 px-4 py-3.5 xl:px-[23px]">
          <Skeleton className="h-4 w-48 max-w-full" />
          <Skeleton className="h-3 w-72 max-w-full" />
        </li>
      ))}
    </ul>
  );
}

/** Which map symbol a resource tone draws (DESIGN.md "Status"). */
export const toneMapState: Record<Tone, MapState> = {
  good: "running",
  warn: "starting",
  bad: "error",
  neutral: "offline",
  busy: "installing",
};

/**
 * A state given as a resource tone, drawn as its map symbol plus the label.
 * `busy` (a run in progress) fades slowly; reduced motion stops it.
 */
export function ToneState({
  tone,
  children,
  ...rest
}: { tone: Tone; children: ReactNode } & Record<`data-${string}`, string>) {
  return (
    <StateLabel state={toneMapState[tone]} pulse={tone === "busy"} {...rest}>
      {children}
    </StateLabel>
  );
}

// TASK-0304 (docs/design/density-and-layout.md rule 3): facts use the width.
// Label over value in a grid that fills the row (two to four columns on a
// desktop, two on a phone) instead of one label/value pair per line.

/** A read-only fact grid: cells of label over value, as many columns as fit. */
export function FactGrid({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <dl
      className={cn(
        "grid grid-cols-[repeat(auto-fill,minmax(min(100%,10rem),1fr))] gap-x-6 gap-y-3 text-sm",
        className,
      )}
    >
      {children}
    </dl>
  );
}

/** One cell of a `FactGrid`; `wide` spans the whole row (long values). */
export function FactCell({
  label,
  children,
  wide,
}: {
  label: string;
  children: ReactNode;
  wide?: boolean;
}) {
  return (
    <div className={cn("flex min-w-0 flex-col gap-0.5", wide === true && "col-span-full")}>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0 font-medium break-words tabular-nums">{children}</dd>
    </div>
  );
}
