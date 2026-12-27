// `/admin/servers` (SPEC-0005 D22, P-SRV-10, AC-33): every server with search on
// name, ID prefix, external ID and ip:port, and filters by owner (audit J-13),
// node, egg and state (TASK-0321), all in the URL. Each row has the canonical
// row menu: Edit (the admin page's details form in a side sheet), the admin
// view and the console. The search and the state filter are always visible;
// node, owner and egg are in the "Filters" panel, with their number on its
// button. This is the administration's list, not the personal one
// (`/servers`): its rows show the server ID, node, owner and external ID, and
// no usage, which its API does not carry. Admins only (admin.servers.read); the panel answers
// 403 otherwise and the page shows that.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ChevronDownIcon,
  CircleAlertIcon,
  CopyIcon,
  PencilIcon,
  PlusIcon,
  SettingsIcon,
  SlidersHorizontalIcon,
  TerminalIcon,
  XIcon,
} from "lucide-react";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { useMenuCopy } from "@/components/ui/copy-button";
import { CountBadge } from "@/components/ui/count-badge";
import {
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuLinkItem,
} from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { RowMenu } from "@/components/ui/row-menu";
import { SearchField } from "@/components/ui/search-field";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import { UsageDash } from "@/components/ui/usage-meter";
import { LoadError } from "@/features/admin/admin-ui";
import {
  ADMIN_SERVER_STATES,
  type AdminServerStateFilter,
  adminServerListQueryOptions,
} from "@/features/admin-servers/admin-queries";
import { type AdminServerSearch, isFiltered } from "@/features/admin-servers/admin-server-search";
import { EditServerSheet } from "@/features/admin-servers/edit-server-sheet";
import { OwnerPicker } from "@/features/admin-servers/owner-picker";
import { adminUserQueryOptions } from "@/features/admin-users/user-queries";
import { eggOptionsQueryOptions } from "@/features/eggs/egg-queries";
import { selectClass } from "@/features/eggs/form-fields";
import { serverIconSrc } from "@/features/icons/icon-api";
import { type NodeOptions, useAllNodes } from "@/features/nodes/node-queries";
import { ServerAddress } from "@/features/servers/server-address";
import {
  NodeName,
  nodeNamesOf,
  RememberListShape,
  readListShape,
  ServerListLayout,
  ServerListSkeleton,
  ServerTable,
  type ServerTableColumn,
  ServerTableRow,
} from "@/features/servers/server-list";
import { useAllPages } from "@/features/servers/server-queries";
import { RowCopyStatus, useCopyAddressItem } from "@/features/servers/server-quick-actions";
import { ServerStateCell } from "@/features/servers/server-row-cells";
import { ServerSummaryStrip } from "@/features/servers/server-summary-strip";
import {
  AdvisoryMenuGroup,
  type ServerAdvisory,
  useDeletionStateLabel,
} from "@/features/servers/server-ui";
import { AdminServersRail } from "@/features/servers/servers-rail";
import { type AdminServerListItem, isApiError } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export function useRuntimeStateLabel() {
  const { t } = useLingui();
  return (state: AdminServerListItem["runtime_state"]): string => {
    switch (state) {
      case "running":
        return t`Running`;
      case "starting":
        return t`Starting`;
      case "stopping":
        return t`Stopping`;
      case "offline":
        return t`Offline`;
      case "unknown":
        return t`State unknown`;
    }
  };
}

/** The state filter's labels; "transitioning" reads like the summary strip's tone. */
function useStateFilterLabel() {
  const { t } = useLingui();
  return (state: AdminServerStateFilter): string => {
    switch (state) {
      case "running":
        return t`Running`;
      case "transitioning":
        return t`Starting or stopping`;
      case "offline":
        return t`Offline`;
      case "installing":
        return t`Installing`;
      case "suspended":
        return t`Suspended`;
      case "unknown":
        return t`State unknown`;
    }
  };
}

