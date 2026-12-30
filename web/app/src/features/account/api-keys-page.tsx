// API keys (SPEC-0009 D16–D20, D56, D72; AC-15): account keys for the client
// API at `/account/api-keys` and application keys for the admin API at
// `/admin/api-keys`. A new key is shown once, from the create response only:
// never in the query cache, storage or a URL (T-B07, S-13). Creating and
// deleting need sudo; deleting ends what the key opened (D41, D72). A key may
// have the format of another panel, for tools made for it (SPEC-0016 D5).

import { Popover } from "@base-ui/react/popover";
import { type Permission, permissions } from "@halvo/permissions";
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ChevronDownIcon,
  CircleAlertIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  PlusIcon,
  Trash2Icon,
} from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { usePortalContainer } from "@/components/layout/portal-container";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { CopyButton } from "@/components/ui/copy-button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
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
import { AccountNav } from "@/features/account/account-nav";
import {
  Badge,
  changeFailureText,
  ListTime,
  QueryFrame,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import {
  type CompatLevels,
  compatScopes,
  compatUnmetNeeds,
  FORMAT_NAMES,
  type KeyFormat,
} from "@/features/account/api-key-compat";
import { CompatMatrix, KeyFormatField } from "@/features/account/api-key-compat-fields";
import { stackedLines } from "@/features/admin/admin-ui";
import { compatShown } from "@/features/admin-settings/settings-groups";
import { useSudo } from "@/features/auth/sudo";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import { permissionDescription, useGroupLabel } from "@/features/subusers/permission-matrix";
import { type RemovalFocus, useRemovalFocus } from "@/lib/action-focus";
import {
  ApiError,
  type ApiKey,
  type ApiKeyCreate,
  type ApiKeyCreated,
  api,
  unwrap,
} from "@/lib/api";
import {
  headingFocusClass,
  regionFocusClass,
  useDeferredHeadingFocus,
  useFocusReturn,
} from "@/lib/focus";
import { formatDateTime, getDisplayTimeZone } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useEditedFormGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

type Kind = "account" | "application";

/** D16, D56: limits the form checks before sending (the panel decides). */
export const API_KEY_DESCRIPTION_MAX = 191;
export const API_KEY_IPS_MAX = 50;
const IP_PATTERN = /^[0-9A-Fa-f:.]+(\/[0-9]{1,3})?$/;
const EXPIRY_DAYS = ["30", "90", "365", "never"] as const;
type Expiry = (typeof EXPIRY_DAYS)[number];

function keysQueryKey(kind: Kind) {
  return ["api-keys", kind] as const;
}

async function listKeys(kind: Kind, cursor: string | null) {
  const query = cursor === null ? {} : { cursor };
  return kind === "account"
    ? unwrap(api.GET("/api/client/account/api-keys", { params: { query } }))
    : unwrap(api.GET("/api/application/api-keys", { params: { query } }));
}

async function createKey(kind: Kind, body: ApiKeyCreate): Promise<ApiKeyCreated> {
  return kind === "account"
    ? unwrap(api.POST("/api/client/account/api-keys", { body }))
    : unwrap(api.POST("/api/application/api-keys", { body }));
}

async function deleteKey(kind: Kind, id: string): Promise<void> {
  const params = { path: { key_id: id } };
  if (kind === "account") {
    await unwrap(api.DELETE("/api/client/account/api-keys/{key_id}", { params }));
  } else {
    await unwrap(api.DELETE("/api/application/api-keys/{key_id}", { params }));
  }
}

/** The permissions a key of this kind may be limited to (catalog `grantable_to: api_key`). */
function scopeGroups(kind: Kind): { group: string; keys: Permission[] }[] {
  const scope = kind === "account" ? "server" : "admin";
  const groups = new Map<string, Permission[]>();
  for (const description of Object.values(permissions)) {
    if (description.scope !== scope || !description.grantableTo.includes("api_key")) continue;
    const keys = groups.get(description.group) ?? [];
    keys.push(description.key);
    groups.set(description.group, keys);
  }
  return [...groups].map(([group, keys]) => ({ group, keys }));
}

/** Group names of both scopes; the server groups come from the subuser matrix. */
function useScopeGroupLabel() {
  const { t } = useLingui();
  const serverGroup = useGroupLabel();
  return (group: string): string => {
    switch (group) {
      case "api_keys":
        return t`API keys`;
      case "audit":
        return t`Audit log`;
      case "backup_targets":
        return t`Backup targets`;
      case "database_hosts":
        return t`Database hosts`;
      case "eggs":
        return t`Eggs`;
      case "health":
        return t`Health`;
      case "logs":
        return t`Panel logs`;
      case "nodes":
        return t`Nodes`;
      case "roles":
        return t`Roles`;
      case "servers":
        return t`Servers`;
      case "users":
        return t`Users`;
      default:
        return serverGroup(group);
    }
  };
}

export function AccountApiKeysPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  return (
    <>
      <PageHeader title={t`API keys`} meta={user?.username} tabs={<AccountNav />} />
      <ApiKeysManager kind="account" canManage />
    </>
  );
}

