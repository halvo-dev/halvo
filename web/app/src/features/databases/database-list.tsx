// The databases of one server (SPEC-0007 AC-15, P-UI-06, D18, D20, D24, D40,
// D53) for the server page and the admin server page: connection details,
// the password behind its own permission (shown only on request, held in this
// component's state and never in the query cache or storage, T-B07/S-13),
// rotate with confirmation, delete with confirmation and the create dialog.

import { Trans, useLingui } from "@lingui/react/macro";
import {
  ChevronDownIcon,
  CircleAlertIcon,
  EyeIcon,
  EyeOffIcon,
  KeyRoundIcon,
  PlusIcon,
  Trash2Icon,
} from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import {
  stackedTable,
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
  checkRemote,
  DATABASE_NAME,
  type Database,
  type DatabaseHost,
  hostPort,
  MAX_CONNECTIONS_MAX,
  parseWhole,
} from "@/features/databases/database-model";
import {
  ConnectionFacts,
  CurrentOperation,
  DatabaseStatePill,
} from "@/features/databases/database-ui";
import { selectClass } from "@/features/eggs/form-fields";
import { rowToggle } from "@/features/servers/row-toggle";
import {
  type FocusTarget,
  type RemovalFocus,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, problemCodeFromType, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";
import { cn } from "@/lib/utils";

const stack = stackedTable;

export type DatabaseScope = "client" | "admin";

export interface DatabaseActions {
  rotate: boolean;
  delete: boolean;
  /** Client only: the admin API has no password read (D22). */
  viewPassword: boolean;
}

export function DatabaseList({
  scope,
  serverId,
  serverName,
  databases,
  actions,
  listKey,
  focusAfterRemoval,
  onChanged,
}: {
  scope: DatabaseScope;
  serverId: string;
  serverName: string;
  databases: readonly Database[];
  actions: DatabaseActions;
  listKey: readonly unknown[];
  /** Takes the focus when the last database was deleted, e.g. the section's heading. */
  focusAfterRemoval: FocusTarget;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const captionId = useId();
  const removal = useRemovalFocus(focusAfterRemoval);
  // TASK-0311 (density rules 4 and 5): one table row per database — state,
  // name, address, user, one primary action (Show password) and the row menu
  // (Change password, Delete); the connection facts, the password and any
  // error sit in the row's expansion. Below 48 rem the rows stack.
  return (
    <div className={stack.container}>
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`Databases of ${serverName}`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`State`}</TableHead>
              <TableHead scope="col">{t`Database`}</TableHead>
              <TableHead scope="col">{t`Address`}</TableHead>
              <TableHead scope="col">{t`Username`}</TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {databases.map((database) => (
              <DatabaseRow
                key={database.id}
                scope={scope}
                serverId={serverId}
                database={database}
                actions={actions}
                listKey={listKey}
                removal={removal}
                onChanged={onChanged}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function DatabaseRow({
  scope,
  serverId,
  database,
  actions,
  listKey,
  removal,
  onChanged,
}: {
  scope: DatabaseScope;
  serverId: string;
  database: Database;
  actions: DatabaseActions;
  listKey: readonly unknown[];
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const busyId = useId();
  const detailsId = useId();
  const menuRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, menuRef);
  const [expanded, setExpanded] = useState(false);
  const [dialog, setDialog] = useState<"rotate" | "delete" | undefined>(undefined);
  const name = database.schema;
  const ready = database.state === "ready";
  const failed = database.state === "failed";
  // D53: a create or rotate that has not started may be superseded; the panel answers database_busy otherwise.
  const deletable = database.state !== "deleting" && database.state !== "orphaned";
  const path = { server_id: serverId, database_id: database.id };
  const offerPassword = actions.viewPassword && scope === "client" && ready;
  const hasMenu = actions.rotate || actions.delete;
  const blocked = hasMenu && (!ready || !deletable);

  // F4: a rotation hides a shown password and drops a pending read at once,
  // whether or not a later list read ever sees the transient `rotating` state.
  const [revealEpoch, setRevealEpoch] = useState(0);
  const reveal = usePasswordReveal(serverId, database, revealEpoch);
  const passwordOpen = offerPassword && reveal.state.kind !== "hidden";

  async function rotate(): Promise<string | undefined> {
    setRevealEpoch((epoch) => epoch + 1);
    try {
      await unwrap(
        scope === "client"
          ? api.POST("/api/client/servers/{server_id}/databases/{database_id}/password", {
              params: { path },
            })
          : api.POST("/api/application/servers/{server_id}/databases/{database_id}/password", {
              params: { path },
            }),
      );
      setRevealEpoch((epoch) => epoch + 1);
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The password could not be changed. Try again.`);
    }
  }

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        scope === "client"
          ? api.DELETE("/api/client/servers/{server_id}/databases/{database_id}", {
              params: { path },
            })
          : api.DELETE("/api/application/servers/{server_id}/databases/{database_id}", {
              params: { path },
            }),
      );
      removal.removed(database.id);
      await onChanged();
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The database could not be deleted. Try again.`);
    }
  }

  const passwordText =
    reveal.state.kind === "loading"
      ? t`Loading…`
      : reveal.state.kind === "shown"
        ? t`Hide password`
        : t`Show password`;
  const busyText =
    database.state === "deleting" ? (
      <Trans>The database is being deleted.</Trans>
    ) : failed ? (
      <Trans>A failed database can only be deleted.</Trans>
    ) : (
      <Trans>Wait until the panel has finished the current change.</Trans>
    );

  return (
    <>
      <TableRow data-database={database.id} className={cn(stack.row, expanded && "border-b-0")}>
        <TableCell className={cn(stack.cell, stack.wide, "min-w-36 @5xl/rows:whitespace-nowrap")}>
          <DatabaseStatePill state={database.state} />
        </TableCell>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.wide,
            "min-w-44 py-2 text-sm font-normal whitespace-normal text-foreground",
          )}
        >
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <span
              className="font-mono text-sm font-medium break-all"
              translate="no"
              data-database-name=""
            >
              {database.schema}
            </span>
            {failed && (
              <span className="inline-flex items-center" data-row-flag="">
                <CircleAlertIcon aria-hidden="true" className="size-4 text-destructive" />
                <span className="sr-only">{t`The details say why it failed.`}</span>
              </span>
            )}
          </span>
          {/* A change in progress stays visible on the row (live status). */}
          <div className="mt-1 empty:hidden">
            <CurrentOperation
              scope={scope}
              serverId={serverId}
              database={database}
              listKey={listKey}
            />
          </div>
          {blocked && (
            <span id={busyId} className="sr-only">
              {busyText}
            </span>
          )}
        </TableHead>
        <TableCell data-label={t`Address`} className={cn(stack.cell, "whitespace-nowrap")}>
          <code translate="no" className="font-mono text-xs" data-fact="address">
            {hostPort(database.host_address, database.port)}
          </code>
        </TableCell>
        <TableCell
          data-label={t`Username`}
          // The name is one word: in the narrowest rows it gets the full width.
          className={cn(stack.cell, "whitespace-nowrap @max-[22rem]/rows:col-span-full")}
        >
          <code translate="no" className="font-mono text-xs">
            {database.username}
          </code>
        </TableCell>
        <TableCell className={cn(stack.cell, stack.wide, stack.actions)}>
          <span className={stack.actionsRow}>
            {offerPassword && (
              <Button
                variant="outline"
                size="sm"
                className={rowToggle.mainAction}
                aria-busy={reveal.state.kind === "loading"}
                aria-disabled={reveal.state.kind === "loading"}
                aria-expanded={reveal.state.kind === "shown"}
                aria-controls={detailsId}
                aria-label={`${passwordText}: ${name}`}
                onClick={() => {
                  if (reveal.state.kind === "loading") return;
                  if (reveal.state.kind === "shown") {
                    reveal.hide();
                    return;
                  }
                  setExpanded(true);
                  void reveal.show();
                }}
              >
                {reveal.state.kind === "shown" ? (
                  <EyeOffIcon aria-hidden="true" />
                ) : (
                  <EyeIcon aria-hidden="true" />
                )}
                {passwordText}
              </Button>
            )}
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => {
                // Folding the row also hides a shown password.
                if (expanded) reveal.hide();
                setExpanded(!expanded);
              }}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), rowToggle.button)}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
              <span aria-hidden="true" className={rowToggle.label}>
                {t`Details`}
              </span>
            </button>
            {hasMenu && (
              <span className="contents" {...removal.control(database.id)}>
                <RowMenu label={t`More actions for ${name}`} triggerRef={menuRef}>
                  {actions.rotate && (
                    <DropdownMenuItem
                      disabled={!ready}
                      aria-describedby={!ready ? busyId : undefined}
                      onClick={() => setDialog("rotate")}
                    >
                      <KeyRoundIcon aria-hidden="true" />
                      <Trans>Change password</Trans>
                    </DropdownMenuItem>
                  )}
                  {actions.rotate && actions.delete && <DropdownMenuSeparator />}
                  {actions.delete && (
                    <DropdownMenuItem
                      variant="destructive"
                      disabled={!deletable}
                      aria-describedby={!deletable ? busyId : undefined}
                      onClick={() => setDialog("delete")}
                    >
                      <Trash2Icon aria-hidden="true" />
                      <Trans>Delete</Trans>
                    </DropdownMenuItem>
                  )}
                </RowMenu>
              </span>
            )}
          </span>
          {actions.rotate && (
            <ConfirmDialog
              open={dialog === "rotate"}
              onOpenChange={(open) => setDialog(open ? "rotate" : undefined)}
              finalFocus={menuRef}
              title={t`Change the password of ${name}?`}
              description={
                <Trans>
                  The panel sets a new random password. The old password stops working right away,
                  so update every config that uses it.
                </Trans>
              }
              confirmLabel={t`Change password`}
              pendingLabel={t`Changing…`}
              onConfirm={rotate}
            />
          )}
          {actions.delete && (
            <ConfirmDialog
              open={dialog === "delete"}
              onOpenChange={(open) => setDialog(open ? "delete" : undefined)}
              finalFocus={afterRemoval}
              title={t`Delete ${name}?`}
              description={
                <Trans>
                  The database, every table in it and its user are removed from the database host.
                  This cannot be undone.
                </Trans>
              }
              confirmLabel={t`Delete database`}
              pendingLabel={t`Deleting…`}
              destructive
              onConfirm={remove}
            />
          )}
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-database-details={database.id}
        className={stack.details}
      >
        <TableCell colSpan={5} className={stack.detailsCell}>
          {expanded && (
            <div className="flex min-w-0 flex-col gap-4 whitespace-normal">
              {failed && (
                <p className="text-sm break-words text-destructive" data-notice="database-failed">
                  {database.error_type !== null
                    ? t`The database could not be set up: ${problemMessage(
                        i18n,
                        problemCodeFromType(database.error_type),
                      )} Delete it and create it again.`
                    : t`The database could not be set up. Delete it and create it again.`}
                </p>
              )}
              {blocked && <p className="text-sm text-muted-foreground">{busyText}</p>}
              {passwordOpen && <PasswordPanel name={name} reveal={reveal} />}
              <ConnectionFacts database={database} />
              <p className="text-xs text-muted-foreground tabular-nums">
                {t`Created`}{" "}
                <time dateTime={database.created_at}>
                  {formatDateTime(database.created_at, i18n.locale)}
                </time>
              </p>
            </div>
          )}
        </TableCell>
      </TableRow>
    </>
  );
}

