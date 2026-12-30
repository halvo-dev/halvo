// The start dialog of a server transfer (SPEC-0011 AC-07, D2, D7, D9, D26;
// P-SRV-07): target node, the allocations on it (automatic or chosen), the
// backups that move along with the deletion warning, and "start on
// completion". One POST with an Idempotency-Key; the panel admits and decides
// (S-01), field errors land on their controls by JSON Pointer.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRightLeftIcon } from "lucide-react";
import { type FormEvent, type ReactNode, type RefObject, useId, useRef, useState } from "react";
import { RetryButton } from "@/components/retry-button";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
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
import { nodeAllocationsQueryOptions } from "@/features/admin-servers/admin-queries";
import { backupKeys } from "@/features/backups/backup-model";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import {
  CheckboxField,
  checkboxClass,
  FieldErrorsContext,
  fieldId,
  selectClass,
  TextField,
  useField,
} from "@/features/eggs/form-fields";
import { type NodeOptions, useAllNodes } from "@/features/nodes/node-queries";
import { formatAddress } from "@/features/servers/server-ui";
import {
  BACKUPS_POINTER,
  BackupChoice,
  type BackupSelection,
  backupRequest,
  NO_BACKUPS,
  sameChoice,
  selectableBackups,
  transferBackupsQueryOptions,
  useTransferBackups,
} from "@/features/transfers/backup-choice";
import {
  AUTO_COUNT_MAX,
  type AutoDraft,
  autoDraftErrors,
  autoRequest,
  EMPTY_AUTO,
  repositoryRefusal,
  type Transfer,
  type TransferCreate,
} from "@/features/transfers/transfer-model";
import { type AdminServer, ApiError, api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText, idempotencyKey, pointerErrors } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/**
 * Texts for the problems the start and batch routes answer beyond the catalog
 * text. `servers` are the ones of a batch, whose refusal names one of them.
 */
export function useTransferFailureText() {
  const { t, i18n } = useLingui();
  return (
    error: unknown,
    fallback: string,
    servers: readonly { id: string; name: string }[] = [],
  ): string => {
    if (error instanceof ApiError) {
      // A setting of the server, not a field of the form (TASK-0731).
      if (error.fieldErrors.some((field) => field.pointer === "/force_outgoing_ip")) {
        const text = t`The target node cannot force the outgoing IP of this server, because its Docker runs without root rights. Turn it off in the allocations of the server, or choose another node.`;
        const name = servers.find((server) => error.detail?.includes(server.id))?.name;
        return name === undefined ? text : t`${name}: ${text}`;
      }
      switch (error.code) {
        case "server_busy":
          return t`A backup, restore, prune or backup download of the server is running. Try again when it has finished.`;
        case "server_transferring":
          return t`The server already has a transfer that has not finished.`;
        case "backup_locked":
          return t`A locked backup is not in the selection. Select it, or unlock it first. Nothing was started.`;
        case "forbidden":
          return t`You need the transfer permission on the server's node and on the target node.`;
        default:
          break;
      }
    }
    return failureText(i18n, error, fallback);
  };
}

/**
 * The target node select: other nodes only; offline nodes and nodes without
 * admin.servers.transfer (D2: needed on the target too, SPEC-0010 D4) are
 * listed but not selectable. Every page of nodes is offered (review F3);
 * loading, failure and missing admin.nodes.read are their own states.
 */
