// `/servers/$serverId/subusers` (SPEC-0005 § Behavior 4, P-UI-10, AC-34): the
// list, the invite by email with the permission matrix, editing, removing and
// leaving. Emails are rendered as text (T-B07). The membership ID is opaque
// (D52); the caller's own row is `Server.subuser_id` and is read-only (D16).
// Page audit P-03 (TASK-0294): a table with initials, area chips instead of a
// key count, and the invite/edit dialogs start from presets.

import type { Permission } from "@halvo/permissions";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronRightIcon, LogOutIcon, PencilIcon, Trash2Icon, UserPlusIcon } from "lucide-react";
import { type FormEvent, type ReactNode, type RefObject, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import {
  stackedTable as stack,
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { revealFocused } from "@/features/backups/sheet-focus";
import { Pill } from "@/features/resources/resource-ui";
import { SectionHead } from "@/features/servers/section-head";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import {
  IMPLICIT_PERMISSION,
  KeyList,
  permissionDescription,
  useGroupLabel,
} from "@/features/subusers/permission-matrix";
import { PermissionPicker } from "@/features/subusers/permission-picker";
import { grantableAreas, PermissionChips } from "@/features/subusers/permission-summary";
import {
  type FocusTarget,
  type RemovalFocus,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, type Server, type Subuser, unwrap } from "@/lib/api";
import { failureText, idempotencyKey } from "@/lib/form-errors";
import { formatDateTime, getDisplayTimeZone } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export const subuserKeys = {
  server: (serverId: string) => [...serverKeys.detail(serverId), "subusers"] as const,
};

export function SubusersPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <ServerSubusers server={server} />}</ServerFrame>
  );
}

