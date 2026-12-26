// The webhook pages of both scopes (SPEC-0008 D21–D27, AC-14, P-CROSS-03,
// P-UI-15): `/admin/webhooks[/new|/$webhookId]` for global webhooks
// (`admin.webhooks.manage`) and `/servers/$serverId/webhooks[/new|/$webhookId]`
// for server webhooks (`server.webhooks.read` to see, `.manage` to change).
// Actions are hidden by permission only; the panel decides every request (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CircleAlertIcon, PencilIcon, Trash2Icon } from "lucide-react";
import {
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useId,
  useRef,
  useState,
} from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Fact, Facts } from "@/components/facts";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { InfoPopover } from "@/components/ui/info-popover";
import {
  SideSheet,
  SideSheetContent,
  SideSheetDescription,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { activityLabel } from "@/features/activity/activity-model";
import { BackLink } from "@/features/admin/admin-ui";
import { firstSheetField } from "@/features/backups/sheet-focus";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { ServerFrame } from "@/features/servers/server-frame";
import { DeliveryLog } from "@/features/webhooks/delivery-log";
import { SecretPanel } from "@/features/webhooks/secret-panel";
import {
  createWebhook,
  deleteWebhook,
  getWebhook,
  rotateWebhookSecret,
  testWebhook,
  updateWebhook,
} from "@/features/webhooks/webhook-api";
import { WebhookForm } from "@/features/webhooks/webhook-form";
import { WebhookList } from "@/features/webhooks/webhook-list";
import {
  createBody,
  draftFromWebhook,
  emptyDraft,
  GLOBAL_SCOPE,
  updateBody,
  type Webhook,
  type WebhookScope,
  type WebhookTestResult,
  webhookKeys,
  withoutSecret,
} from "@/features/webhooks/webhook-model";
import {
  SummaryFact,
  TechnicalDetails,
  useDeactivatedReasonText,
  WebhookFormat,
  WebhookStateBadge,
} from "@/features/webhooks/webhook-ui";
import { useFocusTarget } from "@/lib/action-focus";
import { isApiError, problemCodeFromType, type Server } from "@/lib/api";
import { headingFocusClass, useFocusReturn } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

interface Access {
  canRead: boolean;
  canManage: boolean;
}

function useAccess(scope: WebhookScope, server?: Server): Access {
  const user = useCurrentUser();
  if (scope.kind === "global") {
    return {
      canRead: canPerform(user, "admin.webhooks.read"),
      canManage: canPerform(user, "admin.webhooks.manage"),
    };
  }
  return {
    canRead: canPerform(user, "server.webhooks.read", server),
    canManage: canPerform(user, "server.webhooks.manage", server),
  };
}

function NoPermission({ children }: { children: ReactNode }) {
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription>{children}</AlertDescription>
    </Alert>
  );
}

/** The link back to the list, above the title of a detail or new page. */
function BackToList({ scope }: { scope: WebhookScope }) {
  return scope.kind === "global" ? (
    <BackLink to="/admin/webhooks">
      <Trans>All global webhooks</Trans>
    </BackLink>
  ) : (
    <BackLink to="/servers/$serverId/webhooks" params={{ serverId: scope.serverId }}>
      <Trans>All webhooks of this server</Trans>
    </BackLink>
  );
}

// --- List ---

export function GlobalWebhooksPage() {
  const { t } = useLingui();
  const access = useAccess(GLOBAL_SCOPE);
  const header = (action?: ReactNode) => (
    <PageHeader
      title={t`Webhooks`}
      description={
        <Trans>
          Global webhooks receive chosen events of the whole instance, signed with HMAC.
        </Trans>
      }
      action={action}
    />
  );
  if (!access.canRead) {
    return (
      <>
        {header()}
        <NoPermission>
          <Trans>You do not have permission to see global webhooks.</Trans>
        </NoPermission>
      </>
    );
  }
  return (
    <WebhookList
      scope={GLOBAL_SCOPE}
      access={access}
      label={t`Global webhooks`}
      header={header}
      newLink={(className, children) => (
        <Link to="/admin/webhooks/new" className={className}>
          {children}
        </Link>
      )}
    />
  );
}

