// `/servers/$serverId/network` (SPEC-0005 § Behavior 2.3, P-UI-09, AC-34; page
// audit P-09): the server's ports with the primary first and marked, notes as
// text with an inline edit, set primary, remove and the self-service add from
// the node's automatic range. Buttons follow the caller's
// effective_permissions; the panel decides (S-01).

import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CircleAlertIcon,
  NetworkIcon,
  PencilIcon,
  PlusIcon,
  StarIcon,
  Trash2Icon,
} from "lucide-react";
import { type FormEvent, type RefObject, useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenuItem } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RowMenu } from "@/components/ui/row-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import { AllocationsEditor } from "@/features/admin-servers/allocations-editor";
import { AdminSections } from "@/features/eggs/admin-server-page";
import { Pill } from "@/features/resources/resource-ui";
import { SectionHead } from "@/features/servers/section-head";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import { formatAddress, MacvlanBadge } from "@/features/servers/server-ui";
import {
  type FocusTarget,
  type RemovalFocus,
  useFocusKeeper,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, type Server, type ServerAllocation, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText, idempotencyKey } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

export const NOTES_MAX = 256;

export const allocationKeys = {
  server: (serverId: string) => [...serverKeys.detail(serverId), "allocations"] as const,
};

export function NetworkPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <NetworkTab server={server} />}</ServerFrame>
  );
}

/** TASK-0435: the admin's port assignment below the server's own ports. */
function NetworkTab({ server }: { server: Server }) {
  const user = useCurrentUser();
  const canPorts = canPerform(user, "admin.servers.allocations", server);
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {(canPerform(user, "server.allocations.read", server) || !canPorts) && (
        <ServerNetwork server={server} />
      )}
      {canPorts && (
        <AdminSections server={server}>
          {(admin, view) =>
            view.deleting ? null : (
              <AdminServerSection id="server-ports" report={view.report}>
                <AllocationsEditor admin={admin} onChanged={view.onChanged} />
              </AdminServerSection>
            )
          }
        </AdminSections>
      )}
    </div>
  );
}

