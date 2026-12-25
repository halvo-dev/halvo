// TASK-0295 (page audit P-05): the webhooks of a server or of the instance as
// one framed table instead of a card inside a card. Each row shows the name,
// the endpoint host, the format, the event count, the active/off state and
// the delivery health: the newest delivery (state mark and relative time)
// and "x von y erfolgreich" over the most recent deliveries. The health is
// read per webhook from the existing deliveries endpoint, lazily once a row
// comes near the viewport (global lists hold up to 100 webhooks); a summary
// field on the webhook is a post-v1 backend wish (audit §6).
//
// Below a 48 rem wide container the table stacks into one block per webhook
// with the column names as labels (MWG `responsive-table`).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, WebhookIcon } from "lucide-react";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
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
import {
  LoadError,
  LoadingFrame,
  Mono,
  rowLinkClass,
  TableSkeleton,
  ToneState,
} from "@/features/admin/admin-ui";
import type { Tone } from "@/features/resources/resource-ui";
import { listDeliveries, listWebhooks } from "@/features/webhooks/webhook-api";
import {
  deliveryHealth,
  deliveryTime,
  endpointHost,
  HEALTH_SAMPLE,
  relativeAge,
  type Webhook,
  type WebhookDelivery,
  type WebhookScope,
  webhookKeys,
  webhookLimit,
} from "@/features/webhooks/webhook-model";
import { useDeactivatedReasonText, useWebhookTypeLabel } from "@/features/webhooks/webhook-ui";
import { formatDateTime } from "@/lib/format";
import { cn } from "@/lib/utils";

export interface WebhookAccess {
  canRead: boolean;
  canManage: boolean;
}

/** The stacked layout below 48 rem of container width (MWG `responsive-table`). */
const stack = {
  table: "@max-3xl/webhooks:block",
  head: "@max-3xl/webhooks:hidden",
  body: "@max-3xl/webhooks:block",
  row: "@max-3xl/webhooks:grid @max-3xl/webhooks:grid-cols-2 @max-3xl/webhooks:gap-x-4 @max-3xl/webhooks:gap-y-3 @max-3xl/webhooks:px-4 @max-3xl/webhooks:py-3.5",
  cell: "@max-3xl/webhooks:block @max-3xl/webhooks:min-w-0 @max-3xl/webhooks:p-0 @max-3xl/webhooks:text-left @max-3xl/webhooks:whitespace-normal @max-3xl/webhooks:before:mb-0.5 @max-3xl/webhooks:before:block @max-3xl/webhooks:before:text-xs @max-3xl/webhooks:before:font-normal @max-3xl/webhooks:before:text-muted-foreground @max-3xl/webhooks:before:content-[attr(data-label)]",
  wide: "@max-3xl/webhooks:col-span-2",
};

const deliveryTone: Record<WebhookDelivery["state"], Tone> = {
  pending: "busy",
  sending: "busy",
  sent: "good",
  failed: "bad",
  canceled: "neutral",
};

/** A quiet separator between facts on one line; the gap does the spacing. */
function Dot() {
  return (
    <span aria-hidden="true" className="text-muted-foreground">
      ·
    </span>
  );
}

/** True once the element came near the viewport; without IntersectionObserver at once. */
function useNearViewport<T extends Element>(): [React.RefObject<T | null>, boolean] {
  const ref = useRef<T>(null);
  const [near, setNear] = useState(() => typeof IntersectionObserver === "undefined");
  useEffect(() => {
    if (near) return;
    const element = ref.current;
    if (element === null) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setNear(true);
          observer.disconnect();
        }
      },
      { rootMargin: "200px 0px" },
    );
    observer.observe(element);
    return () => observer.disconnect();
  }, [near]);
  return [ref, near];
}