type RevealState =
  | { kind: "hidden" }
  | { kind: "loading" }
  | { kind: "shown"; password: string }
  | { kind: "error"; message: string };

interface PasswordReveal {
  state: RevealState;
  show: () => Promise<void>;
  hide: () => void;
}

/**
 * D20, D40: the password only on an explicit request, only while `ready` (the
 * row offers it only then), in component state only (never the query cache
 * or storage); hidden again on "Hide", on a new operation, on a rotation
 * (`epoch`) and on unmount.
 */
function usePasswordReveal(serverId: string, database: Database, epoch: number): PasswordReveal {
  const { t, i18n } = useLingui();
  const [state, setState] = useState<RevealState>({ kind: "hidden" });
  const request = useRef(0);

  // A rotation or any other change makes a shown password stale: hide it.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the state, operation and epoch are the triggers
  useEffect(() => {
    request.current += 1;
    setState({ kind: "hidden" });
  }, [database.state, database.current_operation_id, epoch]);

  async function show() {
    const ticket = request.current + 1;
    request.current = ticket;
    setState({ kind: "loading" });
    try {
      const result = await unwrap(
        api.GET("/api/client/servers/{server_id}/databases/{database_id}/password", {
          params: { path: { server_id: serverId, database_id: database.id } },
        }),
      );
      if (request.current === ticket) setState({ kind: "shown", password: result.password });
    } catch (error) {
      if (request.current === ticket) {
        setState({
          kind: "error",
          message: failureText(i18n, error, t`The password could not be loaded. Try again.`),
        });
      }
    }
  }

  function hide() {
    request.current += 1;
    setState({ kind: "hidden" });
  }

  return { state, show, hide };
}

