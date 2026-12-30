// Admin transfer pages (SPEC-0011 AC-07, D12, D35(8); P-SRV-07, P-BASE-09):
// `/admin/transfers` (every transfer, filtered by state), `/admin/transfers/new`
// (a batch of up to 100 servers to one node) and
// `/admin/transfers/batches/$batchId` (the batch summary, its transfers and
// batch cancel). Reading needs admin.servers.read, changes
// admin.servers.transfer; the panel decides every request (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ArrowLeftRightIcon, PlusIcon, SearchIcon, XIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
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
import { SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { FilterBar, FilterSelect } from "@/features/admin/admin-filters";
import {
  AdminQueryFrame,
  BackLink,
  flushListClass,
  ListSkeleton,
  NoAccess,
  rowLinkClass,
  stackedLines,
  useNumber,
} from "@/features/admin/admin-ui";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import {
  CheckboxField,
  checkboxClass,
  FieldErrorsContext,
  fieldId,
} from "@/features/eggs/form-fields";
import { useAllNodes } from "@/features/nodes/node-queries";
import { Progress } from "@/features/resources/resource-ui";
import { ErrorCodeDisclosure } from "@/features/servers/power-controls";
import { RepositoryChoice } from "@/features/transfers/repository-choice";
import {
  AutoAllocationFields,
  TargetNodeSelect,
  useTransferFailureText,
} from "@/features/transfers/transfer-dialog";
import {
  type AutoDraft,
  autoDraftErrors,
  autoRequest,
  BATCH_MAX_SERVERS,
  EMPTY_AUTO,
  progressPercent,
  REPOSITORY_POINTER,
  repositoryRefusal,
  STATE_LABELS,
  type TransferBatch,
  type TransferBatchCreate,
  type TransferState,
} from "@/features/transfers/transfer-model";
import {
  type TransferListFilter,
  transferBatchQueryOptions,
  transferKeys,
  transferListQueryOptions,
} from "@/features/transfers/transfer-queries";
import { parseTransferFilter, TRANSFER_FILTERS } from "@/features/transfers/transfer-search";
import { NodeNamesHint, TransferStateBadge, useNodeName } from "@/features/transfers/transfer-ui";
import { api, unwrap } from "@/lib/api";
import { idempotencyKey, pointerErrors } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { isImeComposing } from "@/lib/keyboard";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useEditedFormGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

const stack = stackedLines;

const FILTERS = TRANSFER_FILTERS;

/**
 * Servers by ID from the first admin list page: the name (an unlisted server
 * shows its ID) and the current node, when listed.
 */
function useServerLookup() {
  const servers = useInfiniteQuery(adminServerListQueryOptions(""));
  const byId = new Map(
    (servers.data?.pages.flatMap((page) => page.data) ?? []).map((server) => [server.id, server]),
  );
  return {
    name: (serverId: string) => byId.get(serverId)?.name ?? serverId,
    nodeId: (serverId: string) => byId.get(serverId)?.node_id,
  };
}

function ServerLink({ serverId, name }: { serverId: string; name: string }) {
  return (
    <Link
      to="/admin/servers/$serverId"
      params={{ serverId }}
      className={cn(rowLinkClass, "inline-block py-0.5")}
    >
      {name}
    </Link>
  );
}

export function TransfersPage({
  filter,
  onFilter,
}: {
  filter: TransferListFilter;
  onFilter: (filter: TransferListFilter) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const captionId = useId();
  const allowed = canPerform(user, "admin.servers.read");
  const transfers = useInfiniteQuery({
    ...transferListQueryOptions(filter, ""),
    enabled: allowed,
  });
  const nodeName = useNodeName();
  const servers = useServerLookup();
  const serverName = servers.name;
  const filterLabel = (value: TransferListFilter): string =>
    value === "active"
      ? t`Not finished`
      : value === "all"
        ? t`All transfers`
        : i18n._(STATE_LABELS[value]);
  const list = transfers.data?.pages.flatMap((page) => page.data);
  return (
    <>
      <PageHeader
        title={t`Transfers`}
        description={
          <Trans>Servers moving between nodes, and the transfers that already ended.</Trans>
        }
        action={
          canPerform(user, "admin.servers.transfer") ? (
            <Link to="/admin/transfers/new" className={buttonVariants({})}>
              <PlusIcon aria-hidden="true" />
              <Trans>Move servers</Trans>
            </Link>
          ) : undefined
        }
      />
      {!allowed ? (
        <NoAccess>
          <Trans>You do not have permission to see transfers.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-4">
          <FilterBar label={t`Filter the transfers`}>
            <FilterSelect
              label={t`Show`}
              className="flex-[1_1_100%] sm:w-60"
              value={filter}
              onChange={(event) => onFilter(parseTransferFilter(event.currentTarget.value))}
            >
              {FILTERS.map((value) => (
                <option key={value} value={value}>
                  {filterLabel(value)}
                </option>
              ))}
            </FilterSelect>
          </FilterBar>
          <div className="flex min-w-0 flex-col gap-3">
            <NodeNamesHint />
            <AdminQueryFrame
              query={{ ...transfers, data: list }}
              skeleton={<ListSkeleton />}
              loadingLabel={t`Loading transfers…`}
              errorTitle={t`The transfers could not be loaded`}
              noAccess={<Trans>You do not have permission to see transfers.</Trans>}
            >
              {(rows) =>
                rows.length === 0 ? (
                  <EmptyState
                    data-empty="transfers"
                    icon={<ArrowLeftRightIcon />}
                    title={
                      filter === "active" ? (
                        <Trans>No server is moving right now.</Trans>
                      ) : filter === "all" ? (
                        <Trans>No transfers yet</Trans>
                      ) : (
                        <Trans>No transfer matches this filter.</Trans>
                      )
                    }
                  />
                ) : (
                  // TASK-0311 (density rule 4): one table row per transfer —
                  // server, state (with the copy progress), route, start and
                  // the batch; below 48 rem the rows stack.
                  <div className={stack.container}>
                    <TableFrame aria-labelledby={captionId}>
                      <Table className={stack.table}>
                        <TableCaption id={captionId} className="sr-only">
                          {t`Transfers`}
                        </TableCaption>
                        <TableHeader sticky className={stack.head}>
                          <TableRow className="hover:bg-transparent">
                            <TableHead scope="col">{t`Server`}</TableHead>
                            <TableHead scope="col">{t`State`}</TableHead>
                            <TableHead scope="col">{t`Nodes`}</TableHead>
                            <TableHead scope="col">{t`Started`}</TableHead>
                            <TableHead scope="col">
                              <span className="sr-only">{t`Batch`}</span>
                            </TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody className={stack.body}>
                          {rows.map((transfer) => {
                            const percent = progressPercent(transfer);
                            const source = nodeName(transfer.source_node_id);
                            const target = nodeName(transfer.target_node_id);
                            return (
                              <TableRow
                                key={transfer.id}
                                className={stack.row}
                                data-transfer={transfer.id}
                              >
                                <TableHead
                                  scope="row"
                                  className={cn(
                                    stack.cell,
                                    stack.name,
                                    "min-w-44 py-2 text-sm font-normal whitespace-normal text-foreground",
                                  )}
                                >
                                  <ServerLink
                                    serverId={transfer.server_id}
                                    name={serverName(transfer.server_id)}
                                  />
                                </TableHead>
                                <TableCell className={stack.cell}>
                                  <TransferStateBadge state={transfer.state} />
                                  {/* P-12 (TASK-0298): a streaming transfer shows its bar. */}
                                  {percent !== undefined && transfer.state === "streaming" && (
                                    <div className="mt-1.5 w-40 max-w-full">
                                      <Progress
                                        label={t`Transfer progress of ${serverName(transfer.server_id)}`}
                                        permille={percent * 10}
                                      />
                                    </div>
                                  )}
                                </TableCell>
                                <TableCell className={cn(stack.cell, "break-words")}>
                                  {t`From ${source} to ${target}`}
                                </TableCell>
                                <TableCell
                                  className={cn(
                                    stack.cell,
                                    "whitespace-nowrap @max-3xl/rows:text-muted-foreground",
                                  )}
                                >
                                  <time dateTime={transfer.created_at}>
                                    {formatDateTime(transfer.created_at, i18n.locale)}
                                  </time>
                                </TableCell>
                                <TableCell
                                  className={cn(
                                    stack.cell,
                                    "whitespace-nowrap @max-3xl/rows:empty:hidden",
                                  )}
                                >
                                  {transfer.batch_id !== null && (
                                    <Link
                                      to="/admin/transfers/batches/$batchId"
                                      params={{ batchId: transfer.batch_id }}
                                      className="inline-block rounded-sm py-0.5 text-sm font-medium text-primary underline-offset-4 hover:underline @max-3xl/rows:py-[3px] @max-3xl/rows:text-[13px] pointer-coarse:py-2.5 pointer-coarse:@max-3xl/rows:py-1"
                                    >
                                      <Trans>Open the batch</Trans>
                                    </Link>
                                  )}
                                </TableCell>
                              </TableRow>
                            );
                          })}
                        </TableBody>
                      </Table>
                    </TableFrame>
                  </div>
                )
              }
            </AdminQueryFrame>
            {transfers.hasNextPage && (
              <LoadMoreButton
                pending={transfers.isFetchingNextPage}
                onLoad={transfers.fetchNextPage}
              >
                <Trans>Load more</Trans>
              </LoadMoreButton>
            )}
          </div>
        </div>
      )}
    </>
  );
}

export function NewTransferBatchPage() {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const failureFor = useTransferFailureText();
  const formId = useId();
  const searchId = useId();
  const allowed = canPerform(user, "admin.servers.transfer");
  const [query, setQuery] = useState("");
  const [draftQuery, setDraftQuery] = useState("");
  const servers = useInfiniteQuery({ ...adminServerListQueryOptions(query), enabled: allowed });
  const nodeSource = useAllNodes();
  const nodeName = useNodeName();
  // Chosen servers with their node (the target must differ) and name (refusals name it).
  const [selected, setSelected] = useState<Map<string, { nodeId: string; name: string }>>(
    new Map(),
  );
  /** The server IDs of the last request, in order: `/server_ids/N` points into it. */
  const sent = useRef<string[]>([]);
  const [target, setTarget] = useState("");
  const [auto, setAuto] = useState<AutoDraft>(EMPTY_AUTO);
  const [takeRepository, setTakeRepository] = useState(false);
  const [startAfter, setStartAfter] = useState(false);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const guard = useEditedFormGuard(pending);
  const lastKey = useRef<{ key: string; body: string } | undefined>(undefined);
  const listed = (servers.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (server) => server.deletion_state === null,
  );
  const full = selected.size >= BATCH_MAX_SERVERS;
  const n = useNumber();

  function pointerText(pointer: string, code = "validation_failed"): string | undefined {
    if (pointer === "/target_node_id") return t`Choose another node that is online.`;
    if (pointer === "/server_ids") return t`Choose from 1 to 100 servers.`;
    const entry = /^\/server_ids\/(\d+)$/.exec(pointer);
    if (entry !== null) {
      // The batch is refused with that server's problem (D12): name the server.
      const id = sent.current[Number(entry[1])];
      const name = id === undefined ? undefined : (selected.get(id)?.name ?? id);
      const text =
        code === "validation_failed"
          ? t`It must be on another node than the target.`
          : problemMessage(i18n, code);
      return name === undefined ? text : t`${name}: ${text}`;
    }
    if (/^\/allocation_strategy\/auto\/(port_start|port_end)$/.test(pointer)) {
      return t`Enter ports from 1 to 65,535, the highest not below the lowest.`;
    }
    if (pointer === "/allocation_strategy/auto/ip") {
      return t`Enter an IP address of the target node, or leave it empty.`;
    }
    return undefined;
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const local = new Map<string, string>();
    if (selected.size === 0) local.set("/server_ids", t`Choose at least one server.`);
    if (target === "") local.set("/target_node_id", t`Choose the node to move the servers to.`);
    const onTarget = [...selected.values()].filter((server) => server.nodeId === target);
    if (target !== "" && onTarget.length > 0) {
      local.set("/server_ids", t`Some chosen servers are already on the target node.`);
    }
    for (const field of autoDraftErrors(auto)) {
      const pointer = `/allocation_strategy/auto/${field}`;
      local.set(pointer, pointerText(pointer) ?? "");
    }
    setErrors(local);
    if (local.size > 0) {
      const first = [...local.keys()][0] ?? "";
      document.getElementById(fieldId(formId, first))?.focus();
      return;
    }
    sent.current = [...selected.keys()];
    const body: TransferBatchCreate = {
      server_ids: sent.current,
      target_node_id: target,
      allocation_strategy: { auto: autoRequest(auto) },
      take_node_local_repository: takeRepository,
      start_on_completion: startAfter,
    };
    setPending(true);
    try {
      const batch = await unwrap(
        api.POST("/api/application/transfers/batch", {
          params: { header: { "Idempotency-Key": idempotencyKey(lastKey, body) } },
          body,
        }),
      );
      queryClient.setQueryData(transferKeys.batch(batch.id), batch);
      await queryClient.invalidateQueries({ queryKey: transferKeys.all });
      await navigate({
        to: "/admin/transfers/batches/$batchId",
        params: { batchId: batch.id },
        ignoreBlocker: true,
      });
    } catch (error) {
      const chosen = sent.current.map((id) => ({ id, name: selected.get(id)?.name ?? id }));
      const fieldErrors = pointerErrors(error, (pointer, code) =>
        pointer === REPOSITORY_POINTER
          ? repositoryRefusal(i18n, error, chosen)
          : pointerText(pointer, code),
      );
      // Entry errors (`/server_ids/3`) are shown together on the server group.
      const next = new Map<string, string>();
      for (const [pointer, text] of fieldErrors.errors) {
        const key = /^\/server_ids\/\d+$/.test(pointer) ? "/server_ids" : pointer;
        const before = next.get(key);
        next.set(key, before === undefined ? text : `${before} ${text}`);
      }
      setErrors(next);
      const first = [...next.keys()][0];
      if (first !== undefined) document.getElementById(fieldId(formId, first))?.focus();
      if (next.size === 0 || fieldErrors.unmapped) {
        setFormError(failureFor(error, t`The servers could not be moved. Try again.`, chosen));
      }
    } finally {
      setPending(false);
    }
  }

  const serversField = fieldId(formId, "/server_ids");
  const serversError = errors.get("/server_ids");
  return (
    <>
      <BackLink to="/admin/transfers">
        <Trans>All transfers</Trans>
      </BackLink>
      <PageHeader title={t`Move servers`} />
      {!allowed ? (
        <NoAccess>
          <Trans>You do not have permission to move servers.</Trans>
        </NoAccess>
      ) : (
        <FieldErrorsContext.Provider value={{ formId, errors }}>
          <form
            // TASK-0304 (density rule 3): servers and target side by side from 1280 px.
            className="card-row grid min-w-0 gap-5 xl:grid-cols-2"
            {...guard}
            onSubmit={(event) => void submit(event)}
            noValidate
          >
            <SectionCard
              title={t`Servers`}
              description={
                <Trans>
                  Up to 100 servers. Each one gets as many allocations on the target node as it has
                  now. Only as many transfers per node run at the same time as the setting
                  “Concurrent transfers per node” allows; the others wait.
                </Trans>
              }
            >
              <div className="flex min-w-0 flex-wrap items-end gap-2">
                <div className="flex min-w-0 flex-1 flex-col gap-2">
                  <Label htmlFor={searchId}>{t`Search servers`}</Label>
                  <Input
                    id={searchId}
                    value={draftQuery}
                    onChange={(event) => setDraftQuery(event.currentTarget.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") {
                        // Enter searches instead of submitting the transfer form.
                        event.preventDefault();
                        // The Enter that confirms an IME composition does not search.
                        if (isImeComposing(event.nativeEvent)) return;
                        setQuery(draftQuery.trim());
                      }
                    }}
                    className="h-10"
                    autoComplete="off"
                  />
                </div>
                <Button type="button" variant="outline" onClick={() => setQuery(draftQuery.trim())}>
                  <SearchIcon aria-hidden="true" />
                  <Trans>Search</Trans>
                </Button>
              </div>
              <fieldset
                id={serversField}
                tabIndex={-1}
                aria-describedby={`${serversField}-count${serversError !== undefined ? ` ${serversField}-error` : ""}`}
                className="flex min-w-0 flex-col gap-2 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                <legend className="sr-only">{t`Servers to move`}</legend>
                <AdminQueryFrame
                  query={{ ...servers, data: servers.data === undefined ? undefined : listed }}
                  loadingLabel={t`Loading servers…`}
                  errorTitle={t`The servers could not be loaded`}
                >
                  {(rows) =>
                    rows.length === 0 ? (
                      <p className="text-sm text-muted-foreground">
                        {query === "" ? (
                          <Trans>There is no server to move.</Trans>
                        ) : (
                          <Trans>No server matches.</Trans>
                        )}
                      </p>
                    ) : (
                      <ul className="flex max-h-80 min-w-0 flex-col gap-2 overflow-y-auto">
                        {rows.map((server) => {
                          const checked = selected.has(server.id);
                          const node = nodeName(server.node_id);
                          // D12: the key is needed on every server's node.
                          const permitted = canPerform(user, "admin.servers.transfer", {
                            nodeId: server.node_id,
                          });
                          return (
                            <li key={server.id} className="min-w-0">
                              <label className="flex min-w-0 items-start gap-2 text-sm">
                                <input
                                  type="checkbox"
                                  className={`${checkboxClass} mt-0.5`}
                                  checked={checked}
                                  disabled={(!checked && full) || !permitted}
                                  onChange={(event) => {
                                    const next = new Map(selected);
                                    if (event.currentTarget.checked) {
                                      next.set(server.id, {
                                        nodeId: server.node_id,
                                        name: server.name,
                                      });
                                    } else next.delete(server.id);
                                    setSelected(next);
                                  }}
                                />
                                <span className="flex min-w-0 flex-col">
                                  <span className="font-medium wrap-anywhere">{server.name}</span>
                                  <span className="break-words text-muted-foreground">
                                    {permitted
                                      ? t`On ${node}`
                                      : t`On ${node} · no transfer permission there`}
                                  </span>
                                </span>
                              </label>
                            </li>
                          );
                        })}
                      </ul>
                    )
                  }
                </AdminQueryFrame>
                {servers.hasNextPage && (
                  <LoadMoreButton
                    pending={servers.isFetchingNextPage}
                    onLoad={servers.fetchNextPage}
                  >
                    <Trans>Load more servers</Trans>
                  </LoadMoreButton>
                )}
                <p id={`${serversField}-count`} className="text-sm text-muted-foreground">
                  {t`${n(selected.size)} of at most ${n(BATCH_MAX_SERVERS)} servers chosen`}
                </p>
                {serversError !== undefined && (
                  <p id={`${serversField}-error`} className="text-sm break-words text-destructive">
                    {serversError}
                  </p>
                )}
              </fieldset>
            </SectionCard>

            <SectionCard title={t`Target`}>
              <TargetNodeSelect
                pointer="/target_node_id"
                source={nodeSource}
                excludeNodeId={undefined}
                value={target}
                onChange={setTarget}
              />
              <fieldset className="flex min-w-0 flex-col gap-3">
                <legend className="mb-3 text-sm leading-snug font-medium">
                  {t`Allocations on the target node (optional bounds)`}
                </legend>
                <AutoAllocationFields
                  prefix="/allocation_strategy/auto"
                  draft={auto}
                  onChange={setAuto}
                />
              </fieldset>
              <RepositoryChoice
                pointer={REPOSITORY_POINTER}
                checked={takeRepository}
                onChange={setTakeRepository}
              />
              <CheckboxField
                pointer="/start_on_completion"
                label={t`Start each server on the target node when its transfer succeeded`}
                checked={startAfter}
                onChange={setStartAfter}
              />
            </SectionCard>

            {formError !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive xl:col-span-2">
                {formError}
              </p>
            )}
            <div className="flex flex-wrap gap-2 xl:col-span-2">
              <Button size="wrap" type="submit" aria-busy={pending} aria-disabled={pending}>
                {pending ? <Trans>Starting…</Trans> : <Trans>Start the transfers</Trans>}
              </Button>
              <Link to="/admin/transfers" className={buttonVariants({ variant: "outline" })}>
                <Trans>Cancel</Trans>
              </Link>
            </div>
          </form>
        </FieldErrorsContext.Provider>
      )}
    </>
  );
}