function ServerSubusers({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const canRead = canPerform(user, "server.subusers.read", server);
  const query = useQuery({
    queryKey: subuserKeys.server(server.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/subusers", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canRead,
    retry: false,
  });

  // D43: refetch the server after every change, so effective_permissions is current.
  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }

  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const inviteRef = useRef<HTMLButtonElement>(null);
  const ownId = server.subuser_id ?? null;
  const total = query.data?.data.length;
  let body: ReactNode;
  if (!canRead) {
    body = (
      <p className="text-sm text-muted-foreground">
        <Trans>You do not have permission to see the other subusers of this server.</Trans>
      </p>
    );
  } else if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col divide-y rounded-xl border bg-card">
        <p role="status" className="sr-only">
          {t`Loading the subusers…`}
        </p>
        {[0, 1, 2].map((row) => (
          <div key={row} className="flex items-center gap-3 px-4 py-3.5">
            <Skeleton className="size-9 shrink-0 rounded-full" />
            <div className="flex min-w-0 flex-1 flex-col gap-2">
              <Skeleton className="h-4 w-64 max-w-full" />
              <Skeleton className="h-3 w-40 max-w-full" />
            </div>
          </div>
        ))}
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        title={<Trans>The subusers could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else if (query.data.data.length === 0) {
    body = (
      <EmptyState
        data-empty="subusers"
        vignette="subusers"
        titleAs="h3"
        title={<Trans>No one else has access to this server yet.</Trans>}
        description={
          <Trans>
            Invite people who help you run the server, for example to watch the console or take
            backups. Each gets only the permissions you choose.
          </Trans>
        }
      />
    );
  } else {
    body = (
      <SubuserTable
        server={server}
        subusers={query.data.data}
        ownId={ownId}
        onChanged={refresh}
        inviteRef={inviteRef}
        headingRef={headingRef}
      />
    );
  }

  return (
    <div className="flex flex-col gap-6">
      {ownId !== null && <OwnMembership server={server} subuserId={ownId} />}
      <section aria-labelledby={headingId} className="flex flex-col gap-4">
        {/* TASK-0306 (density rule 2): heading, count and the explanation
            behind an info button share one row. */}
        <SectionHead
          id={headingId}
          headingRef={headingRef}
          title={t`Subusers`}
          count={
            total !== undefined && (
              <span className="text-sm text-muted-foreground tabular-nums">{t`${total} of 50`}</span>
            )
          }
          aboutLabel={t`About subusers`}
          about={
            canPerform(user, "server.subusers.create", server) ? (
              <Trans>
                Subusers work on this server with the permissions you give them. The chips show what
                each person may do. A server can have up to 50 subusers.
              </Trans>
            ) : undefined
          }
          action={
            canPerform(user, "server.subusers.create", server) && (
              <InviteDialog server={server} onChanged={refresh} triggerRef={inviteRef} />
            )
          }
        />
        {body}
      </section>
    </div>
  );
}

/** A subuser's own membership: read-only, with "leave" (D16: no permission needed). */
function OwnMembership({ server, subuserId }: { server: Server; subuserId: string }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const headingId = useId();
  const held = (server.effective_permissions ?? []).filter((key) => key !== IMPLICIT_PERMISSION);
  const suspendedId = useId();
  // D30: a suspended server is read-only for everyone but root admins, leaving included.
  const suspended = server.suspended === true;

  async function leave(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/subusers/{subuser_id}", {
          params: { path: { server_id: server.id, subuser_id: subuserId } },
        }),
      );
      queryClient.removeQueries({ queryKey: serverKeys.detail(server.id) });
      await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
      await navigate({ to: "/servers" });
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`You could not leave the server. Try again.`);
    }
  }

  return (
    <Card role="region" aria-labelledby={headingId}>
      <CardHeader>
        <CardTitle>
          <h2 id={headingId} className="text-section">
            {t`Your access`}
          </h2>
        </CardTitle>
      </CardHeader>
      <CardContent className="grid gap-x-8 gap-y-5 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <div className="flex min-w-0 flex-col gap-3">
          <p className="max-w-prose text-sm text-muted-foreground">
            <Trans>
              You are a subuser of this server and may do the following. You cannot change your
              permissions yourself: if something is missing, ask the owner of the server.
            </Trans>
          </p>
          <PermissionChips keys={held} />
          <OwnPermissionList held={held} />
        </div>
        <div className="flex min-w-0 flex-col items-start gap-2 lg:border-l lg:ps-8">
          <p className="text-sm text-muted-foreground">
            <Trans>
              Leaving ends your access at once. Only the owner or a subuser with permission can add
              you again.
            </Trans>
          </p>
          <ConfirmDialog
            trigger={
              <>
                <LogOutIcon aria-hidden="true" />
                <Trans>Leave this server</Trans>
              </>
            }
            triggerDisabled={suspended}
            triggerDescribedBy={suspended ? suspendedId : undefined}
            title={t`Leave ${server.name}?`}
            description={
              <Trans>
                You lose access at once and open consoles, file and SFTP sessions end. Only the
                owner or another subuser with permission can add you again.
              </Trans>
            }
            confirmLabel={t`Leave server`}
            pendingLabel={t`Leaving…`}
            destructive
            onConfirm={leave}
          />
          {suspended && (
            <p id={suspendedId} className="text-sm break-words text-muted-foreground">
              <Trans>
                The server is suspended, so you cannot leave it now. Ask an admin or try again after
                the suspension ends.
              </Trans>
            </p>
          )}
        </div>
      </CardContent>
    </Card>
  );
}

/** Every held permission in words, by area, behind a disclosure (MWG accordion). */
function OwnPermissionList({ held }: { held: readonly string[] }) {
  const { t, i18n } = useLingui();
  const groupLabel = useGroupLabel();
  const set = new Set(held);
  const areas = grantableAreas()
    .map(({ group, keys }) => ({ group, keys: keys.filter((key) => set.has(key)) }))
    .filter(({ keys }) => keys.length > 0);
  if (areas.length === 0) return null;
  return (
    <details className="group/own min-w-0 rounded-lg border">
      <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-lg px-3 py-2 text-sm font-medium outline-none hover:bg-muted/60 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-[-2px] focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon
          aria-hidden="true"
          className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-open/own:rotate-90 motion-reduce:transition-none"
        />
        {t`All your permissions in detail`}
      </summary>
      <dl className="grid gap-x-6 gap-y-3 px-3 pt-1 pb-3 sm:grid-cols-[minmax(0,10rem)_minmax(0,1fr)]">
        {areas.map(({ group, keys }) => (
          <div key={group} className="contents">
            <dt className="text-sm font-medium">{groupLabel(group)}</dt>
            <dd className="min-w-0">
              <ul className="flex flex-col gap-1 text-sm text-muted-foreground">
                {keys.map((key: Permission) => (
                  <li key={key} title={key} className="break-words">
                    {permissionDescription(key, i18n.locale)}
                  </li>
                ))}
              </ul>
            </dd>
          </div>
        ))}
      </dl>
      <div className="px-3 pb-2">
        <KeyList keys={areas.flatMap(({ keys }) => keys)} />
      </div>
    </details>
  );
}