export function ServerWebhooksPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>
      {(server) => <ServerWebhookList server={server} />}
    </ServerFrame>
  );
}

function ServerWebhookList({ server }: { server: Server }) {
  const { t } = useLingui();
  const scope: WebhookScope = { kind: "server", serverId: server.id };
  const access = useAccess(scope, server);
  if (!access.canRead) {
    return (
      <NoPermission>
        <Trans>You do not have permission to see the webhooks of this server.</Trans>
      </NoPermission>
    );
  }
  return (
    <WebhookList
      scope={scope}
      access={access}
      label={t`Webhooks of ${server.name}`}
      newLink={(className, children) => (
        <Link
          to="/servers/$serverId/webhooks/new"
          params={{ serverId: server.id }}
          className={className}
        >
          {children}
        </Link>
      )}
    />
  );
}

// --- New ---

export function NewGlobalWebhookPage() {
  const { t } = useLingui();
  const access = useAccess(GLOBAL_SCOPE);
  return (
    <>
      <BackToList scope={GLOBAL_SCOPE} />
      <PageHeader
        title={t`New global webhook`}
        description={<Trans>Choose where Halvo sends which events.</Trans>}
      />
      {access.canManage ? (
        <NewWebhook scope={GLOBAL_SCOPE} />
      ) : (
        <NoPermission>
          <Trans>You do not have permission to manage global webhooks.</Trans>
        </NoPermission>
      )}
    </>
  );
}

export function NewServerWebhookPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>
      {(server) => <NewServerWebhook server={server} />}
    </ServerFrame>
  );
}

function NewServerWebhook({ server }: { server: Server }) {
  const scope: WebhookScope = { kind: "server", serverId: server.id };
  const access = useAccess(scope, server);
  if (!access.canManage) {
    return (
      <NoPermission>
        <Trans>You do not have permission to manage the webhooks of this server.</Trans>
      </NoPermission>
    );
  }
  return <NewWebhook scope={scope} />;
}

function NewWebhook({ scope }: { scope: WebhookScope }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  // The secret lives only here, for this one view (S-13).
  const [created, setCreated] = useState<{ webhook: Webhook; secret: string } | undefined>(
    undefined,
  );

  if (created !== undefined) {
    const open = () =>
      scope.kind === "global"
        ? navigate({ to: "/admin/webhooks/$webhookId", params: { webhookId: created.webhook.id } })
        : navigate({
            to: "/servers/$serverId/webhooks/$webhookId",
            params: { serverId: scope.serverId, webhookId: created.webhook.id },
          });
    return (
      <div className="flex max-w-3xl flex-col gap-4">
        <p role="status" className="text-sm">
          {t`The webhook “${created.webhook.name}” was created.`}
        </p>
        <SecretPanel
          secret={created.secret}
          version={created.webhook.secret_version}
          rotated={false}
          doneLabel={t`I have stored the secret, open the webhook`}
          onDone={() => {
            setCreated(undefined);
            void open();
          }}
        />
      </div>
    );
  }

  // TASK-0312 (density rules 3 and 5): the form takes the full page width;
  // what happens after creating is one line beside the button, the steps sit
  // in an info popover (it was a rail beside the form, TASK-0298).
  return (
    <div className="flex min-w-0 flex-col gap-4">
      {scope.kind === "server" && (
        <div className="flex min-w-0 flex-col items-start gap-2">
          <BackToList scope={scope} />
          {/* The page's title is the server; this names the task. */}
          <h2 className="text-section">
            <Trans>New webhook</Trans>
          </h2>
        </div>
      )}
      <WebhookForm
        scope={scope}
        initial={emptyDraft()}
        submitLabel={t`Create webhook`}
        pendingLabel={t`Creating…`}
        submitNote={<AfterCreatingNote />}
        onSubmit={async (draft) => {
          const result = await createWebhook(scope, createBody(draft));
          const webhook = withoutSecret(result);
          queryClient.setQueryData(webhookKeys.detail(scope, webhook.id), webhook);
          await queryClient.invalidateQueries({ queryKey: webhookKeys.list(scope) });
          setCreated({ webhook, secret: result.secret });
          return true;
        }}
      />
    </div>
  );
}