function ServerNetwork({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const addRef = useRef<HTMLButtonElement>(null);
  const removal = useRemovalFocus(addRef, headingRef);
  // "Make primary" goes away with its success: the port is the primary one.
  const keepFocus = useFocusKeeper(headingRef);
  const canRead = canPerform(user, "server.allocations.read", server);
  const query = useQuery({
    queryKey: allocationKeys.server(server.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/allocations", {
          params: { path: { server_id: server.id } },
        }),
      ),
    enabled: canRead,
    retry: false,
  });

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }

  if (!canRead) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the ports of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-4">
        <p role="status" className="sr-only">
          {t`Loading the ports…`}
        </p>
        <SectionHead id={headingId} title={t`Ports`} />
        <div className="flex flex-col divide-y rounded-xl border bg-card">
          {[0, 1].map((row) => (
            <div
              key={row}
              className="grid grid-cols-1 gap-x-6 gap-y-3 px-4 py-3.5 sm:px-[1.4375rem] md:grid-cols-2 lg:grid-cols-[minmax(0,17rem)_minmax(0,1fr)_auto]"
            >
              <Skeleton className="h-4 w-40" />
              <Skeleton className="h-4 w-full max-w-80" />
              <Skeleton className="h-10 w-32" />
            </div>
          ))}
        </div>
      </div>
    );
  }
  if (query.isError) {
    return (
      <section aria-labelledby={headingId} className="flex flex-col gap-4">
        <SectionHead id={headingId} title={t`Ports`} />
        <LoadError
          title={<Trans>The ports could not be loaded</Trans>}
          error={query.error}
          fallback={t`Try again in a moment.`}
          onRetry={() => query.refetch()}
        />
      </section>
    );
  }

  // The primary first, the rest in the panel's order.
  const allocations = query.data.data.toSorted((a, b) => Number(b.primary) - Number(a.primary));
  const primary = allocations.find((allocation) => allocation.primary);
  return (
    <div className="flex flex-col gap-6">
      <section aria-labelledby={headingId} className="flex flex-col gap-4" {...keepFocus}>
        {/* TASK-0312 (density rules 2 and 8): one header row — title, count,
            the help behind an info button, "Add a port" on the right. */}
        <SectionHead
          id={headingId}
          headingRef={headingRef}
          title={t`Ports`}
          count={
            <span className="text-sm text-muted-foreground tabular-nums" data-count="ports">
              <Plural value={allocations.length} one="# port assigned" other="# ports assigned" />
            </span>
          }
          aboutLabel={t`About ports`}
          about={
            <>
              <Trans>Players connect to the primary port.</Trans>{" "}
              <Trans>
                Additional ports reach the same port number inside the container. Changes apply at
                the next start or restart.
              </Trans>{" "}
              {primary !== undefined ? (
                <Trans>
                  Adding a port picks the next free port on {primary.ip} from the node's range, up
                  to the server's port limit.
                </Trans>
              ) : (
                <Trans>Adding a port picks the next free port from the node's range.</Trans>
              )}
            </>
          }
          action={
            canPerform(user, "server.allocations.create", server) && (
              <AddAllocation
                server={server}
                buttonRef={addRef}
                fallback={headingRef}
                primaryIp={primary?.ip}
                allocationIds={allocations.map((allocation) => allocation.id).join(",")}
                onChanged={refresh}
              />
            )
          }
        />
        {allocations.length === 0 ? (
          <EmptyState
            data-empty="allocations"
            icon={<NetworkIcon />}
            titleAs="h3"
            title={<Trans>No ports</Trans>}
            description={
              <Trans>
                This server has no ports. It is reachable only from other servers on the same node.
                An admin can assign ports.
              </Trans>
            }
          />
        ) : (
          <ul
            className="flex flex-col divide-y rounded-xl border bg-card"
            aria-label={t`Ports of ${server.name}`}
          >
            {allocations.map((allocation) => (
              <PortRow
                key={allocation.id}
                server={server}
                allocation={allocation}
                removal={removal}
                onChanged={refresh}
              />
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

function PortRow({
  server,
  allocation,
  removal,
  onChanged,
}: {
  server: Server;
  allocation: ServerAllocation;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const canUpdate = canPerform(user, "server.allocations.update", server);
  const canDelete = canPerform(user, "server.allocations.delete", server);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [removing, setRemoving] = useState(false);
  const menuRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, menuRef);
  const address = formatAddress(allocation.ip, allocation.port);
  const fallback = t`The change could not be saved. Check your connection and try again.`;

  async function makePrimary() {
    if (pending) return;
    setPending(true);
    setStatus("");
    await attempt(
      async () => {
        await unwrap(
          api.POST("/api/client/servers/{server_id}/allocations/{allocation_id}/primary", {
            params: { path: { server_id: server.id, allocation_id: allocation.id } },
          }),
        );
        setStatus(t`${address} is now the primary port.`);
        await onChanged();
      },
      {
        onError: (error) => setStatus(failureText(i18n, error, fallback)),
        onSettled: () => setPending(false),
      },
    );
  }

  function remove(): Promise<string | undefined> {
    return attempt(
      async (): Promise<string | undefined> => {
        await unwrap(
          api.DELETE("/api/client/servers/{server_id}/allocations/{allocation_id}", {
            params: { path: { server_id: server.id, allocation_id: allocation.id } },
          }),
        );
        removal.removed(allocation.id);
        await onChanged();
        return undefined;
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "conflict") {
            return t`The primary port cannot be removed. Make another port primary first.`;
          }
          return failureText(i18n, error, fallback);
        },
      },
    );
  }

  return (
    <li
      className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-3 px-4 py-3.5 sm:px-[1.4375rem] md:grid-cols-2 lg:grid-cols-[minmax(0,17rem)_minmax(0,1fr)_auto] md:items-start"
      data-allocation={allocation.id}
      data-primary={allocation.primary ? "true" : undefined}
    >
      <div className="flex min-w-0 flex-col items-start gap-1.5">
        <span className="flex min-w-0 flex-wrap items-center gap-2">
          <span translate="no" className="text-sm font-semibold break-all tabular-nums">
            {address}
          </span>
          {allocation.primary && (
            <Pill
              tone="good"
              data-badge="primary"
              icon={<StarIcon aria-hidden="true" className="size-3 shrink-0" />}
            >
              {t`Primary`}
            </Pill>
          )}
        </span>
        {allocation.alias !== null && allocation.alias !== "" && (
          <span translate="no" className="text-xs break-all text-muted-foreground">
            {allocation.alias}
          </span>
        )}
        <span className="flex flex-wrap items-center gap-1.5 empty:hidden">
          <MacvlanBadge kind={allocation.kind} />
        </span>
        {!server.node_online ? (
          // The last thing the node said is not what is true now.
          <Badge dot tone="neutral">
            {t`Use unknown`}
          </Badge>
        ) : allocation.running ? (
          <Badge dot tone="success">
            {t`In use by the running server`}
          </Badge>
        ) : (
          <Badge dot tone="neutral">
            {t`Not bound`}
          </Badge>
        )}
      </div>
      <NotesField
        server={server}
        allocation={allocation}
        canUpdate={canUpdate}
        onChanged={onChanged}
      />
      {/* TASK-0312 (rule 11, as the database rows): one primary action and
          the row menu; the primary port can be neither re-made nor removed. */}
      <div className="flex min-w-0 flex-col items-stretch gap-2 md:max-lg:col-span-full lg:items-end">
        {(canUpdate || canDelete) && !allocation.primary && (
          <div className="flex items-center justify-end gap-1">
            {canUpdate && (
              <Button
                variant="outline"
                className="mr-auto lg:mr-0"
                aria-disabled={pending}
                aria-busy={pending}
                onClick={() => void makePrimary()}
                aria-label={t`Make primary: ${address}`}
              >
                <StarIcon aria-hidden="true" />
                {pending ? <Trans>Saving…</Trans> : <Trans>Make primary</Trans>}
              </Button>
            )}
            {canDelete && (
              <>
                <span className="contents" {...removal.control(allocation.id)}>
                  <RowMenu
                    label={t`More actions for ${address}`}
                    triggerRef={menuRef}
                    contentClassName="min-w-44"
                  >
                    <DropdownMenuItem variant="destructive" onClick={() => setRemoving(true)}>
                      <Trash2Icon aria-hidden="true" />
                      <Trans>Remove</Trans>
                    </DropdownMenuItem>
                  </RowMenu>
                </span>
                <ConfirmDialog
                  open={removing}
                  onOpenChange={setRemoving}
                  finalFocus={afterRemoval}
                  title={t`Remove ${address} from ${server.name}?`}
                  description={
                    <Trans>
                      Players can no longer connect on this port after the next restart. The notes
                      are deleted.
                    </Trans>
                  }
                  confirmLabel={t`Remove port`}
                  pendingLabel={t`Removing…`}
                  destructive
                  onConfirm={remove}
                />
              </>
            )}
          </div>
        )}
        <p role="status" className="text-sm break-words empty:sr-only">
          {status}
        </p>
      </div>
    </li>
  );
}

/**
 * Notes as text with an inline edit (P-09): "Notiz bearbeiten" swaps the text
 * for a field; Enter submits natively (IMEs suppress implicit submission, MWG
 * ime-safe-enter-submit), Escape or "Abbrechen" cancels; the focus returns to
 * the edit button either way.
 */
function NotesField({
  server,
  allocation,
  canUpdate,
  onChanged,
}: {
  server: Server;
  allocation: ServerAllocation;
  canUpdate: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const notesId = useId();
  const saved = allocation.notes ?? "";
  const [editing, setEditing] = useState(false);
  const [notes, setNotes] = useState(saved);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  const editRef = useRef<HTMLButtonElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const address = formatAddress(allocation.ip, allocation.port);
  useUnsavedChangesGuard(editing && notes !== saved && !pending);
  // Whether closing the field hands the focus back to the edit button.
  const refocusEdit = useRef(false);
  // The field replaces the button the user just pressed, so it takes the
  // focus; once the button is back (after the commit, not a frame that may
  // come first on a slow machine) it takes it again.
  useEffect(() => {
    if (editing) {
      inputRef.current?.focus();
    } else if (refocusEdit.current) {
      refocusEdit.current = false;
      editRef.current?.focus();
    }
  }, [editing]);

  function close() {
    if (pending) return;
    refocusEdit.current = true;
    setEditing(false);
    setError(undefined);
    setNotes(saved);
  }

  async function save(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    if (notes.length > NOTES_MAX) {
      setError(t`Enter at most 256 characters.`);
      inputRef.current?.focus();
      return;
    }
    if (notes === saved) {
      close();
      return;
    }
    setPending(true);
    setError(undefined);
    setStatus("");
    try {
      await unwrap(
        api.PATCH("/api/client/servers/{server_id}/allocations/{allocation_id}", {
          params: { path: { server_id: server.id, allocation_id: allocation.id } },
          body: { notes: notes.trim() === "" ? null : notes },
        }),
      );
      setStatus(t`Notes saved.`);
      refocusEdit.current = true;
      setEditing(false);
      await onChanged();
    } catch (failure) {
      setError(
        failure instanceof ApiError && failure.fieldErrors.some((f) => f.pointer === "/notes")
          ? t`Enter at most 256 characters without control characters.`
          : failureText(
              i18n,
              failure,
              t`The change could not be saved. Check your connection and try again.`,
            ),
      );
      inputRef.current?.focus();
    } finally {
      setPending(false);
    }
  }

  if (editing) {
    return (
      <form
        className="flex min-w-0 flex-col gap-2"
        onSubmit={(event) => void save(event)}
        onKeyDown={(event) => {
          if (event.key === "Escape" && !event.nativeEvent.isComposing) {
            event.preventDefault();
            close();
          }
        }}
        noValidate
      >
        <Label htmlFor={notesId}>{t`Notes for ${address}`}</Label>
        <Input
          ref={inputRef}
          id={notesId}
          name="notes"
          value={notes}
          onChange={(event) => setNotes(event.currentTarget.value)}
          maxLength={NOTES_MAX}
          autoComplete="off"
          className="h-10 min-w-0"
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? `${notesId}-error` : undefined}
        />
        {error !== undefined && (
          <p id={`${notesId}-error`} className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
        <div className="flex flex-wrap gap-2">
          <Button type="submit" aria-disabled={pending} aria-busy={pending}>
            {pending ? <Trans>Saving…</Trans> : <Trans>Save notes</Trans>}
          </Button>
          <Button type="button" variant="ghost" aria-disabled={pending} onClick={close}>
            <Trans>Cancel</Trans>
          </Button>
        </div>
      </form>
    );
  }

  return (
    <div className="flex min-w-0 flex-col items-start gap-0.5">
      <span className="text-xs text-muted-foreground">{t`Notes`}</span>
      {/* The pencil stands behind the text it edits; its name says which notes. */}
      <div className="flex max-w-full min-w-0 items-start gap-1">
        {saved !== "" ? (
          <p className="min-w-0 py-1.5 text-sm break-words" data-notes="">
            {saved}
          </p>
        ) : (
          <p className="py-1.5 text-sm text-muted-foreground">{t`No notes`}</p>
        )}
        {canUpdate && (
          <Button
            ref={editRef}
            variant="ghost"
            size="icon"
            className="size-8 shrink-0 text-muted-foreground hover:text-foreground pointer-coarse:-my-1.5 pointer-coarse:size-11"
            onClick={() => {
              setNotes(saved);
              setStatus("");
              setEditing(true);
            }}
            aria-label={saved !== "" ? t`Edit notes: ${address}` : t`Add notes: ${address}`}
            title={saved !== "" ? t`Edit notes` : t`Add notes`}
          >
            <PencilIcon aria-hidden="true" />
          </Button>
        )}
      </div>
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
    </div>
  );
}

/**
 * The self-service add (D8). Whether the node has a free port in its range and
 * the server's limit are not part of the client contract; the panel answers
 * `auto_allocation_unavailable` or `allocation_limit_reached`. The button then
 * stays disabled with the reason until the server's allocations change (a
 * removal frees a slot) or the user checks again (an admin may have raised the
 * limit or the node's range meanwhile).
 */
function AddAllocation({
  server,
  buttonRef,
  fallback,
  primaryIp,
  allocationIds,
  onChanged,
}: {
  server: Server;
  buttonRef: RefObject<HTMLButtonElement | null>;
  /** Takes the focus when neither button can. */
  fallback: FocusTarget;
  /** The primary port's address, or undefined when the server has none. */
  primaryIp: string | undefined;
  /** The server's current allocation IDs; a change lifts a refusal. */
  allocationIds: string;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const reasonId = useId();
  const hintId = useId();
  const [pending, setPending] = useState(false);
  const [refusal, setRefusal] = useState<{ reason: string; allocationIds: string } | undefined>(
    undefined,
  );
  const blocked = refusal?.allocationIds === allocationIds ? refusal.reason : undefined;
  const setBlocked = (reason: string) => setRefusal({ reason, allocationIds });
  const [status, setStatus] = useState("");
  // A refusal disables the button and offers "Check again", which then goes away.
  const checkRef = useRef<HTMLButtonElement>(null);
  const keepFocus = useFocusKeeper(buttonRef, checkRef, fallback);
  // A retry after a network failure reuses the key, so the port is added once.
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);

  const reason =
    blocked ??
    (primaryIp !== undefined
      ? undefined
      : t`A port can be added only to a server with a primary port. Ask an admin to assign one.`);

  async function add() {
    if (pending) return;
    setPending(true);
    setStatus("");
    try {
      const created = await unwrap(
        api.POST("/api/client/servers/{server_id}/allocations", {
          params: {
            path: { server_id: server.id },
            header: { "Idempotency-Key": idempotencyKey(lastAttempt, { add: server.id }) },
          },
        }),
      );
      lastAttempt.current = undefined;
      setStatus(t`Added ${formatAddress(created.ip, created.port)}.`);
      await onChanged();
    } catch (error) {
      if (error instanceof ApiError) lastAttempt.current = undefined;
      if (error instanceof ApiError && error.code === "allocation_limit_reached") {
        setBlocked(
          t`This server has reached its port limit. Ask an admin to raise it or remove a port first.`,
        );
      } else if (error instanceof ApiError && error.code === "auto_allocation_unavailable") {
        setBlocked(
          t`The node has no free port in its automatic range, or adding ports is turned off on this node.`,
        );
      } else {
        setStatus(failureText(i18n, error, t`The port could not be added. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  const describedBy = [hintId, reason !== undefined ? reasonId : undefined]
    .filter((id) => id !== undefined)
    .join(" ");
  return (
    <div
      className="flex max-w-full min-w-0 flex-col items-start gap-2 sm:max-w-80 sm:items-end"
      {...keepFocus}
    >
      <Button
        ref={buttonRef}
        disabled={reason !== undefined}
        aria-disabled={pending}
        aria-busy={pending}
        onClick={() => void add()}
        aria-describedby={describedBy}
      >
        <PlusIcon aria-hidden="true" />
        {pending ? <Trans>Adding…</Trans> : <Trans>Add a port</Trans>}
      </Button>
      <p id={hintId} className="sr-only">
        {primaryIp !== undefined ? (
          <Trans>
            The panel picks the next free port on {primaryIp} from the node's range, up to the
            server's port limit.
          </Trans>
        ) : (
          <Trans>The panel picks the next free port from the node's range.</Trans>
        )}
      </p>
      {reason !== undefined && (
        <p id={reasonId} className="text-sm break-words sm:text-right" data-reason="add">
          {reason}
        </p>
      )}
      {blocked !== undefined && (
        <Button
          ref={checkRef}
          variant="outline"
          aria-disabled={pending}
          aria-busy={pending}
          onClick={() => {
            if (pending) return;
            setRefusal(undefined);
            void add();
          }}
        >
          <Trans>Check again</Trans>
        </Button>
      )}
      <p role="status" className="text-sm break-words empty:sr-only sm:text-right">
        {status}
      </p>
    </div>
  );
}