export function TargetNodeSelect({
  pointer,
  source,
  excludeNodeId,
  value,
  onChange,
}: {
  pointer: string;
  source: NodeOptions;
  excludeNodeId: string | undefined;
  value: string;
  onChange: (value: string) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const { id, error, errorId, hintId } = useField(pointer);
  const candidates = source.nodes.filter((node) => node.id !== excludeNodeId);
  const mayTarget = (nodeId: string) => canPerform(user, "admin.servers.transfer", { nodeId });
  let hint: ReactNode;
  if (!source.allowed) {
    hint = <Trans>Choosing a target node needs the permission to see nodes.</Trans>;
  } else if (source.failed) {
    hint = <Trans>The nodes could not be loaded.</Trans>;
  } else if (source.loading) {
    hint = <Trans>Loading the nodes…</Trans>;
  } else if (candidates.length === 0) {
    hint = <Trans>There is no other node. Add a node first.</Trans>;
  } else {
    hint = <Trans>Only online nodes you may move servers to can be chosen.</Trans>;
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{t`Target node`}</Label>
      <select
        id={id}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        className={selectClass}
        // TASK-0311: stays enabled while the nodes load (the hint says so),
        // so the sheet can open with focus here; the options fill in later.
        disabled={!source.allowed || source.failed}
        aria-busy={source.loading || undefined}
        aria-invalid={error !== undefined}
        aria-describedby={[hintId, error !== undefined ? errorId : ""].join(" ").trim()}
      >
        <option value="">{t`Choose a node`}</option>
        {candidates.map((node) => {
          const permitted = mayTarget(node.id);
          const online = node.status === "online";
          return (
            <option key={node.id} value={node.id} disabled={!online || !permitted}>
              {!permitted
                ? t`${node.name} (no transfer permission)`
                : online
                  ? node.name
                  : t`${node.name} (offline)`}
            </option>
          );
        })}
      </select>
      <p
        id={hintId}
        role={source.loading ? "status" : undefined}
        className={
          source.failed
            ? "text-sm break-words text-destructive"
            : "text-sm break-words text-muted-foreground"
        }
        data-nodes={
          !source.allowed
            ? "forbidden"
            : source.failed
              ? "failed"
              : source.loading
                ? "loading"
                : "ready"
        }
      >
        {hint}
      </p>
      {source.failed && <RetryButton className="w-fit" onRetry={source.retry} />}
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

/** Optional bounds of the automatic allocation choice (AutoAllocationRequest). */
export function AutoAllocationFields({
  prefix,
  draft,
  onChange,
}: {
  prefix: string;
  draft: AutoDraft;
  onChange: (draft: AutoDraft) => void;
}) {
  const { t } = useLingui();
  return (
    <div className="grid min-w-0 gap-3 sm:grid-cols-2">
      <TextField
        pointer={`${prefix}/ip`}
        label={t`IP address (optional)`}
        hint={t`Empty: any address of the target node.`}
        value={draft.ip}
        onChange={(ip) => onChange({ ...draft, ip })}
        mono
        maxLength={45}
        className="sm:col-span-2"
      />
      <TextField
        pointer={`${prefix}/port_start`}
        label={t`Lowest port (optional)`}
        value={draft.portStart}
        onChange={(portStart) => onChange({ ...draft, portStart })}
        inputMode="numeric"
      />
      <TextField
        pointer={`${prefix}/port_end`}
        label={t`Highest port (optional)`}
        value={draft.portEnd}
        onChange={(portEnd) => onChange({ ...draft, portEnd })}
        inputMode="numeric"
      />
      <CheckboxField
        pointer={`${prefix}/dedicated_ip`}
        label={t`Only addresses no other server uses`}
        checked={draft.dedicatedIp}
        onChange={(dedicatedIp) => onChange({ ...draft, dedicatedIp })}
        className="sm:col-span-2"
      />
    </div>
  );
}

type AllocationMode = "auto" | "explicit";

function TransferForm({
  admin,
  onStarted,
}: {
  admin: AdminServer;
  onStarted: (transfer: Transfer) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const user = useCurrentUser();
  const failureFor = useTransferFailureText();
  const server = admin.server;
  const queryClient = useQueryClient();
  const nodeSource = useAllNodes();
  const currentCount = admin.allocations?.length ?? 0;
  // The automatic choice sends `count` = the server's allocations (1–20); the
  // panel takes it as is (TASK-0105), so a larger server chooses them itself.
  const autoPossible = currentCount <= AUTO_COUNT_MAX;
  const [target, setTarget] = useState("");
  const [mode, setMode] = useState<AllocationMode>(autoPossible ? "auto" : "explicit");
  const [auto, setAuto] = useState<AutoDraft>(EMPTY_AUTO);
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [primary, setPrimary] = useState<string | null>(null);
  const backups = useTransferBackups(server);
  const [selection, setSelection] = useState<BackupSelection>(NO_BACKUPS);
  const [startAfter, setStartAfter] = useState(false);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const lastKey = useRef<{ key: string; body: string } | undefined>(undefined);
  // listNodeAllocations needs admin.nodes.read on the target node (review F2).
  const canListFree = canPerform(
    user,
    "admin.nodes.read",
    target !== "" ? { nodeId: target } : undefined,
  );
  const free = useInfiniteQuery({
    ...nodeAllocationsQueryOptions(target, { ip: "", port: "", assigned: "free" }),
    enabled: canListFree && mode === "explicit" && target !== "",
  });
  const freeAllocations = (free.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (allocation) => allocation.held_by_server_id === null,
  );
  const effectivePrimary =
    primary !== null && chosen.has(primary) ? primary : ([...chosen][0] ?? null);

  function pointerText(pointer: string): string | undefined {
    switch (pointer) {
      case "/target_node_id":
        return t`Choose another node that is online.`;
      case "/allocations/primary_id":
        return t`Choose at least one free allocation of the target node.`;
      case "/allocations/additional_ids":
        return t`One of the chosen allocations cannot be used.`;
      case "/allocations/auto/ip":
        return t`Enter an IP address of the target node, or leave it empty.`;
      case "/allocations/auto/port_start":
      case "/allocations/auto/port_end":
        return t`Enter ports from 1 to 65,535, the highest not below the lowest.`;
      case BACKUPS_POINTER:
        return t`This panel cannot move a selection of the backups yet. Select all of them or none. Nothing was started.`;
      default:
        if (pointer.startsWith(`${BACKUPS_POINTER}/`)) {
          return t`One of the selected backups is no longer on the node. Close the dialog and open it again.`;
        }
        if (/^\/allocations\/additional_ids\/\d+$/.test(pointer)) {
          return t`One of the chosen allocations cannot be used.`;
        }
        return undefined;
    }
  }

  function focusFirst(map: Map<string, string>) {
    const first = [...map.keys()][0];
    if (first === undefined) return;
    const pointer = first.startsWith("/allocations/additional_ids")
      ? "/allocations/primary_id"
      : first.startsWith(BACKUPS_POINTER)
        ? BACKUPS_POINTER
        : first;
    document.getElementById(fieldId(formId, pointer))?.focus();
  }

  /**
   * Reads the backups again before a selection is sent: the panel deletes what
   * the selection does not name, also a backup that this dialog never showed.
   */
  async function selectionHolds(): Promise<boolean> {
    if (!selection.take || selection.left.size === 0) return true;
    const read = await attempt(
      async () =>
        await queryClient.fetchQuery({ ...transferBackupsQueryOptions(server.id), staleTime: 0 }),
      { onError: () => undefined },
    );
    if (read === undefined) {
      setFormError(
        t`The backups could not be checked once more before the start. Nothing was started. Try again.`,
      );
      return false;
    }
    const now = read.complete ? selectableBackups(read.backups, server.node_id) : [];
    if (sameChoice(backups.selectable, now)) return true;
    const text = t`The backups of this server have changed. Check the selection and start again. Nothing was started.`;
    if (now.length === 0) {
      // Without a list there is no field that could show it.
      setFormError(text);
      return false;
    }
    const changed = new Map([[BACKUPS_POINTER, text]]);
    setErrors(changed);
    focusFirst(changed);
    return false;
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const local = new Map<string, string>();
    if (target === "") local.set("/target_node_id", t`Choose the node to move the server to.`);
    if (mode === "explicit" && effectivePrimary === null) {
      local.set("/allocations/primary_id", pointerText("/allocations/primary_id") ?? "");
    }
    if (mode === "auto") {
      for (const field of autoDraftErrors(auto)) {
        const pointer = `/allocations/auto/${field}`;
        local.set(pointer, pointerText(pointer) ?? "");
      }
    }
    setErrors(local);
    if (local.size > 0) {
      focusFirst(local);
      return;
    }
    const body: TransferCreate = {
      target_node_id: target,
      allocations:
        mode === "auto" && autoPossible
          ? { auto: autoRequest(auto, currentCount) }
          : {
              primary_id: effectivePrimary ?? "",
              additional_ids: [...chosen].filter((id) => id !== effectivePrimary),
            },
      ...backupRequest(selection, backups.selectable),
      start_on_completion: startAfter,
    };
    setPending(true);
    if (!(await selectionHolds())) {
      setPending(false);
      return;
    }
    try {
      const transfer = await unwrap(
        api.POST("/api/application/servers/{server_id}/transfer", {
          params: {
            path: { server_id: server.id },
            header: { "Idempotency-Key": idempotencyKey(lastKey, body) },
          },
          body,
        }),
      );
      await onStarted(transfer);
    } catch (error) {
      // A refused selection can mean that the list is out of date.
      void queryClient.invalidateQueries({ queryKey: backupKeys.admin() });
      const mapped = pointerErrors(error, pointerText);
      setErrors(mapped.errors);
      focusFirst(mapped.errors);
      if (mapped.errors.size === 0 || mapped.unmapped) {
        // The switch it points at is not there when the backups are listed one by one.
        setFormError(
          repositoryRefusal(i18n, error, [server]) ??
            failureFor(error, t`The transfer could not be started. Try again.`),
        );
      }
    } finally {
      setPending(false);
    }
  }

  const modeName = `${formId}-mode`;
  const primaryField = fieldId(formId, "/allocations/primary_id");
  const primaryError = errors.get("/allocations/primary_id");
  return (
    <FieldErrorsContext.Provider value={{ formId, errors }}>
      {/* TASK-0304 (density rule 7): a long form that needs the page behind
          it, so a side sheet: only the body scrolls, the footer stays. */}
      <form
        className="flex min-h-0 min-w-0 flex-1 flex-col"
        onSubmit={(event) => void submit(event)}
        noValidate
      >
        <SideSheetBody className="gap-5" onFocus={revealFocused}>
          <TargetNodeSelect
            pointer="/target_node_id"
            source={nodeSource}
            excludeNodeId={server.node_id}
            value={target}
            onChange={(value) => {
              setTarget(value);
              setChosen(new Set());
              setPrimary(null);
            }}
          />

          <fieldset className="flex min-w-0 flex-col gap-3">
            <legend className="mb-2 text-sm leading-none font-medium">{t`Allocations on the target node`}</legend>
            <p className="text-sm break-words text-muted-foreground">
              {currentCount === 1
                ? t`The server has 1 allocation now. Its allocations stay reserved on the current node until the transfer has ended.`
                : t`The server has ${currentCount} allocations now. Its allocations stay reserved on the current node until the transfer has ended.`}
            </p>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="radio"
                name={modeName}
                className={checkboxClass}
                checked={mode === "auto"}
                disabled={!autoPossible}
                aria-describedby={!autoPossible ? `${modeName}-auto-reason` : undefined}
                onChange={() => setMode("auto")}
              />
              <Trans>Choose automatically, as many as the server has</Trans>
            </label>
            {!autoPossible && (
              <p
                id={`${modeName}-auto-reason`}
                className="text-sm break-words text-muted-foreground"
                data-reason="auto-count"
              >
                {t`The automatic choice picks at most 20 allocations, and this server has ${currentCount}. Choose its allocations yourself.`}
              </p>
            )}
            {mode === "auto" && (
              <div className="min-w-0 sm:ps-6">
                <AutoAllocationFields prefix="/allocations/auto" draft={auto} onChange={setAuto} />
              </div>
            )}
            <label className="flex items-center gap-2 text-sm">
              <input
                type="radio"
                name={modeName}
                className={checkboxClass}
                checked={mode === "explicit"}
                disabled={!canListFree}
                onChange={() => setMode("explicit")}
              />
              <Trans>Choose free allocations of the target node</Trans>
            </label>
            {!canListFree && (
              <p className="text-sm break-words text-muted-foreground">
                <Trans>Choosing allocations needs the permission to see the target node.</Trans>
              </p>
            )}
            {mode === "explicit" && (
              <fieldset
                id={primaryField}
                tabIndex={-1}
                aria-describedby={primaryError !== undefined ? `${primaryField}-error` : undefined}
                className="flex min-w-0 flex-col gap-2 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring sm:ps-6"
              >
                <legend className="sr-only">{t`Free allocations`}</legend>
                {target === "" ? (
                  <p className="text-sm text-muted-foreground">
                    <Trans>Choose the target node first.</Trans>
                  </p>
                ) : free.isPending ? (
                  <p role="status" className="text-sm text-muted-foreground">
                    <Trans>Loading the free allocations…</Trans>
                  </p>
                ) : free.isError ? (
                  <p className="text-sm text-destructive">
                    <Trans>The free allocations could not be loaded.</Trans>
                  </p>
                ) : freeAllocations.length === 0 ? (
                  <p className="text-sm break-words text-muted-foreground">
                    <Trans>
                      The target node has no free allocation. Choose automatically instead.
                    </Trans>
                  </p>
                ) : (
                  <ul className="flex max-h-60 min-w-0 flex-col gap-2 overflow-y-auto">
                    {freeAllocations.map((allocation) => {
                      const address = formatAddress(allocation.ip, allocation.port);
                      const selected = chosen.has(allocation.id);
                      return (
                        <li
                          key={allocation.id}
                          className="flex min-w-0 flex-wrap items-center gap-3"
                        >
                          <label className="flex min-w-0 items-center gap-2 text-sm">
                            <input
                              type="checkbox"
                              className={checkboxClass}
                              checked={selected}
                              onChange={(event) => {
                                const next = new Set(chosen);
                                if (event.currentTarget.checked) next.add(allocation.id);
                                else next.delete(allocation.id);
                                setChosen(next);
                              }}
                            />
                            <span translate="no" className="font-mono break-all tabular-nums">
                              {address}
                            </span>
                          </label>
                          <label className="flex items-center gap-2 text-sm">
                            <input
                              type="radio"
                              name={`${formId}-primary`}
                              className={checkboxClass}
                              checked={selected && effectivePrimary === allocation.id}
                              disabled={!selected}
                              onChange={() => setPrimary(allocation.id)}
                              aria-label={t`Primary: ${address}`}
                            />
                            <Trans>Primary</Trans>
                          </label>
                        </li>
                      );
                    })}
                  </ul>
                )}
                {free.hasNextPage && (
                  <LoadMoreButton pending={free.isFetchingNextPage} onLoad={free.fetchNextPage}>
                    <Trans>Load more allocations</Trans>
                  </LoadMoreButton>
                )}
                {primaryError !== undefined && (
                  <p id={`${primaryField}-error`} className="text-sm break-words text-destructive">
                    {primaryError}
                  </p>
                )}
              </fieldset>
            )}
          </fieldset>

          <BackupChoice source={backups} selection={selection} onChange={setSelection} />
          <CheckboxField
            pointer="/start_on_completion"
            label={t`Start the server on the target node when the transfer succeeded`}
            hint={t`The server is stopped on the current node for the whole transfer. After a failure or a cancel it stays stopped there.`}
            checked={startAfter}
            onChange={setStartAfter}
          />

          {formError !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {formError}
            </p>
          )}
        </SideSheetBody>
        <SideSheetFooter>
          <SideSheetClose render={<Button type="button" variant="outline" />}>
            <Trans>Cancel</Trans>
          </SideSheetClose>
          <Button size="wrap" type="submit" aria-busy={pending} aria-disabled={pending}>
            {pending ? <Trans>Starting…</Trans> : <Trans>Start transfer</Trans>}
          </Button>
        </SideSheetFooter>
      </form>
    </FieldErrorsContext.Provider>
  );
}

export function StartTransferDialog({
  admin,
  disabled,
  finalFocus,
  onStarted,
}: {
  admin: AdminServer;
  disabled: boolean;
  /** Where focus goes when the dialog closes after a start (the trigger is gone then). */
  finalFocus: RefObject<HTMLElement | null>;
  onStarted: (transfer: Transfer) => Promise<void>;
}) {
  const { t } = useLingui();
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const started = useRef(false);
  const name = admin.server.name;
  return (
    <SideSheet
      open={open}
      onOpenChange={(next) => {
        if (next) started.current = false;
        setOpen(next);
      }}
    >
      <SideSheetTrigger
        ref={triggerRef}
        disabled={disabled}
        render={<Button variant="outline" size="wrap" className="self-start" />}
      >
        <ArrowRightLeftIcon aria-hidden="true" />
        <Trans>Move to another node</Trans>
      </SideSheetTrigger>
      <SideSheetContent
        ref={sheetRef}
        size="md"
        // TASK-0311: open in the first field (the target node), as the other
        // form sheets do (TASK-0306).
        initialFocus={() => firstSheetField(sheetRef.current)}
        finalFocus={() => (started.current ? finalFocus.current : triggerRef.current) ?? true}
      >
        <SideSheetHeader>
          <SideSheetTitle>{t`Move ${name} to another node`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>
              The server is stopped, its data is copied to the target node and checked there; only
              then does the server switch nodes. Until the commit starts you can cancel.
            </Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        {open && (
          <TransferForm
            admin={admin}
            onStarted={async (transfer) => {
              started.current = true;
              setOpen(false);
              await onStarted(transfer);
            }}
          />
        )}
      </SideSheetContent>
    </SideSheet>
  );
}