/** What happens after "Create webhook": facts the form itself does not show. */
function AfterCreatingNote() {
  const { t } = useLingui();
  return (
    <span className="flex min-w-0 items-center gap-1 text-sm text-muted-foreground">
      <Trans>The signing secret is shown once after creating.</Trans>
      <InfoPopover label={t`After creating`}>
        <ol className="flex list-decimal flex-col gap-2 pl-5">
          <li>
            <Trans>
              Halvo shows the signing secret once. Store it with the receiver; it cannot be shown
              again.
            </Trans>
          </li>
          <li>
            <Trans>
              Every delivery is signed, so the receiver can check that it comes from this panel.
            </Trans>
          </li>
          <li>
            <Trans>
              Failed deliveries are retried only after a rate limit or a connection error. The
              deliveries on the webhook's page show each attempt.
            </Trans>
          </li>
        </ol>
      </InfoPopover>
    </span>
  );
}

// --- Detail ---

export function GlobalWebhookPage({ webhookId }: { webhookId: string }) {
  const { t } = useLingui();
  const access = useAccess(GLOBAL_SCOPE);
  const query = useWebhookQuery(GLOBAL_SCOPE, webhookId, access.canRead);
  return (
    <>
      <BackToList scope={GLOBAL_SCOPE} />
      <PageHeader
        title={query.data?.name ?? t`Webhook`}
        description={
          query.data !== undefined ? <WebhookStateBadge webhook={query.data} /> : undefined
        }
      />
      {access.canRead ? (
        <WebhookDetail
          scope={GLOBAL_SCOPE}
          access={access}
          query={query}
          validId={WEBHOOK_ID.test(webhookId)}
        />
      ) : (
        <NoPermission>
          <Trans>You do not have permission to see global webhooks.</Trans>
        </NoPermission>
      )}
    </>
  );
}

export function ServerWebhookPage({
  serverId,
  webhookId,
}: {
  serverId: string;
  webhookId: string;
}) {
  return (
    <ServerFrame serverId={serverId}>
      {(server) => <ServerWebhook server={server} webhookId={webhookId} />}
    </ServerFrame>
  );
}

function ServerWebhook({ server, webhookId }: { server: Server; webhookId: string }) {
  const scope: WebhookScope = { kind: "server", serverId: server.id };
  const access = useAccess(scope, server);
  const query = useWebhookQuery(scope, webhookId, access.canRead);
  if (!access.canRead) {
    return (
      <NoPermission>
        <Trans>You do not have permission to see the webhooks of this server.</Trans>
      </NoPermission>
    );
  }
  return (
    <WebhookDetail
      scope={scope}
      access={access}
      query={query}
      validId={WEBHOOK_ID.test(webhookId)}
      showTitle
    />
  );
}

/** WebhookID of the contract; anything else in the URL is "does not exist", never a request. */
const WEBHOOK_ID = /^whk_[0-9a-z]{26}$/;

function useWebhookQuery(scope: WebhookScope, webhookId: string, enabled: boolean) {
  return useQuery({
    queryKey: webhookKeys.detail(scope, webhookId),
    queryFn: () => getWebhook(scope, webhookId),
    // A malformed ID in the URL is "does not exist" and never becomes a path parameter.
    enabled: enabled && WEBHOOK_ID.test(webhookId),
    retry: false,
  });
}