/** The day only, in the account's time zone (the full time is the tooltip). */
function formatDate(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const timeZone = getDisplayTimeZone();
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}

/** Two letters for the initials avatar: the start of the local part of the email. */
export function initials(email: string): string {
  const local = email.split("@")[0] ?? email;
  const parts = local.split(/[._\-+]+/).filter((part) => part.length > 0);
  const letters =
    parts.length >= 2
      ? `${[...(parts[0] ?? "")][0] ?? ""}${[...(parts[1] ?? "")][0] ?? ""}`
      : [...local].slice(0, 2).join("");
  return letters.toLocaleUpperCase() || "?";
}

/**
 * The list as a table (MWG `responsive-table`): the person is the row header;
 * below a 48 rem container the rows stack into blocks and each cell names its
 * column, because the column heads are hidden there.
 */
function SubuserTable({
  server,
  subusers,
  ownId,
  onChanged,
  inviteRef,
  headingRef,
}: {
  server: Server;
  subusers: Subuser[];
  ownId: string | null;
  onChanged: () => Promise<void>;
  inviteRef: FocusTarget;
  headingRef: FocusTarget;
}) {
  const { t } = useLingui();
  const captionId = useId();
  // The menu of a removed person is gone: the next person's menu, else Invite.
  const removal = useRemovalFocus(inviteRef, headingRef);
  return (
    <div className={stack.container}>
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table} data-table="subusers">
          <TableCaption id={captionId} className="sr-only">
            {t`Subusers of ${server.name}`}
          </TableCaption>
          {/* TASK-0306 (density rule 4): the column heads stay under the app header. */}
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`Person`}</TableHead>
              <TableHead scope="col">{t`May do`}</TableHead>
              <TableHead scope="col">{t`Added`}</TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {subusers.map((subuser) => (
              <SubuserRow
                key={subuser.id}
                server={server}
                subuser={subuser}
                self={subuser.id === ownId}
                onChanged={onChanged}
                removal={removal}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function SubuserRow({
  server,
  subuser,
  self,
  onChanged,
  removal,
}: {
  server: Server;
  subuser: Subuser;
  self: boolean;
  onChanged: () => Promise<void>;
  removal: RemovalFocus;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const email = subuser.email;
  const added = formatDate(subuser.created_at, i18n.locale);
  const addedFull = formatDateTime(subuser.created_at, i18n.locale);
  const canUpdate = canPerform(user, "server.subusers.update", server);
  const canDelete = canPerform(user, "server.subusers.delete", server);

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/subusers/{subuser_id}", {
          params: { path: { server_id: server.id, subuser_id: subuser.id } },
        }),
      );
      removal.removed(subuser.id);
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The subuser could not be removed. Try again.`);
    }
  }

  return (
    <TableRow className={cn(stack.row, "@max-3xl/rows:relative")} data-subuser={subuser.id}>
      <TableHead
        scope="row"
        className={cn(
          stack.cell,
          stack.wide,
          "text-sm font-normal whitespace-normal text-foreground @max-3xl/rows:pr-12",
        )}
      >
        <div className="flex min-w-0 items-center gap-3">
          <span
            aria-hidden="true"
            className="flex size-9 shrink-0 items-center justify-center rounded-full border border-border-strong bg-secondary text-xs font-semibold text-foreground"
          >
            {initials(email)}
          </span>
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <span translate="no" className="min-w-0 font-medium wrap-anywhere">
              {email}
            </span>
            {self && <Pill tone="neutral">{t`You`}</Pill>}
          </span>
        </div>
      </TableHead>
      <TableCell data-label={t`May do`} className={cn(stack.cell, stack.wide, "py-2.5")}>
        <PermissionChips keys={subuser.permissions} />
      </TableCell>
      <TableCell
        data-label={t`Added`}
        className={cn(stack.cell, stack.wide, "whitespace-nowrap tabular-nums")}
      >
        <time dateTime={subuser.created_at} title={addedFull} className="text-muted-foreground">
          {added}
        </time>
      </TableCell>
      {/* Stacked, the menu stands at the top right of its person. */}
      <TableCell
        className={cn(
          stack.cell,
          stack.actions,
          "text-right @max-3xl/rows:absolute @max-3xl/rows:top-2.5 @max-3xl/rows:right-2 @max-3xl/rows:empty:hidden",
        )}
      >
        {!self && (canUpdate || canDelete) && (
          <SubuserActions
            server={server}
            subuser={subuser}
            canUpdate={canUpdate}
            canDelete={canDelete}
            onChanged={onChanged}
            onRemove={remove}
            removal={removal}
          />
        )}
      </TableCell>
    </TableRow>
  );
}

/**
 * TASK-0298: the row's actions in one menu, as on the backups and ports pages.
 * The dialogs are controlled and return the focus to the menu button.
 */
function SubuserActions({
  server,
  subuser,
  canUpdate,
  canDelete,
  onChanged,
  onRemove,
  removal,
}: {
  server: Server;
  subuser: Subuser;
  canUpdate: boolean;
  canDelete: boolean;
  onChanged: () => Promise<void>;
  onRemove: () => Promise<string | undefined>;
  removal: RemovalFocus;
}) {
  const { t } = useLingui();
  const email = subuser.email;
  const triggerRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, triggerRef);
  const [dialog, setDialog] = useState<"edit" | "remove" | undefined>(undefined);
  return (
    <>
      <span className="contents" {...removal.control(subuser.id)}>
        <RowMenu label={t`Actions for ${email}`} triggerRef={triggerRef}>
          {canUpdate && (
            <DropdownMenuItem onClick={() => setDialog("edit")}>
              <PencilIcon aria-hidden="true" />
              <Trans>Edit permissions</Trans>
            </DropdownMenuItem>
          )}
          {canUpdate && canDelete && <DropdownMenuSeparator />}
          {canDelete && (
            <DropdownMenuItem variant="destructive" onClick={() => setDialog("remove")}>
              <Trash2Icon aria-hidden="true" />
              <Trans>Remove</Trans>
            </DropdownMenuItem>
          )}
        </RowMenu>
      </span>
      {canUpdate && (
        <EditPermissionsDialog
          server={server}
          subuser={subuser}
          onChanged={onChanged}
          open={dialog === "edit"}
          onOpenChange={(open) => setDialog(open ? "edit" : undefined)}
          finalFocus={triggerRef}
        />
      )}
      {canDelete && (
        <ConfirmDialog
          open={dialog === "remove"}
          onOpenChange={(open) => setDialog(open ? "remove" : undefined)}
          finalFocus={afterRemoval}
          title={t`Remove ${email} from ${server.name}?`}
          description={
            <Trans>
              They lose access at once. Every open console, file and SFTP session of this server
              ends; other users reconnect automatically.
            </Trans>
          }
          confirmLabel={t`Remove subuser`}
          pendingLabel={t`Removing…`}
          destructive
          onConfirm={onRemove}
        />
      )}
    </>
  );
}

/** Moves the focus to the first permission with an error, once it has rendered. */
function focusPermission(key: string | undefined) {
  if (key === undefined) return;
  setTimeout(() => {
    document
      .querySelector<HTMLInputElement>(`[role="dialog"] [data-permission="${key}"] input`)
      ?.focus();
  }, 0);
}

/** Texts for the 422/403 answers at `/permissions/<i>` and `/email` (D16). */
function usePermissionErrors() {
  const { t } = useLingui();
  return (error: unknown, sent: readonly string[]) => {
    const byKey = new Map<string, string>();
    let email: string | undefined;
    let unmapped = false;
    if (error instanceof ApiError) {
      for (const fieldError of error.fieldErrors) {
        const match = /^\/permissions\/(\d+)$/.exec(fieldError.pointer);
        const key = match !== null ? sent[Number(match[1])] : undefined;
        if (key !== undefined) {
          byKey.set(
            key,
            error.status === 403
              ? t`You do not have this permission yourself, so you cannot grant or remove it.`
              : t`This permission cannot be given to subusers.`,
          );
        } else if (fieldError.pointer === "/email") {
          email =
            error.status === 422
              ? t`Enter a valid email address. The owner of the server cannot be a subuser.`
              : t`Enter a valid email address.`;
        } else unmapped = true;
      }
    }
    return { byKey, email, unmapped };
  };
}

function InviteDialog({
  server,
  onChanged,
  triggerRef,
}: {
  server: Server;
  onChanged: () => Promise<void>;
  triggerRef: RefObject<HTMLButtonElement | null>;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const emailId = `${formId}-email`;
  const held = new Set(server.effective_permissions ?? []);
  const [open, setOpen] = useState(false);
  const [email, setEmail] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [emailError, setEmailError] = useState<string | undefined>(undefined);
  const [keyErrors, setKeyErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  const emailRef = useRef<HTMLInputElement>(null);
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);
  const mapErrors = usePermissionErrors();

  function reset() {
    setEmail("");
    setSelected(new Set());
    setEmailError(undefined);
    setKeyErrors(new Map());
    setFormError(undefined);
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const trimmed = email.trim();
    if (!/^[^\s@]+@[^\s@]+$/.test(trimmed) || trimmed.length < 3 || trimmed.length > 254) {
      setEmailError(t`Enter a valid email address.`);
      emailRef.current?.focus();
      return;
    }
    const permissions = [...selected].filter((key) => key !== IMPLICIT_PERMISSION).sort();
    const body = { email: trimmed, permissions };
    setPending(true);
    setEmailError(undefined);
    setKeyErrors(new Map());
    setFormError(undefined);
    try {
      await unwrap(
        api.POST("/api/client/servers/{server_id}/subusers", {
          params: {
            path: { server_id: server.id },
            header: { "Idempotency-Key": idempotencyKey(lastAttempt, body) },
          },
          body,
        }),
      );
      lastAttempt.current = undefined;
      setOpen(false);
      reset();
      setStatus(t`${trimmed} was added as a subuser.`);
      await onChanged();
    } catch (error) {
      if (!(error instanceof ApiError)) {
        setFormError(t`The invitation could not be sent. Check your connection and try again.`);
        return;
      }
      lastAttempt.current = undefined;
      const mapped = mapErrors(error, permissions);
      setKeyErrors(mapped.byKey);
      setEmailError(mapped.email);
      if (mapped.email !== undefined) emailRef.current?.focus();
      else focusPermission([...mapped.byKey.keys()][0]);
      if (error.code === "conflict")
        setFormError(t`${trimmed} is already a subuser of this server.`);
      else if (error.code === "subuser_limit_reached") {
        setFormError(t`This server already has the maximum of 50 subusers.`);
      } else if (mapped.unmapped || (mapped.byKey.size === 0 && mapped.email === undefined)) {
        setFormError(failureText(i18n, error, t`The invitation could not be sent.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex flex-col items-start gap-2">
      <SideSheet
        open={open}
        dirty={email.trim() !== "" || selected.size > 0}
        onOpenChange={(next) => {
          setOpen(next);
          if (!next) reset();
        }}
      >
        <SideSheetTrigger ref={triggerRef} render={<Button />}>
          <UserPlusIcon aria-hidden="true" />
          <Trans>Invite a subuser</Trans>
        </SideSheetTrigger>
        {/* TASK-0306 (density rule 7): the email and the permission groups are
            longer than the lg dialog, so the invitation opens in a side sheet. */}
        <SideSheetContent size="lg" initialFocus={emailRef}>
          <SideSheetHeader>
            <SideSheetTitle>{t`Invite a subuser to ${server.name}`}</SideSheetTitle>
            <SideSheetDescription>
              <Trans>The person gets access at once.</Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          <SideSheetBody onFocus={revealFocused}>
            <form
              id={formId}
              className="flex flex-col gap-6"
              onSubmit={(event) => void submit(event)}
              noValidate
            >
              <div className="flex flex-col gap-2">
                <Label htmlFor={emailId}>{t`Email address`}</Label>
                <Input
                  ref={emailRef}
                  id={emailId}
                  type="email"
                  value={email}
                  onChange={(event) => setEmail(event.currentTarget.value)}
                  autoComplete="off"
                  autoCapitalize="none"
                  autoCorrect="off"
                  name="email"
                  spellCheck={false}
                  maxLength={254}
                  className="h-10"
                  aria-invalid={emailError !== undefined}
                  aria-describedby={
                    emailError !== undefined
                      ? `${emailId}-hint ${emailId}-error`
                      : `${emailId}-hint`
                  }
                />
                <p id={`${emailId}-hint`} className="text-sm break-words text-muted-foreground">
                  <Trans>
                    If the email has no account yet, one is created and the person gets a mail to
                    choose a password. If this panel cannot send mail, the person can only sign in
                    after an admin sets a password for them.
                  </Trans>
                </p>
                {emailError !== undefined && (
                  <p id={`${emailId}-error`} className="text-sm break-words text-destructive">
                    {emailError}
                  </p>
                )}
              </div>
              <PermissionPicker
                selected={selected}
                onChange={setSelected}
                held={held}
                errors={keyErrors}
              />
            </form>
          </SideSheetBody>
          <SheetFormError error={formError} />
          <SideSheetFooter>
            <SideSheetClose render={<Button variant="outline" />}>
              <Trans>Cancel</Trans>
            </SideSheetClose>
            <Button type="submit" form={formId} aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Inviting…</Trans> : <Trans>Invite</Trans>}
            </Button>
          </SideSheetFooter>
        </SideSheetContent>
      </SideSheet>
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
    </div>
  );
}

