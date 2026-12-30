// The node's ports as one table grouped by address (SPEC-0005 § Behavior 1,
// AC-32; P-09): a group header per address ("6 Ports, 2 belegt"), columns port,
// alias, assignment, bound state and notes, a row action for the alias, the
// port flags (TASK-0593: show_port, is_locked) and delete, a bulk address
// change per address group (TASK-0593), and bulk selection of free ports with a sticky action bar. Below
// 48 rem of container width the table stacks (MWG responsive-table): the head
// row is hidden and every cell names its column through `data-label`.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { type UseInfiniteQueryResult, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  EyeOffIcon,
  LockIcon,
  PencilIcon,
  SearchIcon,
  StarIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import {
  type CSSProperties,
  type FormEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useId,
  useRef,
  useState,
} from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { RowMenu } from "@/components/ui/row-menu";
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
import { FilterBar, FilterField, FilterSelect } from "@/features/admin/admin-filters";
import { adminKeys, type NodeAllocationFilter } from "@/features/admin-servers/admin-queries";
import { ChangeAddressDialog } from "@/features/allocations/change-address-dialog";
import { ALIAS_MAX, groupByAddress } from "@/features/allocations/ports";
import { checkboxClass } from "@/features/eggs/form-fields";
import { Pill } from "@/features/resources/resource-ui";
import { formatAddress, MacvlanBadge } from "@/features/servers/server-ui";
import { type RemovalFocus, useRemovalFocus, useRowRemovalFocus } from "@/lib/action-focus";
import { type Allocation, ApiError, api, type Node, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const stack = {
  table: "@max-3xl/ports:block",
  head: "@max-3xl/ports:hidden",
  body: "@max-3xl/ports:block",
  group: "@max-3xl/ports:flex @max-3xl/ports:flex-wrap @max-3xl/ports:gap-x-3",
  row: "@max-3xl/ports:grid @max-3xl/ports:grid-cols-[auto_minmax(0,1fr)_auto] @max-3xl/ports:gap-x-3 @max-3xl/ports:gap-y-2.5 @max-3xl/ports:px-4 @max-3xl/ports:py-3.5",
  cell: "@max-3xl/ports:block @max-3xl/ports:min-w-0 @max-3xl/ports:p-0 @max-3xl/ports:pointer-coarse:py-0 @max-3xl/ports:text-start @max-3xl/ports:whitespace-normal",
  labelled:
    "@max-3xl/ports:col-span-3 @max-3xl/ports:flex @max-3xl/ports:items-baseline @max-3xl/ports:gap-3 @max-3xl/ports:before:w-20 @max-3xl/ports:before:shrink-0 @max-3xl/ports:before:text-xs @max-3xl/ports:before:font-normal @max-3xl/ports:before:text-muted-foreground @max-3xl/ports:before:content-[attr(data-label)]",
} as const;

export function PortsTable({
  node,
  editable,
  filter,
  onFilter,
  query,
  headingRef,
  onAnnounce,
}: {
  node: Node;
  /** Without it the table is for reading: no selection, no menus, no address change. */
  editable: boolean;
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
  query: UseInfiniteQueryResult<{ pages: { data: Allocation[] }[] }>;
  /** The section heading; it takes the focus when the bulk bar goes away. */
  headingRef: RefObject<HTMLHeadingElement | null>;
  onAnnounce: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const captionId = useId();
  const [draft, setDraft] = useState<NodeAllocationFilter>(filter);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // WCAG 2.2 SC 2.4.11 (TASK-0298): while the sticky bulk bar shows, every
  // focusable in the table keeps a bottom scroll margin of the bar's height
  // (plus its offset), so a row reached with Tab scrolls clear of the bar
  // instead of sitting under it. Measured, because the bar wraps on phones.
  const [barSpace, setBarSpace] = useState(0);
  const removal = useRemovalFocus(headingRef);
  const barObserver = useRef<ResizeObserver | null>(null);
  const barRef = useCallback((element: HTMLDivElement | null) => {
    barObserver.current?.disconnect();
    barObserver.current = null;
    if (element === null) {
      setBarSpace(0);
      return;
    }
    const measure = () => setBarSpace(Math.ceil(element.getBoundingClientRect().height) + 24);
    measure();
    if (typeof ResizeObserver !== "undefined") {
      barObserver.current = new ResizeObserver(measure);
      barObserver.current.observe(element);
    }
  }, []);
  const allocations = query.data?.pages.flatMap((page) => page.data) ?? [];
  const selectable = allocations.filter(
    (allocation) => allocation.server_id === null && allocation.held_by_server_id === null,
  );
  const visibleSelected = selectable.filter((allocation) => selected.has(allocation.id));
  const count = visibleSelected.length;
  const filtered = filter.ip !== "" || filter.port !== "" || filter.assigned !== "all";

  function reset() {
    setDraft({ ip: "", port: "", assigned: "all" });
    setSelected(new Set());
    onFilter({ ip: "", port: "", assigned: "all" });
  }

  async function refresh() {
    setSelected(new Set());
    await queryClient.invalidateQueries({ queryKey: adminKeys.nodeAllocations(node.id) });
  }

  function bulkDelete(): Promise<string | undefined> {
    return attempt(
      async (): Promise<string | undefined> => {
        const result = await unwrap(
          api.POST("/api/application/nodes/{node_id}/allocations/delete", {
            params: { path: { node_id: node.id } },
            body: { ids: visibleSelected.map((allocation) => allocation.id), ip: null },
          }),
        );
        onAnnounce(t`Ports deleted: ${result.deleted}.`);
        removal.removed();
        await refresh();
        return undefined;
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "allocation_in_use") {
            return t`Some of the selected ports are assigned to a server or still bound by a running container. Nothing was deleted.`;
          }
          return failureText(i18n, error, t`The ports could not be deleted. Try again.`);
        },
      },
    );
  }

  function toggle(id: string, on: boolean) {
    const next = new Set(selected);
    if (on) next.add(id);
    else next.delete(id);
    setSelected(next);
  }

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the ports…`}
        </p>
        <div className="flex flex-col divide-y rounded-xl border bg-card">
          <Skeleton className="mx-4 my-3 h-4 w-48 xl:mx-[23px]" />
          {[0, 1, 2, 3].map((row) => (
            <div key={row} className="flex items-center gap-4 px-4 py-3 xl:px-[23px]">
              <Skeleton className="size-4" />
              <Skeleton className="h-4 w-16" />
              <Skeleton className="h-4 w-32" />
              <Skeleton className="h-4 w-24" />
            </div>
          ))}
        </div>
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        title={<Trans>The ports could not be loaded</Trans>}
        error={query.error}
        fallback={t`Try again in a moment.`}
        onRetry={() => query.refetch()}
      />
    );
  } else if (allocations.length === 0) {
    body = filtered ? (
      <EmptyState
        data-empty="node-allocations"
        vignette="search"
        titleAs="h3"
        title={<Trans>No port matches the filter</Trans>}
        description={<Trans>Change the address, the port or what to show.</Trans>}
        action={
          <Button variant="outline" onClick={reset}>
            <Trans>Reset filters</Trans>
          </Button>
        }
      />
    ) : (
      <EmptyState
        data-empty="node-allocations"
        vignette="nodes"
        titleAs="h3"
        title={<Trans>No ports yet</Trans>}
        description={
          editable ? (
            <Trans>
              Servers on this node need ports so players can connect. Create them with “Create
              ports” above, for example 25565-25600 on the node's address.
            </Trans>
          ) : undefined
        }
      />
    );
  } else {
    const groups = groupByAddress(allocations);
    const allChecked = selectable.length > 0 && count === selectable.length;
    body = (
      <>
        <div
          className="@container/ports min-w-0 [&_:is(a,button,input,select,[tabindex])]:scroll-mb-(--bulk-bar-space)"
          style={{ "--bulk-bar-space": `${barSpace}px` } as CSSProperties}
          data-bulk-bar-space={barSpace}
        >
          <TableFrame
            role="region"
            aria-labelledby={captionId}
            tabIndex={0}
            className="[&_tbody_:is(a,button,input,select)]:scroll-mt-12"
          >
            <Table className={stack.table}>
              <TableCaption id={captionId} className="sr-only">
                {t`Ports of ${node.name}`}
              </TableCaption>
              <TableHeader sticky className={stack.head}>
                <TableRow className="hover:bg-transparent">
                  <TableHead scope="col" className="w-0 pe-0">
                    {editable && (
                      <input
                        type="checkbox"
                        className={cn(checkboxClass, "align-middle")}
                        checked={allChecked}
                        ref={(element) => {
                          if (element !== null) element.indeterminate = count > 0 && !allChecked;
                        }}
                        disabled={selectable.length === 0}
                        aria-label={t`Select all free ports shown`}
                        onChange={(event) =>
                          setSelected(
                            event.currentTarget.checked
                              ? new Set(selectable.map((allocation) => allocation.id))
                              : new Set(),
                          )
                        }
                      />
                    )}
                  </TableHead>
                  <TableHead scope="col">{t`Port`}</TableHead>
                  <TableHead scope="col">{t`Alias`}</TableHead>
                  <TableHead scope="col">{t`Assignment`}</TableHead>
                  <TableHead scope="col">{t`Container`}</TableHead>
                  <TableHead scope="col">{t`Notes`}</TableHead>
                  <TableHead scope="col" className="w-0">
                    {editable && <span className="sr-only">{t`Actions`}</span>}
                  </TableHead>
                </TableRow>
              </TableHeader>
              {groups.map((group) => (
                <TableBody key={group.ip} className={stack.body} data-address={group.ip}>
                  <TableRow className="bg-subtle hover:bg-subtle @max-3xl/ports:block">
                    <TableHead
                      scope="rowgroup"
                      colSpan={7}
                      className={cn(
                        "py-2 text-sm text-foreground",
                        stack.cell,
                        "@max-3xl/ports:px-4 @max-3xl/ports:py-2 @max-3xl/ports:pointer-coarse:py-2",
                      )}
                    >
                      <span className={cn("flex flex-wrap items-center gap-x-3", stack.group)}>
                        <span translate="no" className="font-semibold tabular-nums break-all">
                          {group.ip}
                        </span>
                        <span className="font-normal text-muted-foreground">
                          <Plural value={group.allocations.length} one="# port" other="# ports" />
                          {", "}
                          <Plural value={group.assigned} one="# assigned" other="# assigned" />
                        </span>
                        <span className="ms-auto self-center">
                          {editable && (
                            <ChangeAddressDialog
                              node={node}
                              ip={group.ip}
                              onChanged={refresh}
                              onAnnounce={onAnnounce}
                              doneFocus={headingRef}
                            />
                          )}
                        </span>
                      </span>
                    </TableHead>
                  </TableRow>
                  {group.allocations.map((allocation) => (
                    <PortRow
                      key={allocation.id}
                      node={node}
                      editable={editable}
                      allocation={allocation}
                      selected={selected.has(allocation.id)}
                      onSelect={(on) => toggle(allocation.id, on)}
                      onChanged={refresh}
                      onAnnounce={onAnnounce}
                      removal={removal}
                    />
                  ))}
                </TableBody>
              ))}
            </Table>
          </TableFrame>
        </div>
        {query.hasNextPage && (
          <div className="flex flex-wrap items-center gap-3">
            <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
              <Trans>Load more ports</Trans>
            </LoadMoreButton>
            <p className="text-sm text-muted-foreground">
              <Trans>The counts per address cover the ports loaded so far.</Trans>
            </p>
          </div>
        )}
        {count > 0 && (
          <div
            ref={barRef}
            data-bulk-bar=""
            className="sticky bottom-4 z-20 flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border border-border-strong bg-popover px-4 py-3 shadow-lg"
          >
            <p className="text-sm font-medium">
              <Plural value={count} one="# port selected" other="# ports selected" />
            </p>
            <div className="ms-auto flex flex-wrap gap-2">
              <Button
                variant="ghost"
                onClick={() => {
                  setSelected(new Set());
                  headingRef.current?.focus();
                }}
              >
                <XIcon aria-hidden="true" />
                <Trans>Clear selection</Trans>
              </Button>
              <ConfirmDialog
                trigger={
                  <>
                    <Trash2Icon aria-hidden="true" />
                    <Plural value={count} one="Delete # selected" other="Delete # selected" />
                  </>
                }
                triggerVariant="destructive"
                title={t`Delete ${count} ports?`}
                description={
                  <Trans>
                    The selected ports are removed from the node. If any of them is assigned in the
                    meantime, none is deleted.
                  </Trans>
                }
                confirmLabel={t`Delete`}
                pendingLabel={t`Deleting…`}
                destructive
                finalFocus={removal.finalFocus}
                onConfirm={bulkDelete}
              />
            </div>
          </div>
        )}
      </>
    );
  }

  return (
    <div className="flex min-w-0 flex-col gap-5">
      <FilterBar
        label={t`Filter the ports`}
        onReset={filtered && allocations.length > 0 ? reset : undefined}
      >
        <form
          className="contents"
          aria-label={t`Filter the ports`}
          onSubmit={(event) => {
            event.preventDefault();
            setSelected(new Set());
            onFilter(draft);
          }}
        >
          <FilterField
            label={t`Address`}
            htmlFor={`${formId}-ip`}
            className="flex-[1_1_100%] sm:w-60"
          >
            <Input
              id={`${formId}-ip`}
              name="ip"
              value={draft.ip}
              onChange={(event) => setDraft({ ...draft, ip: event.currentTarget.value })}
              autoComplete="off"
              spellCheck={false}
              className="h-10 tabular-nums"
            />
          </FilterField>
          <FilterField label={t`Port`} htmlFor={`${formId}-port`} className="sm:w-28">
            <Input
              id={`${formId}-port`}
              name="port"
              inputMode="numeric"
              value={draft.port}
              onChange={(event) => setDraft({ ...draft, port: event.currentTarget.value })}
              autoComplete="off"
              className="h-10 tabular-nums"
            />
          </FilterField>
          <Button type="submit" variant="outline" className="mt-5">
            <SearchIcon aria-hidden="true" />
            <Trans>Search</Trans>
          </Button>
          <FilterSelect
            label={t`Show`}
            name="assigned"
            className="flex-[1_1_100%] sm:w-44"
            value={draft.assigned}
            onChange={(event) => {
              // Like every select filter it applies at once; the text fields wait for Search.
              const assigned = event.currentTarget.value as NodeAllocationFilter["assigned"];
              setDraft({ ...draft, assigned });
              setSelected(new Set());
              onFilter({ ...filter, assigned });
            }}
          >
            <option value="all">{t`All`}</option>
            <option value="free">{t`Free only`}</option>
            <option value="assigned">{t`Assigned only`}</option>
          </FilterSelect>
        </form>
      </FilterBar>
      {body}
    </div>
  );
}

function PortRow({
  node,
  editable,
  allocation,
  selected,
  onSelect,
  onChanged,
  onAnnounce,
  removal,
}: {
  node: Node;
  editable: boolean;
  allocation: Allocation;
  selected: boolean;
  onSelect: (on: boolean) => void;
  onChanged: () => Promise<void>;
  onAnnounce: (message: string) => void;
  removal: RemovalFocus;
}) {
  const { t, i18n } = useLingui();
  const mayOpenServer = canPerform(useCurrentUser(), "admin.servers.read", { nodeId: node.id });
  const address = formatAddress(allocation.ip, allocation.port);
  const assigned = allocation.server_id !== null;
  const held = allocation.held_by_server_id !== null;
  const free = !assigned && !held;
  const dash = <span className="text-muted-foreground">–</span>;

  function remove(): Promise<string | undefined> {
    return attempt(
      async (): Promise<string | undefined> => {
        await unwrap(
          api.DELETE("/api/application/nodes/{node_id}/allocations/{allocation_id}", {
            params: { path: { node_id: node.id, allocation_id: allocation.id } },
          }),
        );
        onAnnounce(t`${address} deleted.`);
        removal.removed(allocation.id);
        await onChanged();
        return undefined;
      },
      {
        onError: (error) => {
          if (error instanceof ApiError && error.code === "allocation_in_use") {
            return t`The port is assigned to a server or still bound by a running container.`;
          }
          return failureText(i18n, error, t`The port could not be deleted. Try again.`);
        },
      },
    );
  }

  return (
    <TableRow
      className={stack.row}
      data-allocation={allocation.id}
      aria-selected={selected || undefined}
    >
      <TableCell
        className={cn(
          stack.cell,
          "w-0 pe-0 @max-3xl/ports:w-auto @max-3xl/ports:self-center",
          !editable && "@max-3xl/ports:hidden",
        )}
      >
        {free && editable ? (
          <input
            type="checkbox"
            className={cn(checkboxClass, "align-middle")}
            checked={selected}
            onChange={(event) => onSelect(event.currentTarget.checked)}
            aria-label={t`Select ${address}`}
          />
        ) : (
          editable && <span className="block size-4" />
        )}
      </TableCell>
      <TableHead
        scope="row"
        className={cn(
          stack.cell,
          "font-normal text-foreground @max-3xl/ports:self-center",
          !editable && "@max-3xl/ports:col-span-2",
        )}
      >
        <span className="flex flex-wrap items-center gap-2">
          <span translate="no" className="text-sm font-medium tabular-nums">
            <span className="sr-only">{allocation.ip}</span>:{allocation.port}
          </span>
          <MacvlanBadge kind={allocation.kind} />
          {allocation.is_locked === true && (
            <Pill tone="warn" data-badge="locked" icon={<LockIcon aria-hidden="true" />}>
              {t`Locked`}
            </Pill>
          )}
          {allocation.show_port === false && (
            <Pill data-badge="port-hidden" icon={<EyeOffIcon aria-hidden="true" />}>
              {t`Port hidden`}
            </Pill>
          )}
        </span>
      </TableHead>
      <TableCell
        data-label={t`Alias`}
        className={cn(
          stack.cell,
          stack.labelled,
          "max-w-56 min-w-40 break-words hyphens-none",
          // An empty value is a dash in the table and nothing in the stacked row.
          (allocation.alias ?? "") === "" && "@max-3xl/ports:hidden",
        )}
      >
        {allocation.alias !== null && allocation.alias !== "" ? (
          <span translate="no">{allocation.alias}</span>
        ) : (
          dash
        )}
      </TableCell>
      <TableCell data-label={t`Assignment`} className={cn(stack.cell, stack.labelled, "min-w-40")}>
        {assigned ? (
          <span
            className="inline-flex max-w-full flex-wrap items-center gap-1.5"
            data-badge="assigned"
          >
            {allocation.primary && (
              <StarIcon aria-hidden="true" className="size-3.5 shrink-0 text-primary" />
            )}
            <span className="text-muted-foreground">
              {allocation.primary ? t`Primary of` : t`Assigned to`}
            </span>
            {mayOpenServer ? (
              <Link
                to="/admin/servers/$serverId"
                params={{ serverId: allocation.server_id ?? "" }}
                className="inline-flex min-h-6 min-w-0 items-center rounded-sm font-medium break-words hyphens-none text-foreground hover:text-primary pointer-coarse:min-h-11"
              >
                {allocation.server_name ?? allocation.server_id}
              </Link>
            ) : (
              <span className="min-w-0 font-medium break-words hyphens-none">
                {allocation.server_name ?? allocation.server_id}
              </span>
            )}
          </span>
        ) : (
          <Pill tone="good" data-badge="free">
            {t`Free`}
          </Pill>
        )}
      </TableCell>
      <TableCell
        data-label={t`Container`}
        className={cn(stack.cell, stack.labelled, "whitespace-nowrap")}
      >
        {held ? (
          <Badge dot tone="success" data-badge="held">
            {t`Bound`}
          </Badge>
        ) : (
          <Badge dot tone="neutral">
            {t`Not bound`}
          </Badge>
        )}
      </TableCell>
      <TableCell
        data-label={t`Notes`}
        className={cn(
          stack.cell,
          stack.labelled,
          "max-w-72 min-w-32 break-words text-muted-foreground",
          (allocation.notes ?? "") === "" && "@max-3xl/ports:hidden",
        )}
      >
        {allocation.notes !== null && allocation.notes !== "" ? allocation.notes : dash}
      </TableCell>
      <TableCell
        className={cn(
          stack.cell,
          "w-0 py-1.5 @max-3xl/ports:col-start-3 @max-3xl/ports:row-start-1 @max-3xl/ports:self-center",
        )}
      >
        {editable && (
          <RowActions
            node={node}
            allocation={allocation}
            free={free}
            onChanged={onChanged}
            onRemove={remove}
            removal={removal}
          />
        )}
      </TableCell>
    </TableRow>
  );
}

function RowActions({
  node,
  allocation,
  free,
  onChanged,
  onRemove,
  removal,
}: {
  node: Node;
  allocation: Allocation;
  free: boolean;
  onChanged: () => Promise<void>;
  onRemove: () => Promise<string | undefined>;
  removal: RemovalFocus;
}) {
  const { t } = useLingui();
  const address = formatAddress(allocation.ip, allocation.port);
  const menuRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, menuRef);
  const [dialog, setDialog] = useState<"alias" | "delete" | undefined>(undefined);
  return (
    <span className="flex items-center justify-end">
      <span className="contents" {...removal.control(allocation.id)}>
        <RowMenu label={t`Actions for ${address}`} triggerRef={menuRef}>
          <DropdownMenuItem onClick={() => setDialog("alias")}>
            <PencilIcon aria-hidden="true" />
            <Trans>Edit port</Trans>
          </DropdownMenuItem>
          {free && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="destructive" onClick={() => setDialog("delete")}>
                <Trash2Icon aria-hidden="true" />
                <Trans>Delete</Trans>
              </DropdownMenuItem>
            </>
          )}
        </RowMenu>
      </span>
      <AliasDialog
        node={node}
        allocation={allocation}
        onChanged={onChanged}
        open={dialog === "alias"}
        onOpenChange={(open) => setDialog(open ? "alias" : undefined)}
        finalFocus={menuRef}
      />
      {free && (
        <ConfirmDialog
          open={dialog === "delete"}
          onOpenChange={(open) => setDialog(open ? "delete" : undefined)}
          finalFocus={afterRemoval}
          title={t`Delete ${address}?`}
          description={<Trans>The port is removed from the node.</Trans>}
          confirmLabel={t`Delete`}
          pendingLabel={t`Deleting…`}
          destructive
          onConfirm={onRemove}
        />
      )}
    </span>
  );
}

function AliasDialog({
  node,
  allocation,
  onChanged,
  open,
  onOpenChange: setOpen,
  finalFocus,
}: {
  node: Node;
  allocation: Allocation;
  onChanged: () => Promise<void>;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  finalFocus: RefObject<HTMLButtonElement | null>;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const address = formatAddress(allocation.ip, allocation.port);
  const [alias, setAlias] = useState(allocation.alias ?? "");
  const [showPort, setShowPort] = useState(allocation.show_port ?? true);
  const [locked, setLocked] = useState(allocation.is_locked ?? false);
  const [error, setError] = useState<string | undefined>(undefined);
  // Opened from the row menu: start from the saved values each time.
  const [openedFor, setOpenedFor] = useState(false);
  if (open !== openedFor) {
    setOpenedFor(open);
    if (open) {
      setAlias(allocation.alias ?? "");
      setShowPort(allocation.show_port ?? true);
      setLocked(allocation.is_locked ?? false);
      setError(undefined);
    }
  }
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    if ([...alias].length > ALIAS_MAX) {
      setError(t`Enter at most 255 characters without control characters.`);
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    await attempt(
      async () => {
        await unwrap(
          api.PATCH("/api/application/nodes/{node_id}/allocations/{allocation_id}", {
            params: { path: { node_id: node.id, allocation_id: allocation.id } },
            body: {
              alias: alias.trim() === "" ? null : alias.trim(),
              // Only changed flags are sent; an absent flag keeps its value.
              ...(showPort !== (allocation.show_port ?? true) ? { show_port: showPort } : {}),
              ...(locked !== (allocation.is_locked ?? false) ? { is_locked: locked } : {}),
            },
          }),
        );
        setOpen(false);
        await onChanged();
      },
      {
        onError: (failure) => {
          setError(
            failure instanceof ApiError && failure.fieldErrors.some((f) => f.pointer === "/alias")
              ? t`Enter at most 255 characters without control characters.`
              : failureText(i18n, failure, t`The port could not be saved. Try again.`),
          );
          inputRef.current?.focus();
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return;
        setOpen(next);
      }}
    >
      <DialogContent size="sm" finalFocus={finalFocus}>
        <DialogTitle>{t`Edit ${address}`}</DialogTitle>
        <DialogDescription>
          <Trans>Owners see the alias next to the address. Leave it empty to remove it.</Trans>
        </DialogDescription>
        <form
          id={formId}
          className="flex flex-col gap-2"
          onSubmit={(event) => void submit(event)}
          noValidate
        >
          <Label htmlFor={`${formId}-alias`}>{t`Alias`}</Label>
          <Input
            ref={inputRef}
            id={`${formId}-alias`}
            name="alias"
            value={alias}
            onChange={(event) => setAlias(event.currentTarget.value)}
            maxLength={ALIAS_MAX}
            autoComplete="off"
            className="h-10"
            aria-invalid={error !== undefined}
            aria-describedby={error !== undefined ? `${formId}-alias-error` : undefined}
          />
          {error !== undefined && (
            <p id={`${formId}-alias-error`} className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          <div className="mt-2 flex flex-col gap-1">
            <Label htmlFor={`${formId}-show-port`} className="w-fit cursor-pointer leading-snug">
              <input
                id={`${formId}-show-port`}
                name="show_port"
                type="checkbox"
                className={checkboxClass}
                checked={showPort}
                onChange={(event) => setShowPort(event.currentTarget.checked)}
                aria-describedby={`${formId}-show-port-hint`}
              />
              <Trans>Show the port in the address</Trans>
            </Label>
            <p
              id={`${formId}-show-port-hint`}
              className="text-sm break-words text-muted-foreground"
            >
              <Trans>
                Turn it off for a game that always uses its default port: users then see only the
                address or the alias.
              </Trans>
            </p>
          </div>
          <div className="flex flex-col gap-1">
            <Label htmlFor={`${formId}-locked`} className="w-fit cursor-pointer leading-snug">
              <input
                id={`${formId}-locked`}
                name="is_locked"
                type="checkbox"
                className={checkboxClass}
                checked={locked}
                onChange={(event) => setLocked(event.currentTarget.checked)}
                aria-describedby={`${formId}-locked-hint`}
              />
              <Trans>Locked</Trans>
            </Label>
            <p id={`${formId}-locked-hint`} className="text-sm break-words text-muted-foreground">
              <Trans>Only an admin can remove a locked port from its server.</Trans>
            </p>
          </div>
          <DialogFooter>
            <DialogClose render={<Button variant="outline" />}>
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save port</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