function batchRunning(batch: TransferBatch): boolean {
  return batch.summary.pending + batch.summary.active > 0;
}

/** States whose transfer the batch cancel still reaches (D35(8)). */
const BATCH_CANCELABLE: readonly TransferState[] = [
  "pending",
  "claimed",
  "source_stopped",
  "streaming",
  "verified",
];

export function TransferBatchPage({ batchId }: { batchId: string }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const n = useNumber();
  const batch = useQuery(transferBatchQueryOptions(batchId));
  const nodeName = useNodeName();
  const servers = useServerLookup();
  const serverName = servers.name;
  const [confirm, setConfirmState] = useState(false);
  const [status, setStatus] = useState("");
  // After a confirmed cancel the button is disabled or gone: focus the h1 (review F4).
  const confirmed = useRef(false);
  const setConfirm = (open: boolean) => {
    if (open) confirmed.current = false;
    setConfirmState(open);
  };
  const cancelEntries =
    batch.data?.transfers.filter((entry) => BATCH_CANCELABLE.includes(entry.state)) ?? [];
  const cancelable = cancelEntries.length > 0;
  // D35(8): the key on the target node and on every affected server's node
  // (a server not on the first admin page is left to the panel, S-01).
  const canTransfer =
    batch.data !== undefined &&
    canPerform(user, "admin.servers.transfer", { nodeId: batch.data.target_node_id }) &&
    cancelEntries.every((entry) => {
      const nodeId = servers.nodeId(entry.server_id);
      return nodeId === undefined || canPerform(user, "admin.servers.transfer", { nodeId });
    });
  return (
    <>
      <BackLink to="/admin/transfers">
        <Trans>All transfers</Trans>
      </BackLink>
      <PageHeader
        title={t`Transfer batch`}
        action={
          batch.isSuccess && canTransfer && batchRunning(batch.data) ? (
            <Button
              variant="destructive"
              disabled={!cancelable}
              aria-describedby={!cancelable ? "batch-cancel-reason" : undefined}
              onClick={() => setConfirm(true)}
            >
              <XIcon aria-hidden="true" />
              <Trans>Cancel the batch</Trans>
            </Button>
          ) : undefined
        }
      />
      <p role="status" className="mb-4 text-sm break-words empty:sr-only">
        {status}
      </p>
      <div className="flex min-w-0 flex-col gap-4">
        <NodeNamesHint />
        <AdminQueryFrame
          query={batch}
          loadingLabel={t`Loading the batch…`}
          errorTitle={t`The batch could not be loaded`}
          noAccess={<Trans>You do not have permission to see this batch.</Trans>}
          notFound={
            <Trans>
              This batch does not exist.{" "}
              <Link to="/admin/transfers" className="underline underline-offset-3">
                Back to all transfers
              </Link>
            </Trans>
          }
        >
          {(current) => {
            const target = nodeName(current.target_node_id);
            const summary = current.summary;
            const hidden = summary.total - current.transfers.length;
            return (
              <>
                {batchRunning(current) && !cancelable && (
                  <p id="batch-cancel-reason" className="text-sm break-words text-muted-foreground">
                    <Trans>
                      Every transfer that is still running is already being committed, so nothing
                      can be canceled any more.
                    </Trans>
                  </p>
                )}
                <SectionCard title={t`Summary`} description={t`To ${target}`}>
                  <dl
                    className="grid min-w-0 grid-cols-2 sm:grid-cols-4 xl:grid-cols-7 gap-x-6 gap-y-4"
                    data-summary="batch"
                  >
                    {(
                      [
                        [t`Servers`, summary.total],
                        [t`Waiting`, summary.pending],
                        [t`Running`, summary.active],
                        [t`Done`, summary.done],
                        [t`Failed`, summary.failed],
                        [t`Canceled`, summary.canceled],
                        [t`Reverted`, summary.reverted],
                      ] as const
                    ).map(([label, value]) => (
                      <div
                        key={label}
                        className="flex min-w-0 flex-col gap-0.5 max-sm:first:col-span-2"
                      >
                        <dt className="text-xs break-words text-muted-foreground">{label}</dt>
                        <dd
                          className={cn(
                            "text-[1.375rem] leading-7 font-[650] tabular-nums",
                            value === 0 && "text-faint-foreground",
                          )}
                        >
                          {n(value)}
                        </dd>
                      </div>
                    ))}
                  </dl>
                </SectionCard>
                <SectionCard title={t`Transfers of the batch`}>
                  <ul aria-label={t`Transfers of the batch`} className={flushListClass}>
                    {current.transfers.map((entry) => (
                      <li
                        key={entry.transfer_id}
                        className="flex min-w-0 flex-col gap-1 py-3 last:pb-0"
                        data-transfer={entry.transfer_id}
                      >
                        <p className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                          <ServerLink
                            serverId={entry.server_id}
                            name={serverName(entry.server_id)}
                          />
                          <TransferStateBadge state={entry.state} />
                        </p>
                        {entry.error_code !== null && <ErrorLine code={entry.error_code} />}
                      </li>
                    ))}
                  </ul>
                  {hidden > 0 && (
                    <p className="text-sm break-words text-muted-foreground">
                      {t`${n(hidden)} more transfers are on nodes you cannot see; the summary counts them.`}
                    </p>
                  )}
                </SectionCard>
              </>
            );
          }}
        </AdminQueryFrame>
      </div>
      <SudoConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title={t`Cancel the batch?`}
        description={
          <Trans>
            Every transfer of the batch that has not reached its commit is canceled; those servers
            stay stopped on their current node. Transfers that are already being committed finish.
          </Trans>
        }
        confirmLabel={t`Cancel the batch`}
        pendingLabel={t`Canceling…`}
        dismissLabel={t`Keep running`}
        finalFocus={() =>
          confirmed.current ? (document.querySelector<HTMLElement>("main h1") ?? true) : true
        }
        onConfirm={async () => {
          const next = await unwrap(
            api.POST("/api/application/transfers/batches/{batch_id}/cancel", {
              params: { path: { batch_id: batchId } },
            }),
          );
          confirmed.current = true;
          queryClient.setQueryData(transferKeys.batch(batchId), next);
          setStatus(t`The batch is being canceled.`);
          await queryClient.invalidateQueries({ queryKey: transferKeys.all });
        }}
      />
    </>
  );
}

function ErrorLine({ code }: { code: string }) {
  const { i18n } = useLingui();
  // §3.2 (TASK-0298): the code only behind the "Error code" disclosure.
  return (
    <p className="text-sm break-words text-destructive">
      {problemMessage(i18n, code)} <ErrorCodeDisclosure code={code} />
    </p>
  );
}