/** The shown password (or why it could not be loaded) in a row's expansion. */
function PasswordPanel({ name, reveal }: { name: string; reveal: PasswordReveal }) {
  const { t } = useLingui();
  const { state } = reveal;
  return (
    <div className="flex min-w-0 flex-col gap-2 text-sm" data-password-reveal="">
      {state.kind === "shown" && (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="text-muted-foreground">
            <Trans>Password</Trans>
          </span>
          <code
            translate="no"
            className="block min-w-0 rounded-md border bg-muted px-2 py-1.5 font-mono text-xs break-all"
            data-password=""
          >
            {state.password}
          </code>
          <CopyButton value={state.password} label={t`Copy password: ${name}`}>
            <Trans>Copy password</Trans>
          </CopyButton>
        </div>
      )}
      {state.kind === "loading" && (
        <p className="text-muted-foreground">
          <Trans>Loading the password…</Trans>
        </p>
      )}
      {state.kind === "error" && (
        <p role="alert" className="break-words text-destructive">
          {state.message}
        </p>
      )}
    </div>
  );
}

type CreateField = "host_id" | "name" | "remote" | "max_connections";
const CREATE_FIELDS: readonly CreateField[] = ["host_id", "name", "remote", "max_connections"];

/** Create a database: on any eligible host (client) or on a chosen host (admin, D22). */
export function DatabaseCreateDialog({
  scope,
  serverId,
  serverName,
  hosts,
  disabled = false,
  describedBy,
  onCreated,
}: {
  scope: DatabaseScope;
  serverId: string;
  serverName: string;
  /** Admin: the hosts to choose from (required by AdminDatabaseCreate). */
  hosts?: readonly DatabaseHost[];
  disabled?: boolean;
  describedBy?: string | undefined;
  onCreated: (database: Database) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState<Partial<Record<CreateField, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);

  function text(field: CreateField): string {
    switch (field) {
      case "host_id":
        return t`Choose a database host.`;
      case "name":
        return t`Use 1 to 48 lowercase letters, digits or underscores.`;
      case "remote":
        return t`Enter % for any address, an IP address, or an IPv4 network such as 10.0.0.0/255.255.255.0.`;
      case "max_connections":
        return t`Enter a whole number from 0 to 1,000.`;
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const name = String(data.get("name") ?? "").trim();
    const remote = String(data.get("remote") ?? "").trim() || "%";
    const maxRaw = String(data.get("max_connections") ?? "").trim() || "0";
    const hostId = String(data.get("host_id") ?? "");
    const next: Partial<Record<CreateField, string>> = {};
    if (scope === "admin" && hostId === "") next.host_id = text("host_id");
    if (!DATABASE_NAME.test(name)) next.name = text("name");
    if (!checkRemote(remote)) next.remote = text("remote");
    const maxConnections = parseWhole(maxRaw, 0, MAX_CONNECTIONS_MAX);
    if (maxConnections === undefined) next.max_connections = text("max_connections");
    setErrors(next);
    setFormError(undefined);
    if (Object.keys(next).length > 0) {
      const first = Object.keys(next)[0];
      formRef.current?.querySelector<HTMLElement>(`[name="${first}"]`)?.focus();
      return;
    }
    setPending(true);
    try {
      const common = { name, remote, max_connections: maxConnections ?? 0 };
      const created =
        scope === "client"
          ? await unwrap(
              api.POST("/api/client/servers/{server_id}/databases", {
                params: { path: { server_id: serverId } },
                body: common,
              }),
            )
          : await unwrap(
              api.POST("/api/application/servers/{server_id}/databases", {
                params: { path: { server_id: serverId } },
                body: { ...common, host_id: hostId },
              }),
            );
      setOpen(false);
      await onCreated(created);
    } catch (error) {
      if (error instanceof ApiError && error.code === "conflict") {
        showApiErrors({ name: t`A database with this name already exists on the host.` });
      } else if (error instanceof ApiError && error.fieldErrors.length > 0) {
        const mapped: Partial<Record<CreateField, string>> = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const field = fieldError.pointer.slice(1) as CreateField;
          if (["host_id", "name", "remote", "max_connections"].includes(field)) {
            mapped[field] ??= text(field);
          } else unmapped = true;
        }
        showApiErrors(mapped, unmapped ? failureText(i18n, error, "") : undefined);
      } else {
        setFormError(
          failureText(
            i18n,
            error,
            t`The database could not be created. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  // Errors of the panel are announced (alert summary) and the first invalid
  // field is focused once rendered.
  const focusAfterErrors = useRef<CreateField | undefined>(undefined);
  function showApiErrors(mapped: Partial<Record<CreateField, string>>, summary?: string) {
    setErrors(mapped);
    setFormError(summary ?? t`The panel did not accept the database. Check the marked fields.`);
    focusAfterErrors.current = CREATE_FIELDS.find((field) => mapped[field] !== undefined);
  }
  useEffect(() => {
    const target = focusAfterErrors.current;
    if (target === undefined || errors[target] === undefined) return;
    focusAfterErrors.current = undefined;
    formRef.current?.querySelector<HTMLElement>(`[name="${target}"]`)?.focus();
  }, [errors]);

  const described = (field: CreateField, hint = true) =>
    [
      hint ? `${id}-${field}-hint` : undefined,
      errors[field] !== undefined ? `${id}-${field}-error` : undefined,
    ]
      .filter((value) => value !== undefined)
      .join(" ") || undefined;
  const errorText = (field: CreateField) =>
    errors[field] !== undefined ? (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    ) : null;

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) {
          setErrors({});
          setFormError(undefined);
        }
      }}
    >
      <DialogTrigger
        ref={triggerRef}
        disabled={disabled}
        {...(describedBy !== undefined ? { "aria-describedby": describedBy } : {})}
        render={<Button />}
      >
        <PlusIcon aria-hidden="true" />
        <Trans>Create database</Trans>
      </DialogTrigger>
      <DialogContent size="md" finalFocus={triggerRef}>
        <DialogTitle>{t`Create a database for ${serverName}`}</DialogTitle>
        <DialogDescription>
          <Trans>
            The panel creates the database and a user with a random password on a database host.
            Only this user can access it.
          </Trans>
        </DialogDescription>
        <form
          ref={formRef}
          noValidate
          onSubmit={(event) => void submit(event)}
          className="flex flex-col gap-4"
        >
          {formError !== undefined && (
            <Alert variant="destructive">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription className="break-words">{formError}</AlertDescription>
            </Alert>
          )}
          {scope === "admin" && (
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-host_id`}>
                <Trans>Database host</Trans>
              </Label>
              <select
                id={`${id}-host_id`}
                name="host_id"
                className={selectClass}
                defaultValue=""
                aria-invalid={errors.host_id !== undefined}
                aria-describedby={described("host_id", false)}
              >
                <option value="" disabled>
                  {t`Choose a host`}
                </option>
                {(hosts ?? []).map((host) => (
                  <option key={host.id} value={host.id}>
                    {`${host.name} (${hostPort(host.host, host.port)})`}
                  </option>
                ))}
              </select>
              {errorText("host_id")}
            </div>
          )}
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-name`}>
              <Trans>Name</Trans>
            </Label>
            <Input
              id={`${id}-name`}
              name="name"
              autoComplete="off"
              spellCheck={false}
              translate="no"
              maxLength={48}
              className="h-10 font-mono"
              aria-invalid={errors.name !== undefined}
              aria-describedby={described("name")}
            />
            <p id={`${id}-name-hint`} className="text-sm text-muted-foreground">
              <Trans>
                Lowercase letters, digits and underscores. The panel puts a prefix of this server in
                front of it.
              </Trans>
            </p>
            {errorText("name")}
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-remote`}>
              <Trans>Connections from</Trans>
            </Label>
            <Input
              id={`${id}-remote`}
              name="remote"
              defaultValue="%"
              autoComplete="off"
              spellCheck={false}
              translate="no"
              className="h-10 font-mono"
              aria-invalid={errors.remote !== undefined}
              aria-describedby={described("remote")}
            />
            <p id={`${id}-remote-hint`} className="text-sm text-muted-foreground">
              <Trans>% allows any address. An IP address or network limits who can connect.</Trans>
            </p>
            {errorText("remote")}
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-max_connections`}>
              <Trans>Maximum connections</Trans>
            </Label>
            <Input
              id={`${id}-max_connections`}
              name="max_connections"
              type="number"
              inputMode="numeric"
              min={0}
              max={MAX_CONNECTIONS_MAX}
              step={1}
              defaultValue={0}
              autoComplete="off"
              className="h-10 w-32 tabular-nums"
              aria-invalid={errors.max_connections !== undefined}
              aria-describedby={described("max_connections")}
            />
            <p id={`${id}-max_connections-hint`} className="text-sm text-muted-foreground">
              <Trans>0 uses the default of the database host.</Trans>
            </p>
            {errorText("max_connections")}
          </div>
          <DialogFooter>
            <DialogClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Creating…</Trans> : <Trans>Create database</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