export function AdminServerListPage({
  search,
  onSearch,
}: {
  /** The applied search and filters from the URL. */
  search: AdminServerSearch;
  onSearch: (search: AdminServerSearch) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.servers.read");
  const set = (next: Partial<AdminServerSearch>) => onSearch({ ...search, ...next });
  const toolbar = useRef<HTMLDivElement>(null);
  // One reader for the filter and every row: each reader pages the list itself.
  const nodes = useAllNodes(allowed);

  return (
    <>
      <PageHeader
        title={t`All servers`}
        description={<Trans>Administration: servers of every owner.</Trans>}
        action={
          canPerform(user, "admin.servers.create") ? (
            <Link to="/admin/servers/new" className={buttonVariants()}>
              <PlusIcon aria-hidden="true" />
              <Trans>Create server</Trans>
            </Link>
          ) : undefined
        }
      />
      {!allowed ? (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to see all servers.</Trans>
          </AlertDescription>
        </Alert>
      ) : (
        <div className="flex min-w-0 flex-col gap-5">
          <div ref={toolbar} className="min-w-0">
            <AdminServerToolbar search={search} set={set} nodes={nodes} />
          </div>
          <AdminServerResults
            search={search}
            nodeNames={nodeNamesOf(nodes.nodes)}
            onReset={() => {
              onSearch({});
              // The reset button goes away with the filters: the search takes the focus.
              toolbar.current?.querySelector<HTMLInputElement>("input[type=search]")?.focus();
            }}
          />
        </div>
      )}
    </>
  );
}

/** A labelled filter select in the toolbar row; the first option names "no filter". */
function FilterSelect({
  label,
  value,
  any,
  options,
  onChange,
  filter,
  loading,
  hideLabel,
  className,
}: {
  label: string;
  value: string;
  any: string;
  options: readonly { value: string; label: string }[];
  onChange: (value: string) => void;
  filter: string;
  /** Options still loading: the field holds its place, unavailable until they arrive. */
  loading?: boolean;
  /** The first option already names the field on screen. */
  hideLabel?: boolean;
  className?: string;
}) {
  const id = useId();
  return (
    <div className={cn("flex min-w-0 flex-col gap-1.5", className)} data-filter={filter}>
      <Label htmlFor={id} className={hideLabel === true ? "sr-only" : undefined}>
        {label}
      </Label>
      <select
        id={id}
        className={selectClass}
        // No `loading = false` default above: React Compiler 1.0 cannot lower a
        // destructuring default and would skip this component (TASK-0482).
        disabled={loading === true}
        aria-busy={loading === true || undefined}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
      >
        <option value="">{any}</option>
        {options.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
    </div>
  );
}

/** The filters in the panel, i.e. all but the search and the state. */
function panelFilterCount(search: AdminServerSearch): number {
  return [search.node, search.owner, search.egg].filter((value) => value !== undefined).length;
}

/**
 * TASK-0321 AC-02 (rule 4, patterns.md "Filters and search"): one `<search>`
 * row with the text search, the state and the "Filters" button; below 640 px
 * the search takes the first line. Selects apply at once.
 */
function AdminServerToolbar({
  search,
  set,
  nodes,
}: {
  search: AdminServerSearch;
  set: (next: Partial<AdminServerSearch>) => void;
  nodes: NodeOptions;
}) {
  const { t } = useLingui();
  const stateLabel = useStateFilterLabel();
  const panelId = useId();
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const count = panelFilterCount(search);

  return (
    <search aria-label={t`Filter servers`} className="flex min-w-0 flex-col gap-3">
      <div className="flex min-w-0 flex-wrap items-start gap-3 max-sm:gap-2">
        <SearchField
          // The hint is for assistive technology; the tip below the list says it on screen.
          className="min-w-0 flex-1 basis-80 max-sm:basis-full [&>label]:sr-only [&>p]:sr-only"
          label={t`Search servers`}
          placeholder={t`Name, server ID, external ID or address…`}
          value={search.q ?? ""}
          onSearch={(text) => {
            set({ q: text === "" ? undefined : text });
            return true;
          }}
          hint={
            <Trans>
              Name, the start of a server ID, external ID, or an address such as 203.0.113.5:25565.
            </Trans>
          }
        />
        <FilterSelect
          filter="state"
          className="w-52 max-sm:w-auto max-sm:flex-1"
          hideLabel
          label={t`State`}
          any={t`Any state`}
          value={search.state ?? ""}
          options={ADMIN_SERVER_STATES.map((state) => ({ value: state, label: stateLabel(state) }))}
          onChange={(value) => set({ state: ADMIN_SERVER_STATES.find((state) => state === value) })}
        />
        <Button
          ref={toggle}
          variant="outline"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((value) => !value)}
        >
          <SlidersHorizontalIcon aria-hidden="true" />
          <Trans>Filters</Trans>{" "}
          {count > 0 && <CountBadge label={t`Active filters: ${count}`}>{count}</CountBadge>}
        </Button>
      </div>
      {open && (
        <FilterPanel
          id={panelId}
          search={search}
          set={set}
          nodes={nodes}
          onReset={() => {
            set({ node: undefined, owner: undefined, egg: undefined });
            // "Reset" goes away with the filters: the focus returns to the toggle.
            toggle.current?.focus();
          }}
        />
      )}
    </search>
  );
}

/** Node, egg and owner; each only for those who may read its options. */
function FilterPanel({
  id,
  search,
  set,
  nodes,
  onReset,
}: {
  id: string;
  search: AdminServerSearch;
  set: (next: Partial<AdminServerSearch>) => void;
  nodes: NodeOptions;
  onReset: () => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canReadEggs = canPerform(user, "admin.eggs.read");
  const eggs = useAllPages(useInfiniteQuery({ ...eggOptionsQueryOptions, enabled: canReadEggs }));
  const eggList = eggs.data?.pages.flatMap((page) => page.data) ?? [];
  return (
    <div
      id={id}
      className="flex min-w-0 flex-col gap-4 rounded-xl border bg-card px-[23px] py-5 max-sm:px-4"
      data-filter-panel=""
    >
      <div className="grid min-w-0 grid-cols-[repeat(auto-fit,minmax(min(100%,13rem),1fr))] items-start gap-4">
        {/* TASK-0480: node and egg filters keep their place while their options load. */}
        {nodes.allowed &&
          (nodes.loading || nodes.nodes.length > 0 || search.node !== undefined) && (
            <FilterSelect
              filter="node"
              loading={nodes.loading && nodes.nodes.length === 0}
              label={t`Node`}
              any={t`All nodes`}
              value={search.node ?? ""}
              options={withCurrent(
                nodes.nodes.map((node) => ({ value: node.id, label: node.name })),
                search.node,
              )}
              onChange={(value) => set({ node: value === "" ? undefined : value })}
            />
          )}
        <OwnerFilter owner={search.owner ?? ""} onOwner={(owner) => set({ owner })} />
        {canReadEggs && (eggs.isPending || eggList.length > 0 || search.egg !== undefined) && (
          <FilterSelect
            filter="egg"
            loading={eggs.isPending}
            label={t`Egg`}
            any={t`All eggs`}
            value={search.egg ?? ""}
            options={withCurrent(
              eggList.map((egg) => ({ value: egg.id, label: egg.name })),
              search.egg,
            )}
            onChange={(value) => set({ egg: value === "" ? undefined : value })}
          />
        )}
      </div>
      {panelFilterCount(search) > 0 && (
        <Button variant="ghost" className="self-start" onClick={onReset}>
          <XIcon aria-hidden="true" />
          <Trans>Reset these filters</Trans>
        </Button>
      )}
    </div>
  );
}

/** A filter value from the URL that the loaded options do not name still shows (as its ID). */
function withCurrent(
  options: { value: string; label: string }[],
  current: string | undefined,
): { value: string; label: string }[] {
  if (current === undefined || options.some((option) => option.value === current)) return options;
  return [...options, { value: current, label: current }];
}

/**
 * The owner filter: a labelled button in the filter panel that opens the
 * directory search (OwnerPicker) under it; the chosen owner shows with a way
 * back, like the admin backups' server filter.
 */
function OwnerFilter({
  owner,
  onOwner,
}: {
  owner: string;
  onOwner: (owner: string | undefined) => void;
}) {
  const { t } = useLingui();
  const id = useId();
  const current = useCurrentUser();
  const canReadUsers = canPerform(current, "admin.users.read");
  const user = useQuery({ ...adminUserQueryOptions(owner), enabled: owner !== "" && canReadUsers });
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const label =
    owner === ""
      ? undefined
      : user.data !== undefined
        ? `${user.data.username} <${user.data.email}>`
        : owner;

  function close() {
    setOpen(false);
    toggle.current?.focus();
  }
  // Escape on the toggle or inside the open panel closes it and returns to
  // the toggle (APG disclosure).
  const panel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || !(event.target instanceof Node)) return;
      const inside =
        panel.current?.contains(event.target) === true || toggle.current === event.target;
      if (!inside) return;
      event.stopPropagation();
      setOpen(false);
      toggle.current?.focus();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open]);

  return (
    <>
      {canReadUsers && (
        <div className="flex min-w-0 flex-col gap-1.5" data-filter="owner">
          <Label htmlFor={`${id}-toggle`}>{t`Owner`}</Label>
          <button
            ref={toggle}
            id={`${id}-toggle`}
            type="button"
            aria-expanded={open}
            aria-controls={`${id}-panel`}
            onClick={() => setOpen((value) => !value)}
            className={`${selectClass} flex items-center justify-between gap-2 text-start`}
          >
            <span className="min-w-0 truncate">
              {owner === "" ? t`Any owner` : (user.data?.username ?? owner)}
            </span>
            <ChevronDownIcon aria-hidden="true" className="size-4 shrink-0 opacity-60" />
          </button>
        </div>
      )}
      {open && canReadUsers && (
        <div
          ref={panel}
          id={`${id}-panel`}
          className="order-1 col-span-full rounded-lg border bg-subtle p-4"
        >
          <OwnerPicker
            inputId={`${id}-owner`}
            legend={t`Filter by owner`}
            currentOwnerId={undefined}
            chosen={undefined}
            onChoose={(picked) => {
              if (picked === undefined) return;
              onOwner(picked.id);
              close();
            }}
          />
        </div>
      )}
      {label !== undefined && (
        <p className="order-1 col-span-full flex min-w-0 flex-wrap items-center gap-2 text-sm">
          <span className="min-w-0 break-all">{t`Owner: ${label}`}</span>
          <Button variant="outline" size="sm" onClick={() => onOwner(undefined)}>
            <XIcon aria-hidden="true" />
            <Trans>Show the servers of every owner</Trans>
          </Button>
        </p>
      )}
    </>
  );
}