export function ApplicationApiKeysPage() {
  const user = useCurrentUser();
  const canRead = canPerform(user, "admin.api_keys.read");
  return (
    <>
      {canRead ? (
        <ApiKeysManager kind="application" canManage={canPerform(user, "admin.api_keys.manage")} />
      ) : (
        <>
          <ApplicationKeysHeader />
          <Alert>
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>
              <Trans>You do not have permission to see application API keys.</Trans>
            </AlertDescription>
          </Alert>
        </>
      )}
    </>
  );
}

/** The admin page's one title; its list needs no second heading that repeats it. */
function ApplicationKeysHeader({ action }: { action?: ReactNode }) {
  const { t } = useLingui();
  return (
    <PageHeader
      title={t`Application API keys`}
      description={<Trans>Keys for scripts and integrations that use the admin API.</Trans>}
      info={
        <Trans>
          A key holds the admin permissions chosen at creation, as long as its creator still has
          them.
        </Trans>
      }
      action={action}
    />
  );
}

function ApiKeysManager({ kind, canManage }: { kind: Kind; canManage: boolean }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const keys = useInfiniteQuery({
    queryKey: keysQueryKey(kind),
    queryFn: ({ pageParam }) => listKeys(kind, pageParam),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.next_cursor,
  });
  const [creating, setCreating] = useState(false);
  // The new key: only here, gone with "Done" or when the page is left.
  const [created, setCreated] = useState<ApiKeyCreated | undefined>(undefined);
  const [removing, setRemoving] = useState<ApiKey | undefined>(undefined);
  // Kept after closing so the dialog does not flash empty during the exit animation.
  const [asked, setAsked] = useState<ApiKey | undefined>(undefined);
  const removingName = asked?.description ?? "";
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const all = keys.data?.pages.flatMap((page) => page.data) ?? [];
  const canCreate = canManage && !creating && created === undefined;
  // WCAG 2.4.3: after "I have stored the key" the focus goes to "New API key", else the heading.
  const newKeyRef = useRef<HTMLButtonElement>(null);
  const titleRef = useRef<HTMLElement>(null);
  const returnFocus = useFocusReturn();
  const removal = useRemovalFocus(newKeyRef, titleRef);

  async function askRemove(key: ApiKey) {
    setFailure(undefined);
    setNotice(undefined);
    try {
      if (await sudo.ensure()) {
        setAsked(key);
        setRemoving(key);
      }
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  const newKeyButton = (
    <Button ref={newKeyRef} onClick={() => setCreating(true)}>
      <PlusIcon aria-hidden="true" />
      <Trans>New API key</Trans>
    </Button>
  );

  // Its place is kept while the keys load, so that the list does not move down
  // afterwards; without any key the empty state holds the button.
  const headerAction =
    canCreate &&
    (keys.isPending ? <Skeleton className="h-10 w-36" /> : all.length > 0 && newKeyButton);

  return (
    <>
      {kind === "application" && <ApplicationKeysHeader action={headerAction} />}
      <div className="grid min-w-0 gap-5 min-[100rem]:grid-cols-[minmax(0,1fr)_18rem] min-[100rem]:items-start">
        <div className="flex min-w-0 flex-col gap-5">
          {created !== undefined && (
            <NewKeyPanel
              created={created}
              onDone={() => {
                setCreated(undefined);
                returnFocus(newKeyRef, titleRef);
              }}
            />
          )}
          {creating && created === undefined && (
            <CreateKeyForm
              kind={kind}
              onCancel={() => {
                setCreating(false);
                returnFocus(newKeyRef, titleRef);
              }}
              onCreated={async (key) => {
                setCreating(false);
                setCreated(key);
                await queryClient.invalidateQueries({ queryKey: keysQueryKey(kind) });
              }}
            />
          )}
          <section
            ref={titleRef}
            tabIndex={-1}
            aria-label={kind === "account" ? t`Your API keys` : t`Application API keys`}
            className={cn("flex min-w-0 flex-col gap-4", regionFocusClass)}
          >
            {kind === "account" && (
              <div className="flex flex-wrap items-end justify-between gap-x-6 gap-y-3">
                <div className="flex min-w-0 flex-1 basis-80 flex-col gap-1">
                  <h2 className="text-section break-words">{t`Your API keys`}</h2>
                  <p className="max-w-prose text-sm break-words text-muted-foreground">
                    <Trans>
                      A key acts as you in the client API, with your server permissions or fewer. It
                      never reaches the admin API.
                    </Trans>
                  </p>
                </div>
                {headerAction && <div className="shrink-0">{headerAction}</div>}
              </div>
            )}
            {failure !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {failure}
              </p>
            )}
            <p role="status" className="text-sm break-words empty:sr-only">
              {notice ?? ""}
            </p>
            {keys.isPending ? (
              <KeysTableSkeleton label={t`Loading API keys…`} />
            ) : (
              <QueryFrame
                query={keys}
                loadingLabel={t`Loading API keys…`}
                errorTitle={t`The API keys could not be loaded`}
              >
                {() =>
                  all.length === 0 ? (
                    <EmptyState
                      icon={<KeyRoundIcon />}
                      titleAs={kind === "account" ? "h3" : "h2"}
                      title={t`There are no API keys yet.`}
                      description={
                        kind === "account" ? (
                          <Trans>
                            Create a key for a script or tool that works with your servers, for
                            example a deploy pipeline or a Discord bot. You see the key once, right
                            after creating it.
                          </Trans>
                        ) : (
                          <Trans>
                            Create a key for an integration that manages the panel, for example
                            billing or monitoring. You see the key once, right after creating it.
                          </Trans>
                        )
                      }
                      action={canCreate ? newKeyButton : undefined}
                    />
                  ) : (
                    <div className="flex min-w-0 flex-col gap-3">
                      <KeysTable
                        keys={all}
                        canManage={canManage}
                        removal={removal}
                        onRemove={(key) => void askRemove(key)}
                      />
                      {keys.hasNextPage && (
                        <LoadMoreButton
                          pending={keys.isFetchingNextPage}
                          onLoad={keys.fetchNextPage}
                        >
                          <Trans>Load more keys</Trans>
                        </LoadMoreButton>
                      )}
                    </div>
                  )
                }
              </QueryFrame>
            )}
          </section>
        </div>
        <UsageRail kind={kind} />
        <SudoConfirmDialog
          open={removing !== undefined}
          onOpenChange={(open) => {
            if (!open) setRemoving(undefined);
          }}
          title={t`Delete the API key “${removingName}”?`}
          description={
            <>
              {asked !== undefined && (
                // Two keys may carry the same description; the identifier tells them apart.
                <p translate="no" className="font-mono break-all text-foreground">
                  {keyIdentifier(asked)}
                </p>
              )}
              <p>
                <Trans>
                  Scripts that use the key stop working at once. For your security every other
                  session of your account must sign in again, and running consoles, file transfers
                  and SFTP connections end.
                </Trans>
              </p>
            </>
          }
          confirmLabel={t`Delete key`}
          pendingLabel={t`Deleting…`}
          finalFocus={removal.finalFocus}
          onConfirm={async () => {
            if (removing === undefined) return;
            await deleteKey(kind, removing.id);
            removal.removed(removing.id);
            setNotice(t`The API key “${removing.description}” was deleted.`);
            await queryClient.invalidateQueries({ queryKey: keysQueryKey(kind) });
          }}
        />
      </div>
    </>
  );
}

/** The public start of a key (SPEC-0016 D5). */
function keyIdentifier(key: Pick<ApiKey, "kind" | "prefix" | "identifier">): string {
  const native = `halvo_${key.kind === "account" ? "k" : "a"}_${key.prefix}`;
  return `${key.identifier ?? native}…`;
}

const DAY = 86_400_000;
/** An expiry closer than this gets a warning mark (P-04). */
const EXPIRY_WARNING_DAYS = 14;

/** "vor 3 Tagen", "in 9 Tagen": the distance from `now`, in the largest whole unit. */
export function relativeTo(iso: string, now: number, locale: string): string {
  const diff = Date.parse(iso) - now;
  const abs = Math.abs(diff);
  const format = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  const units: [Intl.RelativeTimeFormatUnit, number][] = [
    ["year", 365 * DAY],
    ["month", 30 * DAY],
    ["day", DAY],
    ["hour", 3_600_000],
    ["minute", 60_000],
  ];
  for (const [unit, size] of units) {
    // Rounded: an expiry 4.9 days away reads "in 5 days", like a calendar would.
    if (abs >= size) return format.format(Math.round(diff / size), unit);
  }
  return format.format(0, "minute");
}

/** A day in the account's time zone, without the time. */
function formatDay(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const timeZone = getDisplayTimeZone();
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}

// Below 48 rem of container width a key is two or three lines of text.
const stack = stackedLines;

function KeysTable({
  keys,
  canManage,
  removal,
  onRemove,
}: {
  keys: ApiKey[];
  canManage: boolean;
  removal: RemovalFocus;
  onRemove: (key: ApiKey) => void;
}) {
  const { t } = useLingui();
  const captionId = useId();
  // One clock for every row of a render, so neighbouring rows agree.
  const now = Date.now();
  return (
    <div className="@container/rows min-w-0">
      <TableFrame role="region" aria-labelledby={captionId} tabIndex={0}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`API keys`}
          </TableCaption>
          <TableHeader className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col">{t`Identifier`}</TableHead>
              <TableHead scope="col">{t`Permissions`}</TableHead>
              <TableHead scope="col">{t`Addresses`}</TableHead>
              <TableHead scope="col">{t`Last used`}</TableHead>
              <TableHead scope="col">{t`Expires`}</TableHead>
              {canManage && (
                <TableHead scope="col">
                  <span className="sr-only">{t`Actions`}</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {keys.map((key) => (
              <KeyRow
                key={key.id}
                apiKey={key}
                now={now}
                canManage={canManage}
                removal={removal}
                onRemove={() => onRemove(key)}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function KeyRow({
  apiKey,
  now,
  canManage,
  removal,
  onRemove,
}: {
  apiKey: ApiKey;
  now: number;
  canManage: boolean;
  removal: RemovalFocus;
  onRemove: () => void;
}) {
  const { t, i18n } = useLingui();
  const expiresAt = apiKey.expires_at === null ? undefined : Date.parse(apiKey.expires_at);
  const expired = expiresAt !== undefined && expiresAt <= now;
  const expiringSoon =
    expiresAt !== undefined && !expired && expiresAt - now < EXPIRY_WARNING_DAYS * DAY;
  const description = apiKey.description === "" ? t`(no description)` : apiKey.description;
  const identifier = keyIdentifier(apiKey);
  // In a narrow table it breaks after the part that every such key has.
  const identifierStart = identifier.lastIndexOf("_") + 1;
  const muted = "text-muted-foreground";
  return (
    <TableRow data-api-key={apiKey.id} className={stack.row}>
      <TableHead
        scope="row"
        className={cn(
          stack.cell,
          stack.name,
          canManage && stack.besideOne,
          "max-w-60 min-w-36 @4xl/rows:min-w-44 py-3 text-sm font-normal whitespace-normal hyphens-manual text-foreground",
        )}
      >
        {/* The name, then the creation day as a quieter fact. */}
        <span className="block font-medium break-words">{description}</span>
        <span className="mt-1 block text-xs text-muted-foreground">
          {t`Created`}{" "}
          <time dateTime={apiKey.created_at}>{formatDay(apiKey.created_at, i18n.locale)}</time>
        </span>
      </TableHead>
      <TableCell data-label={t`Identifier`} className={cn(stack.cell, stack.named)}>
        <span
          translate="no"
          className="flex flex-col gap-0.5 @max-3xl/rows:inline-flex @max-3xl/rows:flex-row @max-3xl/rows:flex-wrap @max-3xl/rows:items-baseline @max-3xl/rows:gap-x-2"
        >
          <span className="font-mono text-xs wrap-normal">
            {identifier.slice(0, identifierStart)}
            <wbr className="@4xl/rows:hidden" />
            {identifier.slice(identifierStart)}
          </span>
          {apiKey.format !== undefined && apiKey.format !== "halvo" && (
            <span className={cn("text-xs", muted)}>{FORMAT_NAMES[apiKey.format]}</span>
          )}
        </span>
      </TableCell>
      <TableCell className={cn(stack.cell, "min-w-32 hyphens-manual")}>
        <ScopeSummary apiKey={apiKey} />
      </TableCell>
      <TableCell className={cn(stack.cell, "hyphens-manual")}>
        <AddressSummary ips={apiKey.allowed_ips} name={description} />
      </TableCell>
      <TableCell
        data-label={t`Last used`}
        // Where the columns get tight, the time goes below the date.
        className={cn(stack.cell, stack.named, "min-w-30 whitespace-normal")}
      >
        {apiKey.last_used_at === null ? (
          <span className={muted}>{t`Never`}</span>
        ) : (
          <span className="flex flex-col gap-0.5 @max-3xl/rows:inline-flex @max-3xl/rows:flex-row @max-3xl/rows:flex-wrap @max-3xl/rows:items-baseline @max-3xl/rows:gap-x-2">
            <ListTime at={apiKey.last_used_at} />
            {apiKey.last_used_ip !== null && (
              <span translate="no" className={cn("text-xs tabular-nums", muted)}>
                {apiKey.last_used_ip}
              </span>
            )}
          </span>
        )}
      </TableCell>
      <TableCell
        data-label={t`Expires`}
        className={cn(stack.cell, stack.named, "whitespace-nowrap")}
      >
        {apiKey.expires_at === null ? (
          <span className={muted}>{t`Never`}</span>
        ) : (
          <span className="flex flex-col items-start gap-0.5 @max-3xl/rows:inline-flex @max-3xl/rows:flex-row @max-3xl/rows:flex-wrap @max-3xl/rows:items-center @max-3xl/rows:gap-x-2">
            <time
              dateTime={apiKey.expires_at}
              title={formatDateTime(apiKey.expires_at, i18n.locale)}
            >
              {formatDay(apiKey.expires_at, i18n.locale)}
            </time>
            {expired ? (
              <Badge tone="danger">{t`Expired`}</Badge>
            ) : expiringSoon ? (
              // The column names what the date means; the mark says it is close.
              <Badge tone="warning">{relativeTo(apiKey.expires_at, now, i18n.locale)}</Badge>
            ) : null}
          </span>
        )}
      </TableCell>
      {canManage && (
        <TableCell className={cn(stack.cell, stack.actions)}>
          <span className="flex justify-end">
            <Button
              {...removal.control(apiKey.id)}
              variant="ghost"
              aria-label={t`Delete API key ${description}`}
              className="size-10 px-0 text-muted-foreground hover:text-destructive"
              onClick={onRemove}
            >
              <Trash2Icon aria-hidden="true" />
            </Button>
          </span>
        </TableCell>
      )}
    </TableRow>
  );
}

const popupClass =
  "flex max-h-(--available-height) w-[min(22rem,calc(100vw-2rem))] flex-col gap-3 overflow-y-auto overscroll-contain rounded-xl border border-border-strong bg-popover p-4 text-sm text-popover-foreground shadow-md outline-none data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 motion-reduce:animate-none";
const summaryTriggerClass =
  "inline-flex min-h-6 max-w-full items-center gap-1 rounded-sm text-start pointer-coarse:min-h-11 font-medium whitespace-nowrap text-foreground underline decoration-dotted decoration-1 underline-offset-4 outline-none hover:decoration-solid focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/** A short summary that opens the full list in a popover (keyboard: Enter/Space, Escape). */
function ListPopover({
  label,
  title,
  children,
}: {
  label: string;
  title: string;
  children: ReactNode;
}) {
  const container = usePortalContainer();
  return (
    <Popover.Root>
      <Popover.Trigger className={summaryTriggerClass}>
        {label}
        <ChevronDownIcon aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
      </Popover.Trigger>
      <Popover.Portal container={container}>
        <Popover.Positioner
          className="isolate z-50 outline-none"
          align="start"
          sideOffset={6}
          collisionPadding={16}
        >
          <Popover.Popup className={popupClass}>
            <Popover.Title className="text-sm font-semibold break-words">{title}</Popover.Title>
            {children}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  );
}

/** "Alle Serverberechtigungen" or "2 Berechtigungen" with the list in a popover (P-04). */
function ScopeSummary({ apiKey }: { apiKey: ApiKey }) {
  const { t, i18n } = useLingui();
  const groupLabel = useScopeGroupLabel();
  const scopes = apiKey.scopes;
  if (scopes === undefined) return <span>{t`All server permissions`}</span>;
  if (scopes.length === 0) return <span className="text-muted-foreground">{t`None`}</span>;
  const label = scopes.length === 1 ? t`1 permission` : t`${scopes.length} permissions`;
  const description = apiKey.description === "" ? t`(no description)` : apiKey.description;
  // Grouped like the create form, in catalog order.
  const groups = new Map<string, string[]>();
  for (const scope of scopes) {
    const known = Object.hasOwn(permissions, scope) ? permissions[scope as Permission] : undefined;
    const group = known?.group ?? "";
    const list = groups.get(group) ?? [];
    list.push(known !== undefined ? permissionDescription(known.key, i18n.locale) : scope);
    groups.set(group, list);
  }
  return (
    <ListPopover label={label} title={t`Permissions of “${description}”`}>
      <div className="flex flex-col gap-3">
        {[...groups].map(([group, entries]) => (
          <div key={group} className="flex flex-col gap-1">
            {group !== "" && (
              <p className="text-xs font-medium text-muted-foreground">{groupLabel(group)}</p>
            )}
            <ul className="flex flex-col gap-1">
              {entries.map((entry) => (
                <li key={entry} className="break-words">
                  {entry}
                </li>
              ))}
            </ul>
          </div>
        ))}
      </div>
    </ListPopover>
  );
}

/** Any address, up to two addresses inline, or a count with the list in a popover. */
function AddressSummary({ ips, name }: { ips: readonly string[]; name: string }) {
  const { t } = useLingui();
  if (ips.length === 0) {
    return <span className="whitespace-nowrap text-muted-foreground">{t`Any address`}</span>;
  }
  if (ips.length <= 2) {
    return (
      <span className="flex flex-col gap-0.5">
        {ips.map((ip) => (
          <span key={ip} translate="no" className="whitespace-nowrap tabular-nums">
            {ip}
          </span>
        ))}
      </span>
    );
  }
  return (
    <ListPopover label={t`${ips.length} addresses`} title={t`Allowed addresses of “${name}”`}>
      <ul className="flex flex-col gap-1">
        {ips.map((ip) => (
          <li key={ip} translate="no" className="break-all tabular-nums">
            {ip}
          </li>
        ))}
      </ul>
    </ListPopover>
  );
}

/** The table while the first page loads: the frame and three rows of bars. */
function KeysTableSkeleton({ label }: { label: string }) {
  return (
    <div aria-busy="true" className="min-w-0 overflow-hidden rounded-xl border bg-card">
      <p role="status" className="sr-only">
        {label}
      </p>
      <div className="flex gap-6 border-b px-3 py-2.5">
        <Skeleton className="h-3 w-24" />
        <Skeleton className="h-3 w-16" />
        <Skeleton className="hidden h-3 w-20 sm:block" />
        <Skeleton className="hidden h-3 w-20 md:block" />
      </div>
      {[0, 1, 2].map((row) => (
        <div key={row} className="flex items-center gap-6 border-b px-3 py-3.5 last:border-b-0">
          <Skeleton className="h-4 w-40" />
          <Skeleton className="h-3.5 w-28" />
          <Skeleton className="hidden h-3.5 w-24 sm:block" />
          <Skeleton className="hidden h-3.5 w-20 md:block" />
        </div>
      ))}
    </div>
  );
}

/**
 * The right rail (P-04): how to send the key, with this panel's address. The
 * documentation link comes from the admin dashboard's help links, which only
 * admins can read; other people see the example without it.
 */
function UsageRail({ kind }: { kind: Kind }) {
  const { t } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const mayReadDashboard = kind === "application" || user?.root_admin === true;
  const dashboard = useQuery({
    queryKey: ["admin", "dashboard"] as const,
    queryFn: () => unwrap(api.GET("/api/application/dashboard")),
    enabled: mayReadDashboard,
    retry: false,
  });
  const docs = dashboard.data?.help_links.find(
    (link) => link.label_key === "dashboard.help.documentation",
  );
  const docsHref = docs !== undefined ? safeHref(docs.url) : undefined;
  const prefix = kind === "account" ? "halvo_k_" : "halvo_a_";
  const path = kind === "account" ? "/api/client/servers" : "/api/application/servers";
  const example = `curl \\\n  -H "Authorization: Bearer ${prefix}…" \\\n  ${window.location.origin}${path}`;
  return (
    <aside aria-labelledby={`${id}-title`} className="min-w-0">
      <Card className="min-w-0">
        <CardHeader>
          <CardTitle>
            <h2 id={`${id}-title`} className="text-section break-words">
              {t`How to use the key`}
            </h2>
          </CardTitle>
          <CardDescription className="break-words hyphens-manual">
            {kind === "account" ? (
              <Trans>
                Send the key in the Authorization header of every request to the client API. This
                example lists the servers the key may see.
              </Trans>
            ) : (
              <Trans>
                Send the key in the Authorization header of every request to the admin API. This
                example lists the servers, if the key holds that permission.
              </Trans>
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex min-w-0 flex-col gap-4">
          <pre
            translate="no"
            className="rounded-lg border bg-subtle px-3 py-2.5 font-mono text-xs leading-relaxed whitespace-pre-wrap break-words"
          >
            <code>{example}</code>
          </pre>
          <ul className="flex flex-col gap-2 text-sm hyphens-manual text-muted-foreground">
            <li className="break-words">
              <Trans>Store the key like a password, for example in a secret of your CI.</Trans>
            </li>
            <li className="break-words">
              <Trans>
                A request from an address outside the allowed list is refused, as is an expired key.
              </Trans>
            </li>
            {compatShown() && (
              <li className="break-words">
                <Trans>
                  A key in the format of Pterodactyl or Pelican works only in tools for that panel.
                  Enter{" "}
                  <span translate="no" className="break-all text-foreground">
                    {window.location.origin}
                  </span>{" "}
                  there as the address of the panel.
                </Trans>
              </li>
            )}
          </ul>
          <Link
            to="/api-docs"
            search={kind === "application" ? { api: "application" } : {}}
            className="inline-flex min-h-6 max-w-full items-center self-start rounded-sm text-sm pointer-coarse:-mb-3 pointer-coarse:min-h-11 font-medium break-words text-primary hover:underline hover:underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
          >
            <Trans>All requests of the API</Trans>
          </Link>
          {docsHref !== undefined && (
            <a
              href={docsHref}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex min-h-6 max-w-full items-center gap-1.5 self-start rounded-sm text-sm pointer-coarse:-mb-3 pointer-coarse:min-h-11 font-medium break-words text-primary hover:underline hover:underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
            >
              <Trans>Documentation</Trans>
              <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
              <span className="sr-only">{t`(opens in a new tab)`}</span>
            </a>
          )}
        </CardContent>
      </Card>
    </aside>
  );
}

/** Only http(s) links leave the panel (T-B07). */
function safeHref(url: string): string | undefined {
  try {
    const parsed = new URL(url);
    return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.href : undefined;
  } catch {
    return undefined;
  }
}

interface FormErrors {
  description?: string;
  format?: string;
  allowed_ips?: string;
  scopes?: string;
}

const FORM_FIELDS = ["description", "format", "allowed_ips", "scopes"] as const;

function CreateKeyForm({
  kind,
  onCancel,
  onCreated,
}: {
  kind: Kind;
  onCancel: () => void;
  onCreated: (key: ApiKeyCreated) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const groupLabel = useScopeGroupLabel();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [limited, setLimited] = useState(kind === "application");
  const [scopes, setScopes] = useState<ReadonlySet<Permission>>(new Set());
  const [format, setFormat] = useState<KeyFormat>("halvo");
  const [levels, setLevels] = useState<CompatLevels>({});
  // An application key for another panel gets its permissions by that panel's resources.
  const matrixFormat = kind === "application" && format !== "halvo" ? format : undefined;
  const [errors, setErrors] = useState<FormErrors>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const guard = useEditedFormGuard(pending);
  const groups = scopeGroups(kind);

  useEffect(() => {
    headingRef.current?.focus();
  }, []);

  function focusField(name: keyof FormErrors) {
    document.getElementById(`${id}-${name}`)?.focus();
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const description = String(data.get("description") ?? "").trim();
    const ips = String(data.get("allowed_ips") ?? "")
      .split(/[\s,]+/)
      .filter((value) => value !== "");
    const expiry = String(data.get("expiry") ?? "365") as Expiry;
    const found: FormErrors = {};
    if ([...description].length > API_KEY_DESCRIPTION_MAX || description.includes("\u0000")) {
      found.description = t`Use at most ${API_KEY_DESCRIPTION_MAX} characters.`;
    } else if (description === "") {
      found.description = t`Describe what the key is for.`;
    }
    if (ips.length > API_KEY_IPS_MAX) {
      found.allowed_ips = t`Enter at most ${API_KEY_IPS_MAX} addresses.`;
    } else {
      const wrong = ips.find((value) => !IP_PATTERN.test(value));
      if (wrong !== undefined) found.allowed_ips = t`“${wrong}” is not an IP address or range.`;
    }
    const chosen = matrixFormat === undefined ? [...scopes] : compatScopes(matrixFormat, levels);
    if (limited && chosen.length === 0) {
      found.scopes = t`Choose at least one permission.`;
    } else if (matrixFormat !== undefined && compatUnmetNeeds(matrixFormat, levels).length > 0) {
      // Databases of servers are the only resource with such a need.
      found.scopes = t`For the databases of servers, also choose at least “Read” for the servers.`;
    }
    setErrors(found);
    setFailure(undefined);
    const first = FORM_FIELDS.find((name) => found[name] !== undefined);
    if (first !== undefined) return focusField(first);

    const body: ApiKeyCreate = {
      description,
      allowed_ips: ips,
      expires_at:
        expiry === "never"
          ? null
          : new Date(Date.now() + Number(expiry) * 86_400_000).toISOString(),
      ...(format === "halvo" ? {} : { format }),
      ...(limited ? { scopes: chosen } : {}),
    };
    setPending(true);
    try {
      const key = await sudo.run(() => createKey(kind, body));
      await onCreated(key);
    } catch (error) {
      if (error instanceof ApiError && error.code === "validation_failed") {
        const pointerErrors: FormErrors = {};
        for (const field of error.fieldErrors) {
          if (field.pointer.startsWith("/allowed_ips")) {
            pointerErrors.allowed_ips = t`The panel did not accept an address. Check the list.`;
          } else if (field.pointer.startsWith("/scopes")) {
            pointerErrors.scopes = t`The panel did not accept the permissions.`;
          } else if (field.pointer === "/format") {
            pointerErrors.format = t`The panel did not accept the format of the key.`;
          } else if (field.pointer === "/description") {
            pointerErrors.description = t`The panel did not accept the description.`;
          }
        }
        setErrors(pointerErrors);
        const field = FORM_FIELDS.find((name) => pointerErrors[name] !== undefined);
        if (field !== undefined) focusField(field);
        else setFailure(changeFailureText(i18n, error));
      } else {
        setFailure(changeFailureText(i18n, error));
      }
    } finally {
      setPending(false);
    }
  }

  const described = (name: keyof FormErrors, hint = false) =>
    [hint ? `${id}-${name}-hint` : "", errors[name] !== undefined ? `${id}-${name}-error` : ""]
      .filter(Boolean)
      .join(" ") || undefined;
  const errorText = (name: keyof FormErrors) =>
    errors[name] !== undefined && (
      <p id={`${id}-${name}-error`} className="text-sm break-words text-destructive">
        {errors[name]}
      </p>
    );

  return (
    <section
      aria-labelledby={`${id}-heading`}
      className="flex max-w-3xl min-w-0 flex-col gap-4 rounded-xl border bg-card p-4 sm:px-[1.4375rem] sm:py-5"
    >
      <h2
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("text-section", headingFocusClass)}
      >
        {kind === "account" ? t`New API key` : t`New application API key`}
      </h2>
      <form
        noValidate
        {...guard}
        onSubmit={(event) => void handleSubmit(event)}
        className="flex min-w-0 flex-col gap-5"
      >
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-description`}>{t`Description`}</Label>
          <Input
            id={`${id}-description`}
            name="description"
            maxLength={API_KEY_DESCRIPTION_MAX}
            autoComplete="off"
            className="h-10"
            aria-invalid={errors.description !== undefined}
            aria-describedby={described("description")}
          />
          {errorText("description")}
        </div>
        {compatShown() && (
          <KeyFormatField
            id={`${id}-format`}
            value={format}
            onChange={(next) => {
              setFormat(next);
              setErrors({});
            }}
            describedBy={described("format")}
            error={errorText("format")}
          />
        )}
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-expiry`}>{t`Expires`}</Label>
          <select id={`${id}-expiry`} name="expiry" defaultValue="365" className={selectClass}>
            <option value="30">{t`In 30 days`}</option>
            <option value="90">{t`In 90 days`}</option>
            <option value="365">{t`In 1 year`}</option>
            <option value="never">{t`Never`}</option>
          </select>
        </div>
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-allowed_ips`}>{t`Allowed addresses (optional)`}</Label>
          <textarea
            id={`${id}-allowed_ips`}
            name="allowed_ips"
            rows={3}
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className={cn(textareaClass, "font-mono")}
            aria-invalid={errors.allowed_ips !== undefined}
            aria-describedby={described("allowed_ips", true)}
          />
          <p id={`${id}-allowed_ips-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              One IPv4 or IPv6 address or range per line, for example 203.0.113.7 or 2001:db8::/48.
              Empty: any address.
            </Trans>
          </p>
          {errorText("allowed_ips")}
        </div>
        <fieldset
          id={`${id}-scopes`}
          tabIndex={-1}
          className="flex min-w-0 flex-col gap-3"
          aria-describedby={described("scopes")}
        >
          <legend className="mb-1 text-sm font-medium">{t`Permissions`}</legend>
          {kind === "account" && (
            <div className="flex flex-col gap-1">
              <Label
                htmlFor={`${id}-all`}
                className="min-h-6 w-fit cursor-pointer leading-snug font-normal"
              >
                <input
                  id={`${id}-all`}
                  type="radio"
                  name="scope-mode"
                  className={checkboxClass}
                  checked={!limited}
                  onChange={() => setLimited(false)}
                />
                <Trans>All of my server permissions</Trans>
              </Label>
              <Label
                htmlFor={`${id}-limited`}
                className="min-h-6 w-fit cursor-pointer leading-snug font-normal"
              >
                <input
                  id={`${id}-limited`}
                  type="radio"
                  name="scope-mode"
                  className={checkboxClass}
                  checked={limited}
                  onChange={() => setLimited(true)}
                />
                <Trans>Only the permissions chosen below</Trans>
              </Label>
            </div>
          )}
          {kind === "application" && (
            <p className="text-sm break-words text-muted-foreground">
              <Trans>Only permissions you hold yourself can be given.</Trans>
            </p>
          )}
          {matrixFormat !== undefined && (
            <CompatMatrix
              id={`${id}-resource`}
              format={matrixFormat}
              levels={levels}
              onChange={setLevels}
            />
          )}
          {limited && matrixFormat === undefined && (
            <div className="flex min-w-0 flex-col gap-4">
              {groups.map(({ group, keys }) => (
                <fieldset key={group} className="flex min-w-0 flex-col gap-1">
                  <legend className="text-sm font-medium text-muted-foreground">
                    {groupLabel(group)}
                  </legend>
                  {keys.map((key) => (
                    <Label
                      key={key}
                      htmlFor={`${id}-scope-${key}`}
                      className="min-h-6 w-fit cursor-pointer leading-snug font-normal break-words"
                    >
                      <input
                        id={`${id}-scope-${key}`}
                        type="checkbox"
                        className={checkboxClass}
                        checked={scopes.has(key)}
                        onChange={(event) => {
                          const next = new Set(scopes);
                          if (event.currentTarget.checked) next.add(key);
                          else next.delete(key);
                          setScopes(next);
                        }}
                      />
                      {permissionDescription(key, i18n.locale)}
                    </Label>
                  ))}
                </fieldset>
              ))}
            </div>
          )}
          {errorText("scopes")}
        </fieldset>
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
        <div className="flex flex-wrap gap-2">
          <Button type="submit" aria-busy={pending} aria-disabled={pending}>
            {pending ? t`Creating…` : t`Create key`}
          </Button>
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              // Like ConfirmDialog: the form stays while the request runs, and so does its error.
              if (!pending) onCancel();
            }}
          >
            <Trans>Cancel</Trans>
          </Button>
        </div>
      </form>
    </section>
  );
}

/** The new key, shown once (D16). Copy or select it; "Done" drops it from memory. */
function NewKeyPanel({ created, onDone }: { created: ApiKeyCreated; onDone: () => void }) {
  const { t } = useLingui();
  const id = useId();
  const panelRef = useRef<HTMLElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  useDeferredHeadingFocus(headingRef, panelRef);
  const format = created.format ?? "halvo";
  const panel = format === "halvo" ? undefined : FORMAT_NAMES[format];

  return (
    <section
      ref={panelRef}
      aria-labelledby={`${id}-heading`}
      className="flex max-w-3xl min-w-0 flex-col gap-4 rounded-xl border border-warning-solid/50 bg-warning-soft p-4 sm:p-5"
      data-secret-panel=""
    >
      <h2
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("flex items-center gap-2 text-section", headingFocusClass)}
      >
        <KeyRoundIcon aria-hidden="true" className="size-5 shrink-0" />
        {t`Your new API key`}
      </h2>
      <p className="text-sm break-words">
        <Trans>
          Copy the key now and store it safely. It is shown only this once; the panel keeps only a
          fingerprint of it.
        </Trans>
      </p>
      <div className="flex min-w-0 flex-col gap-1.5">
        <Label htmlFor={`${id}-key`}>{t`API key “${created.description}”`}</Label>
        <div className="flex min-w-0 flex-col gap-2 sm:flex-row">
          <Input
            ref={inputRef}
            id={`${id}-key`}
            readOnly
            value={created.key}
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className="h-10 min-w-0 font-mono"
            onFocus={(event) => event.currentTarget.select()}
          />
          <CopyButton
            value={created.key}
            className="shrink-0"
            onFailed={() => inputRef.current?.select()}
          />
        </div>
      </div>
      {panel !== undefined && (
        <p className="text-sm break-words">
          <Trans>
            Enter it in your tool for {panel}, with{" "}
            <span translate="no" className="font-medium break-all">
              {window.location.origin}
            </span>{" "}
            as the address of the panel.
          </Trans>
        </p>
      )}
      <Button
        size="wrap"
        type="button"
        className="max-w-full self-start text-start"
        onClick={onDone}
      >
        <Trans>I have stored the key</Trans>
      </Button>
    </section>
  );
}
