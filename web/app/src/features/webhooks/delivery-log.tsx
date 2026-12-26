// The delivery log of a webhook (D23, D27, D50, AC-14): event, state, status
// code, attempts, the key version of the last attempt and the body as sent,
// newest first. The body is catalog data only (D3) and is shown as text in a
// <pre>, never interpreted (T-B07).
// TASK-0312 (density rules 1, 4, 5): one table row per delivery with a state
// filter as chips and a page limit of 10 rows ("Show more" reveals the next
// ten and loads older pages of 50 from the panel when needed); the payload and
// the technical facts sit in the row's expansion. Below 48 rem the rows stack.

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { ChevronDownIcon, RotateCwIcon, SendIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import { FilterChip, FilterChipGroup } from "@/components/ui/filter-chips";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { activityLabel } from "@/features/activity/activity-model";
import { stackedLines } from "@/features/admin/admin-ui";
import { checkboxClass } from "@/features/eggs/form-fields";
import { listDeliveries, redeliverWebhook } from "@/features/webhooks/webhook-api";
import {
  deliveryHealth,
  formatPayload,
  HEALTH_SAMPLE,
  type WebhookDelivery,
  type WebhookScope,
  webhookKeys,
} from "@/features/webhooks/webhook-model";
import { DeliveryStatePill, SummaryFact } from "@/features/webhooks/webhook-ui";
import { regionFocusClass } from "@/lib/focus";
import { failureText, idempotencyKey } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { cn } from "@/lib/utils";

/** Refresh while a delivery is still on its way. */
const ACTIVE_POLL_MS = 5_000;

/** Rows shown at once; "Show more" adds this many. */
export const DELIVERY_PAGE_ROWS = 10;

type DeliveryFilter = "all" | "failed" | "open" | "sent";
const DELIVERY_FILTERS: readonly DeliveryFilter[] = ["all", "failed", "open", "sent"];

/**
 * The delivery filter is part of the URL (`?deliveries=failed`) like every
 * list filter (docs/design/patterns.md "Filters and search"), so a filtered
 * log can be linked and survives a reload. For the webhook detail routes.
 */
export function validateDeliverySearch(search: Record<string, unknown>): {
  deliveries?: Exclude<DeliveryFilter, "all"> | undefined;
} {
  const value = DELIVERY_FILTERS.find((filter) => filter !== "all" && filter === search.deliveries);
  return value === undefined || value === "all" ? {} : { deliveries: value };
}

function matchesFilter(delivery: WebhookDelivery, filter: DeliveryFilter): boolean {
  switch (filter) {
    case "all":
      return true;
    case "failed":
      return delivery.state === "failed";
    case "open":
      return delivery.state === "pending" || delivery.state === "sending";
    case "sent":
      return delivery.state === "sent";
  }
}

const stack = {
  ...stackedLines,
  name: cn(
    stackedLines.name,
    "@max-3xl/rows:min-h-7 @max-3xl/rows:pr-24 pointer-coarse:@max-3xl/rows:min-h-8 pointer-coarse:@max-3xl/rows:pr-26",
  ),
  // The two buttons stand in the corner of a stacked row; what "Redeliver"
  // answers follows in the row's own flow, so it never covers a value.
  actions: "w-0 py-1.5 @max-3xl/rows:w-full",
  actionsRow: cn(stackedLines.actionsRow, "@max-3xl/rows:contents"),
  corner:
    "@max-3xl/rows:absolute @max-3xl/rows:top-1 @max-3xl/rows:size-10 @max-3xl/rows:px-0 pointer-coarse:@max-3xl/rows:size-11",
};
const COLUMNS = 6;

export function DeliveryLog({
  scope,
  webhookId,
  canRedeliver = false,
}: {
  scope: WebhookScope;
  webhookId: string;
  canRedeliver?: boolean;
}) {
  const { t, i18n } = useLingui();
  const captionId = useId();
  const query = useInfiniteQuery({
    queryKey: webhookKeys.deliveries(scope, webhookId),
    queryFn: ({ pageParam }) => listDeliveries(scope, webhookId, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_cursor ?? undefined,
    retry: false,
    refetchInterval: (state) =>
      state.state.data?.pages.some((page) =>
        page.data.some((delivery) => delivery.state === "pending" || delivery.state === "sending"),
      )
        ? ACTIVE_POLL_MS
        : false,
  });
  const navigate = useNavigate();
  const search: { deliveries?: string | undefined } = useSearch({ strict: false });
  const filter: DeliveryFilter =
    DELIVERY_FILTERS.find((value) => value === search.deliveries) ?? "all";
  const setFilter = (next: DeliveryFilter) =>
    void navigate({
      to: ".",
      search: (previous: Record<string, unknown>) => ({
        ...previous,
        deliveries: next === "all" ? undefined : next,
      }),
      replace: true,
      resetScroll: false,
    });
  const [limit, setLimit] = useState(DELIVERY_PAGE_ROWS);
  const [focusId, setFocusId] = useState<string | undefined>(undefined);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the deliveries…`}
        </p>
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-48 w-full" />
      </div>
    );
  }
  if (query.data === undefined) {
    return (
      <LoadError
        title={<Trans>The deliveries could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const deliveries = query.data.pages.flatMap((page) => page.data);
  const health = deliveryHealth(deliveries);
  const sample = n(Math.min(deliveries.length, HEALTH_SAMPLE));
  const matching = deliveries.filter((delivery) => matchesFilter(delivery, filter));
  const shown = matching.slice(0, limit);
  const moreLoaded = matching.length > shown.length;
  const canShowMore = moreLoaded || query.hasNextPage;
  const count = (value: DeliveryFilter) =>
    n(deliveries.filter((delivery) => matchesFilter(delivery, value)).length);

  async function showMore() {
    const firstNew = shown.length;
    if (!moreLoaded) {
      const result = await query.fetchNextPage();
      if (result.isError) return;
      const all = result.data?.pages.flatMap((page) => page.data) ?? [];
      const next = all.filter((delivery) => matchesFilter(delivery, filter))[firstNew];
      setLimit(firstNew + DELIVERY_PAGE_ROWS);
      if (next !== undefined) setFocusId(next.id);
      return;
    }
    setLimit(firstNew + DELIVERY_PAGE_ROWS);
    setFocusId(matching[firstNew]?.id);
  }

  const refresh = (
    <Button
      type="button"
      variant="ghost"
      aria-busy={query.isFetching}
      aria-disabled={query.isFetching}
      onClick={() => {
        if (!query.isFetching) void query.refetch();
      }}
    >
      <RotateCwIcon aria-hidden="true" />
      {query.isFetching && !query.isPending ? <Trans>Refreshing…</Trans> : <Trans>Refresh</Trans>}
    </Button>
  );

  if (deliveries.length === 0) {
    return (
      <div className="flex min-w-0 flex-wrap items-start justify-between gap-3">
        <p className="flex items-start gap-2 text-sm" data-empty="deliveries">
          <SendIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          <span>
            <Trans>
              No deliveries yet. They appear here when a chosen event happens. Test events are not
              logged; their result is shown under Test.
            </Trans>
          </span>
        </p>
        {refresh}
      </div>
    );
  }

  const filters: [DeliveryFilter, string][] = [
    ["all", t`All`],
    ["failed", t`Failed`],
    ["open", t`Waiting or sending`],
    ["sent", t`Delivered`],
  ];
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <FilterChipGroup label={t`Filter deliveries by state`}>
          {filters.map(([value, label]) => (
            <FilterChip
              key={value}
              pressed={filter === value}
              count={count(value)}
              onClick={() => {
                setFilter(value);
                setLimit(DELIVERY_PAGE_ROWS);
              }}
            >
              {label}
            </FilterChip>
          ))}
        </FilterChipGroup>
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          {health.finished > 0 && (
            <p className="text-sm tabular-nums" data-health-rate="">
              {t`${n(health.succeeded)} of ${n(health.finished)} successful`}{" "}
              <span className="text-muted-foreground">{t`(of the last ${sample} deliveries)`}</span>
            </p>
          )}
          {refresh}
        </div>
      </div>
      {shown.length === 0 ? (
        <p className="text-sm text-muted-foreground" data-empty="deliveries-filtered">
          <Trans>No loaded delivery has this state.</Trans>
        </p>
      ) : (
        <div className={stack.container}>
          <TableFrame aria-labelledby={captionId}>
            <Table className={stack.table}>
              <TableCaption id={captionId} className="sr-only">
                {t`Delivery log`}
              </TableCaption>
              <TableHeader sticky className={stack.head}>
                <TableRow className="hover:bg-transparent">
                  <TableHead scope="col">{t`Event`}</TableHead>
                  <TableHead scope="col">{t`State`}</TableHead>
                  <TableHead scope="col">{t`Last attempt`}</TableHead>
                  <TableHead scope="col">{t`Response`}</TableHead>
                  <TableHead scope="col" numeric>
                    {t`Attempts`}
                  </TableHead>
                  <TableHead scope="col">
                    <span className="sr-only">{t`Actions`}</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody className={stack.body}>
                {shown.map((delivery) => (
                  <DeliveryRow
                    key={delivery.id}
                    delivery={delivery}
                    focused={delivery.id === focusId}
                    redeliver={
                      canRedeliver ? (
                        <RedeliverDelivery
                          scope={scope}
                          webhookId={webhookId}
                          deliveryId={delivery.id}
                        />
                      ) : undefined
                    }
                  />
                ))}
              </TableBody>
            </Table>
          </TableFrame>
        </div>
      )}
      {query.isFetchNextPageError && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failureText(i18n, query.error, t`More deliveries could not be loaded. Try again.`)}
        </p>
      )}
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
        <p className="text-sm text-muted-foreground tabular-nums" data-fact="deliveries-shown">
          {query.hasNextPage
            ? t`${n(shown.length)} of ${n(matching.length)} loaded deliveries shown.`
            : t`${n(shown.length)} of ${n(matching.length)} deliveries shown.`}
        </p>
        {canShowMore && (
          <Button
            variant="outline"
            aria-busy={query.isFetchingNextPage}
            aria-disabled={query.isFetchingNextPage}
            onClick={() => {
              if (!query.isFetchingNextPage) void showMore();
            }}
          >
            {query.isFetchingNextPage ? (
              <Trans>Loading…</Trans>
            ) : (
              <Trans>Show more deliveries</Trans>
            )}
          </Button>
        )}
      </div>
    </div>
  );
}

function DeliveryRow({
  delivery,
  focused,
  redeliver,
}: {
  delivery: WebhookDelivery;
  focused: boolean;
  redeliver: React.ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const ref = useRef<HTMLTableRowElement>(null);
  const [open, setOpen] = useState(false);
  // Formatted for reading, or byte for byte as sent (for HMAC debugging; still text).
  const [raw, setRaw] = useState(false);
  useEffect(() => {
    if (focused) ref.current?.focus();
  }, [focused]);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const event = activityLabel(delivery.event, i18n.locale);
  const response =
    delivery.attempts === 0
      ? "–"
      : delivery.status_code !== null
        ? t`HTTP ${delivery.status_code}`
        : delivery.state === "failed"
          ? t`No response (connection failed or timed out)`
          : t`No response yet`;
  return (
    <>
      <TableRow
        ref={ref}
        tabIndex={focused ? -1 : undefined}
        data-delivery={delivery.id}
        className={cn(stack.row, open && "border-b-0", focused && regionFocusClass)}
      >
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.name,
            "min-w-40 text-sm font-medium whitespace-normal text-foreground @5xl/rows:min-w-52",
          )}
        >
          <span className="break-words">{event}</span>
        </TableHead>
        <TableCell className={cn(stack.cell, "whitespace-nowrap @max-3xl/rows:whitespace-nowrap")}>
          <DeliveryStatePill state={delivery.state} />
        </TableCell>
        <TableCell className={cn(stack.cell, "whitespace-nowrap text-muted-foreground")}>
          {delivery.last_attempt_at !== null ? (
            <time dateTime={delivery.last_attempt_at}>
              {formatDateTime(delivery.last_attempt_at, i18n.locale)}
            </time>
          ) : (
            t`Not attempted yet`
          )}
        </TableCell>
        <TableCell
          className={cn(
            stack.cell,
            "max-w-64",
            delivery.attempts === 0 && stack.away,
            // "No response (…)" is a sentence, a status code is not.
            delivery.attempts > 0 && delivery.status_code === null ? "min-w-44" : "min-w-24",
          )}
        >
          {response}
        </TableCell>
        <TableCell
          data-label={t`Attempts`}
          numeric
          className={cn(stack.cell, stack.named, delivery.attempts === 0 && stack.away)}
        >
          {n(delivery.attempts)}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.actions)}>
          <span className={cn(stack.actionsRow, "items-start")}>
            {redeliver}
            <button
              type="button"
              aria-expanded={open}
              aria-controls={`${id}-details`}
              aria-label={t`Details of ${event}`}
              onClick={() => setOpen((value) => !value)}
              className={cn(
                buttonVariants({ variant: "ghost", size: "icon" }),
                "size-10",
                stack.corner,
                "@max-3xl/rows:right-2",
              )}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  open && "rotate-180",
                )}
              />
            </button>
          </span>
        </TableCell>
      </TableRow>
      <TableRow
        id={`${id}-details`}
        hidden={!open}
        data-delivery-details={delivery.id}
        className={stack.details}
      >
        <TableCell colSpan={COLUMNS} className={stack.detailsCell}>
          {open && (
            <div className="flex min-w-0 flex-col gap-4 whitespace-normal">
              <div className="flex min-w-0 flex-col gap-2">
                <div className="flex items-center gap-2">
                  <input
                    id={`${id}-raw`}
                    type="checkbox"
                    className={checkboxClass}
                    checked={raw}
                    onChange={(change) => setRaw(change.currentTarget.checked)}
                  />
                  <Label htmlFor={`${id}-raw`}>{t`Show exactly as sent (unformatted)`}</Label>
                </div>
                <pre
                  className="rounded-lg border bg-muted p-3 font-mono text-xs break-all whitespace-pre-wrap"
                  data-payload={raw ? "raw" : "formatted"}
                >
                  {raw ? delivery.payload : formatPayload(delivery.payload)}
                </pre>
              </div>
              <dl className="grid min-w-0 grid-cols-2 gap-x-6 gap-y-3 text-sm @3xl/rows:grid-cols-[repeat(4,auto)] @3xl/rows:justify-start @3xl/rows:gap-x-10">
                <SummaryFact label={t`Created`}>
                  <time dateTime={delivery.created_at}>
                    {formatDateTime(delivery.created_at, i18n.locale)}
                  </time>
                </SummaryFact>
                <SummaryFact label={t`Event key`}>
                  <code translate="no" className="font-mono text-xs break-all">
                    {delivery.event}
                  </code>
                </SummaryFact>
                <SummaryFact label={t`Key version (kid)`}>
                  <span className="tabular-nums">
                    {delivery.secret_version !== null ? n(delivery.secret_version) : "–"}
                  </span>
                </SummaryFact>
                <SummaryFact label={t`Delivery ID`} className="@max-3xl/rows:col-span-full">
                  <code translate="no" className="font-mono text-xs break-all">
                    {delivery.id}
                  </code>
                </SummaryFact>
              </dl>
            </div>
          )}
        </TableCell>
      </TableRow>
    </>
  );
}

const outcomeClass =
  "w-0 min-w-full text-right text-xs whitespace-normal wrap-anywhere @max-3xl/rows:text-left";

function RedeliverDelivery({
  scope,
  webhookId,
  deliveryId,
}: {
  scope: WebhookScope;
  webhookId: string;
  deliveryId: string;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);
  const busy = useRef(false);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  const [error, setError] = useState<string | undefined>(undefined);

  async function send() {
    if (busy.current) return;
    busy.current = true;
    setPending(true);
    setStatus("");
    setError(undefined);
    try {
      await redeliverWebhook(
        scope,
        webhookId,
        deliveryId,
        idempotencyKey(lastAttempt, { webhookId, deliveryId }),
      );
      lastAttempt.current = undefined;
      setStatus(t`A new delivery was queued.`);
      await queryClient.invalidateQueries({ queryKey: webhookKeys.deliveries(scope, webhookId) });
    } catch (failure) {
      // Keep the key: a lost response may already have queued this call.
      setError(failureText(i18n, failure, t`The delivery could not be queued. Try again.`));
    } finally {
      busy.current = false;
      setPending(false);
    }
  }

  const text = pending ? t`Queuing…` : t`Redeliver`;
  return (
    <span className="flex shrink-0 flex-col items-end gap-1 @max-3xl/rows:contents">
      <Button
        type="button"
        variant="ghost"
        className={cn(stack.corner, "@max-3xl/rows:right-12 pointer-coarse:@max-3xl/rows:right-13")}
        aria-busy={pending}
        aria-disabled={pending}
        title={text}
        onClick={() => void send()}
      >
        <RotateCwIcon aria-hidden="true" />
        {/* In a narrow table the icon stands for the word; the name and the title keep it. */}
        <span className="@max-5xl/rows:sr-only">{text}</span>
      </Button>
      {/* As wide as the button, so the message never widens the column or reaches the next one. */}
      <span role="status" className={cn(outcomeClass, "empty:sr-only")}>
        {status}
      </span>
      {error !== undefined && (
        <span role="alert" className={cn(outcomeClass, "text-destructive")}>
          {error}
        </span>
      )}
    </span>
  );
}