/** Whether a selection is what the subuser already has (the implicit key does not count). */
function sameKeys(selected: ReadonlySet<string>, held: readonly string[]): boolean {
  const of = (keys: Iterable<string>) =>
    [...keys]
      .filter((key) => key !== IMPLICIT_PERMISSION)
      .sort()
      .join();
  return of(selected) === of(held);
}

function EditPermissionsDialog({
  server,
  subuser,
  onChanged,
  open,
  onOpenChange,
  finalFocus,
}: {
  server: Server;
  subuser: Subuser;
  onChanged: () => Promise<void>;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: RefObject<HTMLButtonElement | null>;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const held = new Set(server.effective_permissions ?? []);
  const email = subuser.email;
  const [selected, setSelected] = useState<Set<string>>(new Set(subuser.permissions));
  const [keyErrors, setKeyErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const mapErrors = usePermissionErrors();

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const permissions = [...selected].filter((key) => key !== IMPLICIT_PERMISSION).sort();
    setPending(true);
    setKeyErrors(new Map());
    setFormError(undefined);
    try {
      await unwrap(
        api.PATCH("/api/client/servers/{server_id}/subusers/{subuser_id}", {
          params: { path: { server_id: server.id, subuser_id: subuser.id } },
          body: { permissions },
        }),
      );
      onOpenChange(false);
      await onChanged();
    } catch (error) {
      const mapped = mapErrors(error, permissions);
      setKeyErrors(mapped.byKey);
      focusPermission([...mapped.byKey.keys()][0]);
      if (mapped.unmapped || mapped.byKey.size === 0) {
        setFormError(
          failureText(
            i18n,
            error,
            t`The permissions could not be saved. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <SideSheet
      open={open}
      dirty={!sameKeys(selected, subuser.permissions)}
      onOpenChange={(next) => {
        onOpenChange(next);
        // It opens with what the person has, also after changes were discarded.
        setSelected(new Set(subuser.permissions));
        setKeyErrors(new Map());
        setFormError(undefined);
      }}
    >
      {/* TASK-0306 (density rule 7): the permission groups open in a side sheet. */}
      <SideSheetContent size="lg" finalFocus={finalFocus}>
        <SideSheetHeader>
          <SideSheetTitle>{t`Permissions of ${email}`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>
              A change ends every open console, file and SFTP session of this server; users
              reconnect with their new permissions.
            </Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        <SideSheetBody onFocus={revealFocused}>
          <form id={formId} onSubmit={(event) => void submit(event)} className="flex flex-col">
            <PermissionPicker
              selected={selected}
              onChange={setSelected}
              held={held}
              errors={keyErrors}
            />
          </form>
        </SideSheetBody>
        <SheetFormError error={formError} />
        <SideSheetFooter>
          <SideSheetClose render={<Button variant="outline" />}>
            <Trans>Cancel</Trans>
          </SideSheetClose>
          <Button type="submit" form={formId} aria-busy={pending} aria-disabled={pending}>
            {pending ? <Trans>Saving…</Trans> : <Trans>Save permissions</Trans>}
          </Button>
        </SideSheetFooter>
      </SideSheetContent>
    </SideSheet>
  );
}

/**
 * TASK-0306: a form-level error of a side sheet sits between the scrolling
 * body and the footer, so it is in view next to the action that caused it.
 */
function SheetFormError({ error }: { error: string | undefined }) {
  if (error === undefined) return null;
  return (
    <p role="alert" className="shrink-0 px-5 py-2 text-sm break-words text-destructive">
      {error}
    </p>
  );
}