function WebhookDetail({
  scope,
  access,
  query,
  validId,
  showTitle = false,
}: {
  scope: WebhookScope;
  access: Access;
  query: ReturnType<typeof useWebhookQuery>;
  validId: boolean;
  /** Server pages have the server as the page title, so the webhook gets a section title. */
  showTitle?: boolean;
}) {
  const { t } = useLingui();
  if (validId && query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the webhook…`}
        </p>
        <Skeleton className="h-24 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (!validId || query.isError) {
    const notFound = !validId || isApiError(query.error, "not_found");
    return (
      <div className="flex flex-col gap-4">
        {scope.kind === "server" && <BackToList scope={scope} />}
        <LoadError
          title={
            notFound ? (
              <Trans>This webhook does not exist or was deleted.</Trans>
            ) : (
              <Trans>The webhook could not be loaded</Trans>
            )
          }
          {...(notFound ? {} : { error: query.error, onRetry: () => query.refetch() })}
        />
      </div>
    );
  }
  if (query.data === undefined) return null;
  return (
    <WebhookDetailBody scope={scope} access={access} webhook={query.data} showTitle={showTitle} />
  );
}

function WebhookDetailBody({
  scope,
  access,
  webhook,
  showTitle,
}: {
  scope: WebhookScope;
  access: Access;
  webhook: Webhook;
  showTitle: boolean;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const reasonText = useDeactivatedReasonText();
  const [status, setStatus] = useState("");
  // The rotated secret lives only here, until "Done" (S-13).
  const [rotated, setRotated] = useState<{ value: string; version: number } | undefined>(undefined);
  // After "Done" the panel's button is gone: the focus moves to the heading of
  // the signing secret (WCAG 2.4.3).
  const secretHeadingRef = useRef<HTMLHeadingElement>(null);
  const returnFocus = useFocusReturn();
  const configHeadingId = useId();

  async function saved(next: Webhook) {
    queryClient.setQueryData(webhookKeys.detail(scope, next.id), next);
    await queryClient.invalidateQueries({ queryKey: webhookKeys.list(scope) });
  }

  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const eventLabels = webhook.events.map((event) => activityLabel(event, i18n.locale));
  const firstEvents = eventLabels.slice(0, EVENTS_SHOWN);
  const moreEvents = eventLabels.length - firstEvents.length;

  // TASK-0312 (density rules 1, 3, 5, 7): the configuration as a summary
  // with one Edit action (the form opens in a side sheet), test, secret and
  // delete in one quiet row of equal parts below it (a rail beside the short
  // summary left half the page empty), then the deliveries as a table.
  return (
    <div className="flex min-w-0 flex-col gap-5">
      {scope.kind === "server" && <BackToList scope={scope} />}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
      {webhook.deactivated_reason !== null && (
        <Alert variant="destructive" data-fact="deactivated" className="xl:max-w-3xl">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>This webhook was turned off</Trans>
          </AlertTitle>
          <AlertDescription>
            <p>{reasonText(webhook.deactivated_reason)}</p>
          </AlertDescription>
        </Alert>
      )}
      <div className="flex min-w-0 flex-col gap-5" data-slot="webhook-detail">
        <section
          aria-labelledby={configHeadingId}
          className="flex min-w-0 flex-col gap-4 rounded-xl border bg-card px-4 py-4 sm:px-[23px] sm:py-5"
          data-column="configuration"
        >
          <div className="flex min-w-0 flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 flex-col gap-1.5">
              <h2 id={configHeadingId} className="text-section break-words">
                {showTitle ? t`Webhook “${webhook.name}”` : t`Configuration`}
              </h2>
              {showTitle && <WebhookStateBadge webhook={webhook} />}
              {webhook.description !== "" && (
                <p className="max-w-[70ch] text-sm break-words text-muted-foreground">
                  {webhook.description}
                </p>
              )}
            </div>
            {access.canManage && (
              <EditWebhookSheet
                scope={scope}
                webhook={webhook}
                onSaved={async (next) => {
                  await saved(next);
                  setStatus(t`The changes to “${next.name}” were saved.`);
                }}
              />
            )}
          </div>
          <dl className="grid min-w-0 grid-cols-2 gap-x-8 gap-y-3 text-sm max-sm:gap-x-4 lg:grid-cols-3">
            <SummaryFact label={t`Endpoint`} className="max-sm:col-span-full">
              <code translate="no" className="font-mono text-xs break-all">
                {webhook.endpoint_display}
              </code>
            </SummaryFact>
            <SummaryFact label={t`Format`}>
              <WebhookFormat webhook={webhook} />
            </SummaryFact>
            <SummaryFact label={t`Created`}>
              <time dateTime={webhook.created_at}>
                {formatDateTime(webhook.created_at, i18n.locale)}
              </time>
            </SummaryFact>
            <SummaryFact label={t`Events (${n(eventLabels.length)})`} className="col-span-2">
              <span data-fact="events">
                {firstEvents.join(", ")}
                {moreEvents > 0 && (
                  <span className="text-muted-foreground">{` ${t`and ${n(moreEvents)} more`}`}</span>
                )}
              </span>
            </SummaryFact>
            <SummaryFact label={t`Custom headers`}>
              {webhook.headers.length === 0 ? (
                <span className="text-muted-foreground">{t`None`}</span>
              ) : (
                <span className="flex flex-wrap gap-x-3 gap-y-1">
                  {webhook.headers.map((header) => (
                    <code key={header.name} translate="no" className="font-mono text-xs break-all">
                      {header.name}
                    </code>
                  ))}
                </span>
              )}
            </SummaryFact>
          </dl>
          <TechnicalDetails>
            <Fact label={t`Webhook ID`}>
              <code translate="no" className="font-mono text-xs break-all">
                {webhook.id}
              </code>
            </Fact>
            <Fact label={t`Events`}>
              <ul className="flex flex-col gap-0.5">
                {webhook.events.map((event, index) => (
                  <li key={event} className="break-words">
                    {eventLabels[index]}{" "}
                    <code
                      translate="no"
                      className="font-mono text-xs break-all text-muted-foreground"
                    >
                      {event}
                    </code>
                  </li>
                ))}
              </ul>
            </Fact>
            <Fact label={t`Key version (kid)`}>
              <span className="tabular-nums">{n(webhook.secret_version)}</span>
            </Fact>
          </TechnicalDetails>
        </section>

        {rotated !== undefined && (
          <SecretPanel
            key={rotated.version}
            secret={rotated.value}
            version={rotated.version}
            rotated
            doneLabel={t`I have stored the new secret`}
            onDone={() => {
              setRotated(undefined);
              returnFocus(secretHeadingRef);
            }}
          />
        )}

        {access.canManage && (
          <aside
            aria-label={t`Webhook actions`}
            className="grid min-w-0 divide-y rounded-xl border bg-card lg:grid-cols-3 lg:grid-rows-[auto_auto_1fr] lg:divide-x lg:divide-y-0"
            data-column="actions"
          >
            <TestSend scope={scope} webhook={webhook} />
            <SigningSecret
              scope={scope}
              webhook={webhook}
              headingRef={secretHeadingRef}
              onRotated={async (secret, next) => {
                setRotated({ value: secret, version: next.secret_version });
                await saved(next);
              }}
            />
            <DeleteWebhook
              scope={scope}
              webhook={webhook}
              onDeleted={async () => {
                // The secret of a deleted webhook is worth no question.
                setRotated(undefined);
                queryClient.removeQueries({ queryKey: webhookKeys.detail(scope, webhook.id) });
                await queryClient.invalidateQueries({ queryKey: webhookKeys.list(scope) });
                if (scope.kind === "global")
                  await navigate({ to: "/admin/webhooks", ignoreBlocker: true });
                else
                  await navigate({
                    to: "/servers/$serverId/webhooks",
                    params: { serverId: scope.serverId },
                    ignoreBlocker: true,
                  });
              }}
            />
          </aside>
        )}
      </div>

      <div data-column="deliveries">
        <PreviewSection title={t`Deliveries`}>
          <DeliveryLog
            scope={scope}
            webhookId={webhook.id}
            canRedeliver={access.canManage && webhook.active}
          />
        </PreviewSection>
      </div>
    </div>
  );
}

/** Event labels shown in the summary before "and N more". */
const EVENTS_SHOWN = 4;

/** One group of the action rail: a heading, a short line and its action. */
function RailGroup({
  title,
  text,
  headingRef,
  children,
}: {
  title: string;
  text: ReactNode;
  headingRef?: Ref<HTMLHeadingElement>;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <section
      aria-labelledby={id}
      // Side by side the parts share the rows of the panel: with texts of
      // different length their buttons still stand on one line.
      className="flex min-w-0 flex-col items-start gap-2 px-4 py-4 sm:px-[23px] lg:row-span-3 lg:grid lg:grid-rows-subgrid"
    >
      <h2
        id={id}
        ref={headingRef}
        tabIndex={headingRef !== undefined ? -1 : undefined}
        className={cn("text-section", headingRef !== undefined && headingFocusClass)}
      >
        {title}
      </h2>
      <p className="text-sm text-muted-foreground">{text}</p>
      <div className="flex w-full min-w-0 flex-col items-start gap-2">{children}</div>
    </section>
  );
}

/**
 * The edit form in a side sheet (density rule 7: a long form with groups is
 * a sheet, not a modal). Focus starts in the first field and returns to the
 * Edit button when the sheet closes; closing with unsaved changes asks first.
 */
function EditWebhookSheet({
  scope,
  webhook,
  onSaved,
}: {
  scope: WebhookScope;
  webhook: Webhook;
  onSaved: (next: Webhook) => Promise<void>;
}) {
  const { t } = useLingui();
  const [open, setOpen] = useState(false);
  const [dirty, setDirty] = useState(false);
  const sheetRef = useRef<HTMLDivElement>(null);
  const onDirtyChange = useCallback((value: boolean) => setDirty(value), []);
  return (
    <SideSheet
      open={open}
      dirty={dirty}
      onOpenChange={(next) => {
        if (!next) setDirty(false);
        setOpen(next);
      }}
    >
      <SideSheetTrigger render={<Button type="button" variant="outline" />}>
        <PencilIcon aria-hidden="true" />
        <Trans>Edit webhook</Trans>
      </SideSheetTrigger>
      <SideSheetContent
        ref={sheetRef}
        size="lg"
        initialFocus={() => firstSheetField(sheetRef.current)}
      >
        <SideSheetHeader>
          <SideSheetTitle>{t`Edit “${webhook.name}”`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>Changes apply to the next delivery.</Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        <WebhookForm
          inSheet
          scope={scope}
          webhook={webhook}
          initial={draftFromWebhook(webhook)}
          submitLabel={t`Save changes`}
          pendingLabel={t`Saving…`}
          onDirtyChange={onDirtyChange}
          onSubmit={async (draft) => {
            const body = updateBody(webhook, draft);
            if (body === undefined) return false;
            const next = await updateWebhook(scope, webhook.id, body);
            setDirty(false);
            await onSaved(next);
            setOpen(false);
            return true;
          }}
        />
      </SideSheetContent>
    </SideSheet>
  );
}

function DeleteWebhook({
  scope,
  webhook,
  onDeleted,
}: {
  scope: WebhookScope;
  webhook: Webhook;
  onDeleted: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  return (
    <RailGroup
      title={t`Delete the webhook`}
      text={<Trans>Stops all deliveries; the delivery log is kept until its retention ends.</Trans>}
    >
      <ConfirmDialog
        trigger={
          <>
            <Trash2Icon aria-hidden="true" />
            <Trans>Delete webhook</Trans>
          </>
        }
        triggerVariant="destructive"
        title={t`Delete the webhook “${webhook.name}”?`}
        description={
          <Trans>
            The receiver gets no more events from it and pending deliveries are canceled. This
            cannot be undone.
          </Trans>
        }
        confirmLabel={t`Delete webhook`}
        pendingLabel={t`Deleting…`}
        destructive
        onConfirm={async () => {
          try {
            await deleteWebhook(scope, webhook.id);
          } catch (failure) {
            return failureText(i18n, failure, t`The webhook could not be deleted. Try again.`);
          }
          await onDeleted();
          return undefined;
        }}
      />
    </RailGroup>
  );
}

function SigningSecret({
  scope,
  webhook,
  headingRef,
  onRotated,
}: {
  scope: WebhookScope;
  webhook: Webhook;
  headingRef: RefObject<HTMLHeadingElement | null>;
  onRotated: (secret: string, webhook: Webhook) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const version = new Intl.NumberFormat(i18n.locale).format(webhook.secret_version);
  // The new secret takes the focus while the dialog still fades out; the dialog
  // must not take it back to its trigger then. Whoever closes the panel within
  // that moment gets this section's heading, as after the fade.
  const rotatedRef = useRef(false);
  const keepOnSecret = useFocusTarget(() => {
    if (!rotatedRef.current) return null;
    if (document.querySelector("[data-secret-panel]") === null) return headingRef.current;
    const active = document.activeElement;
    return active instanceof HTMLElement && active.closest("[data-secret-panel]") !== null
      ? active
      : null;
  });
  return (
    <RailGroup
      title={t`Signing secret`}
      headingRef={headingRef}
      text={
        <>
          {t`Deliveries are signed with secret version ${version} (kid).`}{" "}
          <Trans>Rotate it if it leaked or got lost.</Trans>
        </>
      }
    >
      <ConfirmDialog
        trigger={<Trans>Rotate the secret</Trans>}
        title={t`Rotate the signing secret?`}
        description={
          <Trans>
            The current secret stops working at once: every later delivery, including retries, is
            signed with the new one. Update the receiver right after.
          </Trans>
        }
        confirmLabel={t`Rotate the secret`}
        pendingLabel={t`Rotating…`}
        finalFocus={keepOnSecret}
        onOpenChange={(open) => {
          if (open) rotatedRef.current = false;
        }}
        onConfirm={async () => {
          try {
            const result = await rotateWebhookSecret(scope, webhook.id);
            rotatedRef.current = true;
            await onRotated(result.secret, withoutSecret(result));
            return undefined;
          } catch (failure) {
            return failureText(i18n, failure, t`The secret could not be rotated. Try again.`);
          }
        }}
      />
    </RailGroup>
  );
}

function TestSend({ scope, webhook }: { scope: WebhookScope; webhook: Webhook }) {
  const { t, i18n } = useLingui();
  const [pending, setPending] = useState(false);
  const [result, setResult] = useState<WebhookTestResult | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  async function send() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    setResult(undefined);
    try {
      // D26: the result is only this answer; the panel stores no delivery for a test.
      setResult(await testWebhook(scope, webhook.id));
    } catch (failure) {
      setError(failureText(i18n, failure, t`The test event could not be sent. Try again.`));
    } finally {
      setPending(false);
    }
  }

  const ok =
    result !== undefined &&
    result.status_code !== null &&
    result.status_code >= 200 &&
    result.status_code < 300;
  return (
    <RailGroup
      title={t`Test`}
      text={
        <Trans>
          Sends a signed test event now, without retries. Test events are not logged; at most 5 per
          minute.
        </Trans>
      }
    >
      <Button
        type="button"
        variant="outline"
        aria-busy={pending}
        aria-disabled={pending}
        onClick={() => void send()}
      >
        {pending ? <Trans>Sending…</Trans> : <Trans>Send a test event</Trans>}
      </Button>
      <div aria-live="polite" className="w-full text-sm">
        {error !== undefined && <p className="break-words text-destructive">{error}</p>}
        {result !== undefined && (
          <div className="flex flex-col gap-2" data-test-result={ok ? "ok" : "failed"}>
            <p className={ok ? "font-medium" : "font-medium text-destructive"}>
              {ok
                ? t`The endpoint accepted the test event.`
                : t`The endpoint did not accept the test event.`}
            </p>
            <Facts>
              <Fact label={t`Response`}>
                {result.status_code !== null ? t`HTTP ${result.status_code}` : t`No response`}
              </Fact>
              <Fact label={t`Duration`}>
                <span className="tabular-nums">{t`${n(result.duration_ms)} ms`}</span>
              </Fact>
              <Fact label={t`Key version (kid)`}>
                <span className="tabular-nums">{n(result.secret_version)}</span>
              </Fact>
              {result.error_type !== null && (
                <Fact label={t`Reason`}>
                  {problemMessage(i18n, problemCodeFromType(result.error_type))}
                </Fact>
              )}
            </Facts>
          </div>
        )}
      </div>
    </RailGroup>
  );
}