export function WebhookList({
  scope,
  access,
  label,
  newLink,
  header,
}: {
  scope: WebhookScope;
  access: WebhookAccess;
  /** The accessible name of the table. */
  label: string;
  /** The "New webhook" link for the scope. */
  newLink: (className: string, children: ReactNode) => ReactNode;
  /** The page title with the "New webhook" action; without it the action stands beside the text. */
  header?: (action: ReactNode) => ReactNode;
}) {
  const { t, i18n } = useLingui();
  const fullId = useId();
  const captionId = useId();
  const query = useQuery({
    queryKey: webhookKeys.list(scope),
    queryFn: () => listWebhooks(scope),
    retry: false,
  });
  const limit = webhookLimit(scope);
  const webhooks = query.data?.data ?? [];
  const full = webhooks.length >= limit;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const off = webhooks.filter((webhook) => !webhook.active).length;
  const on = webhooks.length - off;

  const newContent = (
    <>
      <PlusIcon aria-hidden="true" />
      <Trans>New webhook</Trans>
    </>
  );
  const newButton = !access.canManage ? null : full ? (
    <div className="flex max-w-80 flex-col items-start gap-1 sm:items-end sm:text-right">
      <Button disabled aria-describedby={fullId}>
        {newContent}
      </Button>
      <p id={fullId} className="text-sm text-muted-foreground">
        {scope.kind === "global"
          ? t`The instance has the maximum of 100 global webhooks. Delete one first.`
          : t`The server has the maximum of 10 webhooks. Delete one first.`}
      </p>
    </div>
  ) : (
    newLink(cn(buttonVariants(), "shrink-0"), newContent)
  );

  const facts = query.isSuccess && (
    <p className="flex flex-wrap gap-x-2 text-sm tabular-nums" data-fact="webhook-limit">
      <span>{t`${n(webhooks.length)} of ${n(limit)} webhooks`}</span>
      {webhooks.length > 0 && (
        <>
          <Dot />
          <span className="text-muted-foreground">{t`${n(on)} active`}</span>
        </>
      )}
      {off > 0 && (
        <>
          <Dot />
          <span className="text-muted-foreground">{t`${n(off)} turned off`}</span>
        </>
      )}
    </p>
  );

  return (
    <>
      {header?.(newButton)}
      <section aria-labelledby={captionId} className="flex min-w-0 flex-col gap-4">
        {header !== undefined ? (
          facts
        ) : (
          <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
            <div className="flex min-w-0 max-w-prose flex-col gap-1.5 text-sm">
              <p className="text-muted-foreground">
                <Trans>
                  A webhook sends chosen events of this server as JSON or as a Discord message to a
                  URL, for example to your Discord channel.
                </Trans>
              </p>
              {facts}
            </div>
            {newButton}
          </div>
        )}
        {query.isPending ? (
          <LoadingFrame label={t`Loading the webhooks…`}>
            <TableSkeleton columns={6} rows={2} />
          </LoadingFrame>
        ) : query.isError ? (
          <LoadError
            title={<Trans>The webhooks could not be loaded</Trans>}
            error={query.error}
            onRetry={() => query.refetch()}
          />
        ) : webhooks.length === 0 ? (
          <EmptyState
            data-empty="webhooks"
            titleAs="h3"
            icon={<WebhookIcon />}
            title={<Trans>No webhooks yet</Trans>}
            description={
              access.canManage ? (
                <Trans>
                  Create a webhook to send events to another service, for example a Discord channel
                  or a monitoring tool.
                </Trans>
              ) : (
                <Trans>There are no webhooks here.</Trans>
              )
            }
          />
        ) : (
          <div className="@container/webhooks min-w-0">
            {/* No region name: the section around it is already the named region. */}
            <TableFrame>
              <Table className={stack.table} aria-labelledby={captionId}>
                <TableCaption id={captionId} className="sr-only">
                  {label}
                </TableCaption>
                <TableHeader className={stack.head}>
                  <TableRow className="hover:bg-transparent">
                    <TableHead scope="col" className="ps-4">{t`Webhook`}</TableHead>
                    <TableHead scope="col">{t`Endpoint`}</TableHead>
                    <TableHead scope="col">{t`Format`}</TableHead>
                    <TableHead scope="col" numeric>
                      {t`Events`}
                    </TableHead>
                    <TableHead scope="col">{t`State`}</TableHead>
                    <TableHead scope="col" className="pe-4">
                      {t`Last delivery`}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody className={stack.body}>
                  {webhooks.map((webhook) => (
                    <WebhookRow key={webhook.id} scope={scope} webhook={webhook} />
                  ))}
                </TableBody>
              </Table>
            </TableFrame>
          </div>
        )}
      </section>
    </>
  );
}

function WebhookLink({
  scope,
  webhookId,
  children,
}: {
  scope: WebhookScope;
  webhookId: string;
  children: ReactNode;
}) {
  return scope.kind === "global" ? (
    <Link to="/admin/webhooks/$webhookId" params={{ webhookId }} className={rowLinkClass}>
      {children}
    </Link>
  ) : (
    <Link
      to="/servers/$serverId/webhooks/$webhookId"
      params={{ serverId: scope.serverId, webhookId }}
      className={rowLinkClass}
    >
      {children}
    </Link>
  );
}

