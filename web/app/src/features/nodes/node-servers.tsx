// The servers of a node (SPEC-0005 D22), as the admin list's table without its
// node column. The list item does not carry the notices of SPEC-0004 D40
// (unlimited) and D41 (restart required), so each row reads its server once
// (root admins hold server.details.read on every server, D15). Tombstones
// (forced deletions) are not listed by the contract; see TASK-0045 Results.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type ReactNode, useId } from "react";
import { LoadError } from "@/components/load-error";
import { EmptyState } from "@/components/ui/empty-state";
import type { MapState } from "@/components/ui/state-mark";
import { adminServerListQueryOptions } from "@/features/admin-servers/admin-queries";
import {
  AdminServerRowMenu,
  useRuntimeStateLabel,
} from "@/features/admin-servers/admin-server-list-page";
import { serverIconSrc } from "@/features/icons/icon-api";
import { ServerAddress } from "@/features/servers/server-address";
import {
  ServerTable,
  type ServerTableColumn,
  ServerTableRow,
  ServerTableSkeleton,
} from "@/features/servers/server-list";
import { serverQueryOptions, useAllPages } from "@/features/servers/server-queries";
import { ServerStateCell } from "@/features/servers/server-row-cells";
import {
  type ServerAdvisory,
  useDeletionStateLabel,
  useServerAdvisories,
} from "@/features/servers/server-ui";
import type { AdminServerListItem, Node } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const mapState: Record<AdminServerListItem["runtime_state"], MapState> = {
  running: "running",
  starting: "starting",
  stopping: "starting",
  offline: "offline",
  unknown: "offline",
};

function useColumns(): ServerTableColumn<AdminServerListItem>[] {
  const { t } = useLingui();
  return [
    {
      key: "address",
      header: t`Address`,
      className: "w-60 @max-[60rem]/servers:hidden",
      skeleton: "w-32",
      cell: (server) => (
        <ServerAddress
          allocation={server.primary_allocation}
          serverName={server.name}
          className="text-[13px]"
        />
      ),
    },
  ];
}

/** The list needs `admin.servers.read`; the tab also opens for the power actions alone. */
export function NodeServers({ node }: { node: Node }) {
  const user = useCurrentUser();
  return canPerform(user, "admin.servers.read", { nodeId: node.id }) ? (
    <ServerList node={node} />
  ) : null;
}

function ServerList({ node }: { node: Node }) {
  const { t } = useLingui();
  const id = useId();
  const columns = useColumns();
  const query = useAllPages(useInfiniteQuery(adminServerListQueryOptions("", node.id)));
  const servers = query.data?.pages.flatMap((page) => page.data) ?? [];
  const active = servers.filter((server) => server.deletion_state === null);
  const deleting = servers.filter((server) => server.deletion_state !== null);

  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true">
        <p role="status" className="sr-only">{t`Loading servers…`}</p>
        <ServerTableSkeleton
          columns={columns}
          variant="admin"
          shape={{ rows: 3, roomy: false, usage: false }}
        />
      </div>
    );
  } else if (query.isError) {
    body = (
      <LoadError
        title={t`Servers could not be loaded.`}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  } else if (servers.length === 0) {
    body = (
      <EmptyState
        vignette="servers"
        titleAs="h3"
        title={<Trans>There are no servers on this node.</Trans>}
        data-empty="node-servers"
      />
    );
  } else {
    body = (
      <>
        {active.length > 0 && <Rows servers={active} columns={columns} />}
        {deleting.length > 0 && (
          <section aria-labelledby={`${id}-deleting`} className="flex min-w-0 flex-col gap-3">
            <h3 id={`${id}-deleting`} className="text-[15px] font-semibold">
              <Trans>Being deleted</Trans>
            </h3>
            <Rows servers={deleting} columns={columns} />
          </section>
        )}
      </>
    );
  }
  return (
    <section aria-labelledby={id} className="flex min-w-0 flex-col gap-3">
      <h2 id={id} className="text-section">{t`Servers on this node`}</h2>
      {body}
    </section>
  );
}

function Rows({
  servers,
  columns,
}: {
  servers: readonly AdminServerListItem[];
  columns: readonly ServerTableColumn<AdminServerListItem>[];
}) {
  return (
    <ServerTable columns={columns}>
      {servers.map((server) => (
        <NodeServerRow key={server.id} server={server} columns={columns} />
      ))}
    </ServerTable>
  );
}

function NodeServerRow({
  server,
  columns,
}: {
  server: AdminServerListItem;
  columns: readonly ServerTableColumn<AdminServerListItem>[];
}) {
  const { t } = useLingui();
  const stateLabel = useRuntimeStateLabel();
  const deletionLabel = useDeletionStateLabel();
  const advisoriesOf = useServerAdvisories();
  const detail = useQuery({
    ...serverQueryOptions(server.id),
    refetchInterval: false,
    enabled: server.deletion_state === null,
  });
  // The list item says it is suspended before (and without) the detail. The
  // node's own outage is a notice above the tabs, not one per server.
  const advisories: ServerAdvisory[] =
    detail.data !== undefined
      ? advisoriesOf(detail.data).filter(
          (item) => item.key !== "suspended" && item.key !== "node-offline",
        )
      : [];
  if (server.suspended) {
    advisories.unshift({
      key: "suspended",
      tone: "bad",
      text: t`Suspended`,
      short: t`Suspended`,
    });
  }
  if (server.deletion_state !== null) {
    const text = deletionLabel(server.deletion_state);
    advisories.unshift({
      key: "deletion",
      tone: "bad",
      text,
      short: server.deletion_state === "forced" ? t`Force-deleted` : text,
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
            state={mapState[server.runtime_state]}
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
        menu: <AdminServerRowMenu server={server} advisories={advisories} />,
      }}
    />
  );
}