function AdminServerResults({
  search,
  nodeNames,
  onReset,
}: {
  search: AdminServerSearch;
  nodeNames: ReadonlyMap<string, string>;
  onReset: () => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const columns = useAdminColumns(nodeNames);
  // The skeleton's shape is remembered per user and filter (TASK-0432 AC-01).
  const shapeKey = `admin-servers:${user?.id ?? ""}:${JSON.stringify(search)}`;
  const query = useInfiniteQuery(
    adminServerListQueryOptions(search.q ?? "", search.node, search.owner, {
      eggId: search.egg,
      state: search.state,
    }),
  );
  if (query.isPending) {
    return (
      <ServerListSkeleton
        columns={columns}
        label={t`Loading servers…`}
        shape={readListShape(shapeKey, false)}
        failureCount={query.failureCount}
        variant="admin"
      />
    );
  }
  if (query.isError) {
    if (isApiError(query.error, "forbidden")) {
      return (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>You do not have permission to see all servers.</Trans>
          </AlertTitle>
        </Alert>
      );
    }
    return (
      <LoadError
        title={<Trans>Servers could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const servers = query.data.pages.flatMap((page) => page.data);
  return (
    <ServerListLayout
      summary={<AdminServerOverview servers={servers} />}
      rail={<AdminServersRail servers={servers} />}
    >
      <RememberListShape
        storeKey={shapeKey}
        shape={{
          rows: Math.max(servers.length, 1),
          roomy: false,
          usage: false,
          unknown: servers.some((server) => runtimePlace[server.runtime_state] === "unknown"),
        }}
      />
      <AdminServerListBody
        servers={servers}
        columns={columns}
        nodeNames={nodeNames}
        search={search}
        more={query.hasNextPage}
        loadingMore={query.isFetchingNextPage}
        onMore={() => void query.fetchNextPage()}
        onReset={onReset}
      />
    </ServerListLayout>
  );
}

/** The one result line (`role="status"`), read once per search or filter change. */
function ResultLine({
  servers,
  search,
  more,
}: {
  servers: AdminServerListItem[];
  search: AdminServerSearch;
  more: boolean;
}): ReactNode {
  const { t } = useLingui();
  const text = search.q ?? "";
  const onlyText =
    search.owner === undefined &&
    search.node === undefined &&
    search.egg === undefined &&
    search.state === undefined;
  const onlyOwner =
    search.owner !== undefined &&
    text === "" &&
    search.node === undefined &&
    search.egg === undefined &&
    search.state === undefined;
  if (servers.length === 0) {
    if (!isFiltered(search)) return t`There are no servers yet.`;
    if (onlyOwner) return t`This user owns no server.`;
    if (onlyText) return t`No server matches “${text}”.`;
    return t`No server matches these filters.`;
  }
  if (!isFiltered(search)) {
    return more ? (
      <Plural
        value={servers.length}
        one="# server shown, more available."
        other="# servers shown, more available."
      />
    ) : (
      <Plural value={servers.length} one="# server shown." other="# servers shown." />
    );
  }
  if (onlyText && text !== "") {
    return (
      <Plural
        value={servers.length}
        one="# server matches the search."
        other="# servers match the search."
      />
    );
  }
  return more ? (
    <Plural
      value={servers.length}
      one="# server matches, more available."
      other="# servers match, more available."
    />
  ) : (
    <Plural
      value={servers.length}
      one="# server matches the filters."
      other="# servers match the filters."
    />
  );
}

function AdminServerListBody({
  servers,
  columns,
  nodeNames,
  search,
  more,
  loadingMore,
  onMore,
  onReset,
}: {
  servers: AdminServerListItem[];
  columns: readonly ServerTableColumn<AdminServerListItem>[];
  nodeNames: ReadonlyMap<string, string>;
  search: AdminServerSearch;
  more: boolean;
  loadingMore: boolean;
  onMore: () => void;
  onReset: () => void;
}) {
  const filtered = isFiltered(search);
  const reset = (
    <Button variant="outline" onClick={onReset}>
      <XIcon aria-hidden="true" />
      <Trans>Reset filters</Trans>
    </Button>
  );
  return (
    <>
      {/* Like the client list: on screen only when a filter is applied, always announced. */}
      <div
        className={cn(
          "flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1",
          filtered && servers.length > 0 ? "min-h-9" : "contents",
        )}
      >
        <p
          role="status"
          className={filtered && servers.length > 0 ? "text-sm text-muted-foreground" : "sr-only"}
        >
          <ResultLine servers={servers} search={search} more={more} />
        </p>
        {filtered && servers.length > 0 && reset}
      </div>
      {servers.length === 0 ? (
        <EmptyState
          data-empty="servers"
          vignette={filtered ? "search" : "servers"}
          title={
            filtered ? (
              <Trans>No server matches these filters.</Trans>
            ) : (
              <Trans>No servers yet</Trans>
            )
          }
          {...(filtered
            ? { action: reset }
            : { description: <Trans>The servers of every owner will appear here.</Trans> })}
        />
      ) : (
        <ServerTable columns={columns}>
          {servers.map((server) => (
            <AdminServerRow
              key={server.id}
              server={server}
              node={nodeNames.get(server.node_id)}
              columns={columns}
            />
          ))}
        </ServerTable>
      )}
      {more && (
        <div>
          <LoadMoreButton pending={loadingMore} onLoad={onMore}>
            <Trans>Load more servers</Trans>
          </LoadMoreButton>
        </div>
      )}
    </>
  );
}

/** The admin list's runtime states as the places of the summary strip. */
const runtimePlace: Record<
  AdminServerListItem["runtime_state"],
  "running" | "starting" | "offline" | "unknown"
> = {
  running: "running",
  starting: "starting",
  stopping: "starting",
  offline: "offline",
  unknown: "unknown",
};

/**
 * TASK-0278 AC-01, TASK-0432 AC-04: the summary strip of the admin list. The
 * list item carries only the runtime state, so the strip counts only what the
 * rows say: "installing" and "failed" are left out, a zero there would claim
 * that no server needs help. Usage totals would need one request per server
 * (left out, TASK-0432).
 */
function AdminServerOverview({ servers }: { servers: AdminServerListItem[] }) {
  if (servers.length === 0) return null;
  const counts = { running: 0, starting: 0, offline: 0, unknown: 0 };
  for (const server of servers) counts[runtimePlace[server.runtime_state]] += 1;
  return <ServerSummaryStrip counts={counts} />;
}

/** The runtime state as a map symbol (DESIGN.md "Status"); stopping fades like starting. */
const runtimeMapState: Record<AdminServerListItem["runtime_state"], MapState> = {
  running: "running",
  starting: "starting",
  stopping: "starting",
  offline: "offline",
  unknown: "offline",
};

export function RuntimeState({ state }: { state: AdminServerListItem["runtime_state"] }) {
  const stateLabel = useRuntimeStateLabel();
  return (
    <StateLabel state={runtimeMapState[state]} data-state={state}>
      {stateLabel(state)}
    </StateLabel>
  );
}

/**
 * TASK-0432 AC-06 (rule 11): the admin list renders the server list's own
 * table and row; its columns are the address, the node and the owner (the
 * list item has no usage). Names come from the node list and one user read
 * per distinct owner, both cached; without the permission the column shows a
 * dash. What a narrow table drops moves into the row (`note`).
 */
function useAdminColumns(
  nodeNames: ReadonlyMap<string, string>,
): ServerTableColumn<AdminServerListItem>[] {
  const { t } = useLingui();
  return [
    {
      key: "address",
      header: t`Address`,
      className: "w-56 @max-[70rem]/servers:w-46 @max-[60rem]/servers:hidden",
      skeleton: "w-32",
      cell: (server) => (
        <ServerAddress
          allocation={server.primary_allocation}
          serverName={server.name}
          className="text-[13px]"
        />
      ),
    },
    {
      key: "node",
      header: t`Node`,
      className:
        "w-40 @max-[70rem]/servers:w-30 @max-[60rem]/servers:w-32 @max-[40rem]/servers:hidden",
      skeleton: "w-20",
      cell: (server) => <ListedNode name={nodeNames.get(server.node_id)} />,
    },
    {
      key: "owner",
      header: t`Owner`,
      className:
        "w-40 @max-[70rem]/servers:w-30 @max-[60rem]/servers:w-32 @max-[48rem]/servers:hidden",
      skeleton: "w-24",
      cell: (server) => <OwnerName ownerId={server.owner_id} />,
    },
  ];
}

/** A name the caller may not read is not an unknown one: the dash says which. */
function ListedNode({ name }: { name: string | undefined }) {
  const { t } = useLingui();
  const allowed = canPerform(useCurrentUser(), "admin.nodes.read");
  return allowed ? <NodeName name={name} /> : <UsageDash label={t`No permission to see nodes`} />;
}

function OwnerName({ ownerId }: { ownerId: string }) {
  const { t } = useLingui();
  const current = useCurrentUser();
  const allowed = canPerform(current, "admin.users.read");
  const owner = useQuery({
    ...adminUserQueryOptions(ownerId),
    enabled: allowed,
    staleTime: 5 * 60_000,
  });
  return owner.data !== undefined ? (
    <span className="break-words">{owner.data.username}</span>
  ) : (
    <UsageDash label={allowed ? t`Unknown owner` : t`No permission to see users`} />
  );
}

function AdminServerRow({
  server,
  node,
  columns,
}: {
  server: AdminServerListItem;
  /** The node's name; unknown while the nodes load or without the permission. */
  node: string | undefined;
  columns: readonly ServerTableColumn<AdminServerListItem>[];
}) {
  const { t } = useLingui();
  const deletionLabel = useDeletionStateLabel();
  const stateLabel = useRuntimeStateLabel();
  const advisories: ServerAdvisory[] = [];
  if (server.deletion_state !== null) {
    const text = deletionLabel(server.deletion_state);
    advisories.push({
      key: "deletion",
      tone: "bad",
      text,
      short: server.deletion_state === "forced" ? t`Force-deleted` : text,
    });
  }
  if (server.suspended) {
    advisories.push({
      key: "suspended",
      tone: "bad",
      text: t`Suspended`,
      short: t`Suspended`,
    });
  }
  return (
    <ServerTableRow
      item={server}
      columns={columns}
      admin
      parts={{
        id: server.id,
        name: server.name,
        picture: serverIconSrc(server),
        state: (
          <ServerStateCell
            state={runtimeMapState[server.runtime_state]}
            label={stateLabel(server.runtime_state)}
            value={server.runtime_state}
          />
        ),
        metaMono: server.id,
        address: (
          <span className="contents @min-[60rem]/servers:hidden">
            <ServerAddress allocation={server.primary_allocation} serverName={server.name} />
          </span>
        ),
        advisories,
        note: (
          <>
            <span className="hidden text-xs break-words text-muted-foreground @max-[48rem]/servers:block">
              {node !== undefined && (
                <span className="@min-[40rem]/servers:hidden">
                  {node}
                  {" · "}
                </span>
              )}
              <Trans>
                Owner: <OwnerName ownerId={server.owner_id} />
              </Trans>
            </span>
            {server.external_id !== null && (
              // On a phone it is in the row menu, with the server ID.
              <span className="text-xs break-all text-muted-foreground @max-[40rem]/servers:hidden">
                {t`External ID: ${server.external_id}`}
              </span>
            )}
          </>
        ),
        menu: <AdminServerRowMenu server={server} advisories={advisories} />,
      }}
    />
  );
}

/**
 * TASK-0321 AC-01 (patterns.md "Table rows and row actions"): Edit opens the
 * admin page's details form in a side sheet; the other items lead to the
 * existing destinations. Focus returns to the menu button.
 */
export function AdminServerRowMenu({
  server,
  advisories,
}: {
  server: AdminServerListItem;
  /** Notices the row shows only in short on a phone. */
  advisories?: readonly ServerAdvisory[];
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const trigger = useRef<HTMLButtonElement>(null);
  const [editing, setEditing] = useState(false);
  const deleting = server.deletion_state !== null;
  const copyAddress = useCopyAddressItem(server.primary_allocation);
  const copyId = useMenuCopy();
  const canEdit =
    !deleting && canPerform(user, "admin.servers.details", { nodeId: server.node_id });
  return (
    <span className="relative inline-flex">
      {copyAddress.status}
      <RowCopyStatus>{copyId.status}</RowCopyStatus>
      <RowMenu label={t`Actions for ${server.name}`} triggerRef={trigger}>
        <AdvisoryMenuGroup advisories={advisories ?? []} />
        {canEdit && (
          <DropdownMenuItem onClick={() => setEditing(true)}>
            <PencilIcon aria-hidden="true" />
            <Trans>Edit</Trans>
          </DropdownMenuItem>
        )}
        {/* TASK-0435: the admin sections are part of the one server page. */}
        <DropdownMenuLinkItem
          render={
            <Link
              to="/servers/$serverId/settings"
              params={{ serverId: server.id }}
              hash="server-admin"
            />
          }
        >
          <SettingsIcon aria-hidden="true" />
          <Trans>Open admin settings</Trans>
        </DropdownMenuLinkItem>
        {!deleting && (
          <DropdownMenuLinkItem
            render={<Link to="/servers/$serverId" params={{ serverId: server.id }} />}
          >
            <TerminalIcon aria-hidden="true" />
            <Trans>Open console</Trans>
          </DropdownMenuLinkItem>
        )}
        {/* The row's link covers the ID, so it cannot be selected there; a phone
            row does not show it at all, so the group names it. */}
        <DropdownMenuGroup>
          <DropdownMenuLabel className="max-w-60 md:hidden" data-menu-ids="">
            <span translate="no" className="block font-mono text-xs break-all">
              {server.id}
            </span>
            {server.external_id !== null && (
              <span className="block break-all">{t`External ID: ${server.external_id}`}</span>
            )}
          </DropdownMenuLabel>
          <DropdownMenuItem onClick={() => copyId.copy(server.id)}>
            <CopyIcon aria-hidden="true" />
            <Trans>Copy the server ID</Trans>
          </DropdownMenuItem>
        </DropdownMenuGroup>
        {copyAddress.item}
      </RowMenu>
      {canEdit && (
        <EditServerSheet
          serverId={server.id}
          serverName={server.name}
          open={editing}
          onOpenChange={setEditing}
          finalFocus={trigger}
        />
      )}
    </span>
  );
}