function WebhookRow({ scope, webhook }: { scope: WebhookScope; webhook: Webhook }) {
  const { t, i18n } = useLingui();
  const reasonText = useDeactivatedReasonText();
  const typeLabel = useWebhookTypeLabel();
  const [ref, near] = useNearViewport<HTMLTableRowElement>();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const count = webhook.events.length;
  return (
    <TableRow ref={ref} data-webhook={webhook.id} className={stack.row}>
      <TableHeadCell className={cn(stack.cell, stack.wide, "ps-4 @max-3xl/webhooks:ps-0")}>
        <span className="block min-w-0 max-w-[28rem]">
          <WebhookLink scope={scope} webhookId={webhook.id}>
            {webhook.name}
          </WebhookLink>
          {webhook.description !== "" && (
            <span className="mt-0.5 block text-xs leading-5 font-normal break-words text-muted-foreground">
              {webhook.description}
            </span>
          )}
          {webhook.deactivated_reason !== null && (
            <span
              className="mt-1 block text-xs leading-5 font-normal break-words text-destructive"
              data-fact="deactivated"
            >
              {reasonText(webhook.deactivated_reason)}
            </span>
          )}
        </span>
      </TableHeadCell>
      <TableCell data-label={t`Endpoint`} className={cn(stack.cell, "max-w-56")}>
        <Mono className="text-foreground">{endpointHost(webhook.endpoint_display)}</Mono>
      </TableCell>
      <TableCell data-label={t`Format`} className={cn(stack.cell, "whitespace-nowrap")}>
        <span className="block">{typeLabel(webhook.type)}</span>
        {webhook.payload_template !== null && (
          <span className="block text-xs text-muted-foreground">{t`Custom template`}</span>
        )}
      </TableCell>
      <TableCell data-label={t`Events`} numeric className={stack.cell}>
        {n(count)}
      </TableCell>
      <TableCell data-label={t`State`} className={cn(stack.cell, "whitespace-nowrap")}>
        {webhook.active ? (
          <ToneState tone="good" data-badge="active">
            {t`Active`}
          </ToneState>
        ) : (
          <ToneState tone="neutral" data-badge="inactive">
            {t`Off`}
          </ToneState>
        )}
      </TableCell>
      <TableCell
        data-label={t`Last delivery`}
        className={cn(stack.cell, stack.wide, "pe-4 @max-3xl/webhooks:pe-0")}
      >
        <DeliveryHealthCell scope={scope} webhookId={webhook.id} enabled={near} />
      </TableCell>
    </TableRow>
  );
}

/** The first cell names the row for assistive technology (MWG `responsive-table`). */
function TableHeadCell({ className, children }: { className?: string; children: ReactNode }) {
  return (
    <th
      scope="row"
      data-slot="table-cell"
      className={cn("px-3 py-2.5 text-left align-middle font-normal", className)}
    >
      {children}
    </th>
  );
}

function DeliveryHealthCell({
  scope,
  webhookId,
  enabled,
}: {
  scope: WebhookScope;
  webhookId: string;
  enabled: boolean;
}) {
  const { t, i18n } = useLingui();
  const query = useQuery({
    queryKey: webhookKeys.health(scope, webhookId),
    queryFn: () => listDeliveries(scope, webhookId, undefined, HEALTH_SAMPLE),
    enabled,
    retry: false,
  });
  const [now] = useState(() => Date.now());
  if (query.isError) {
    return (
      <span className="text-sm text-muted-foreground" data-health="error">
        {t`Not available right now`}
      </span>
    );
  }
  if (query.data === undefined) {
    return (
      <span className="flex flex-col gap-1.5" data-health="loading">
        <span className="sr-only">{t`Loading the deliveries…`}</span>
        <Skeleton aria-hidden="true" className="h-4 w-36" />
        <Skeleton aria-hidden="true" className="h-3 w-24" />
      </span>
    );
  }
  const deliveries = query.data.data;
  const health = deliveryHealth(deliveries);
  if (health.last === undefined) {
    return (
      <span className="text-sm text-muted-foreground" data-health="none">
        {t`No deliveries yet`}
      </span>
    );
  }
  const labels: Record<WebhookDelivery["state"], string> = {
    pending: t`Waiting`,
    sending: t`Sending`,
    sent: t`Delivered`,
    failed: t`Failed`,
    canceled: t`Canceled`,
  };
  const when = deliveryTime(health.last);
  const age = relativeAge(i18n.locale, when, now) ?? formatDateTime(when, i18n.locale);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const sample = deliveries.slice(0, HEALTH_SAMPLE);
  return (
    <span className="flex min-w-0 flex-col gap-1" data-health={health.last.state}>
      <span className="flex min-w-0 flex-wrap items-center gap-x-1.5 text-sm">
        <ToneState tone={deliveryTone[health.last.state] ?? "neutral"}>
          {labels[health.last.state] ?? health.last.state}
        </ToneState>
        <Dot />
        <time
          dateTime={when}
          title={formatDateTime(when, i18n.locale)}
          className="text-muted-foreground"
        >
          {age}
        </time>
      </span>
      {health.finished > 0 && (
        <span className="flex items-center gap-2 text-xs text-muted-foreground">
          <HealthStrip deliveries={sample} />
          <span className="tabular-nums" data-health-rate="">
            {t`${n(health.succeeded)} of ${n(health.finished)} successful`}
          </span>
        </span>
      )}
    </span>
  );
}

/**
 * The recent deliveries as small ticks, oldest left, newest right. Decorative:
 * the text next to it says the same; the shape (full or short tick) keeps it
 * readable without colour (WCAG 1.4.1).
 */
function HealthStrip({ deliveries }: { deliveries: readonly WebhookDelivery[] }) {
  const ticks = deliveries.toReversed();
  return (
    <span aria-hidden="true" className="flex h-3 items-end gap-0.5" data-slot="health-strip">
      {ticks.map((delivery) => (
        <span
          key={delivery.id}
          className={cn(
            "w-1 rounded-[1px]",
            delivery.state === "sent"
              ? "h-3 bg-success-solid"
              : delivery.state === "failed"
                ? "h-1.5 bg-danger-solid"
                : "h-3 bg-neutral-solid/40",
          )}
        />
      ))}
    </span>
  );
}
