// The page of one node (SPEC-0004 AC-34, AC-53; SPEC-0005 AC-32; TASK-0034,
// TASK-0640 Q2): one header, one row of tabs, the notices, then the tab.
// `/admin/nodes/$nodeId` holds overview, servers and settings (`?tab=`),
// `/admin/nodes/$nodeId/allocations` the ports; both addresses render this
// page (route.tsx), so it stays mounted between them. Admins only; the panel
// answers 403 otherwise and the page shows that. Without `admin.nodes.manage` the
// page is for reading: no control that the panel would refuse.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link, useRouter } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { type AdminTab, AdminTabs } from "@/features/admin/admin-tabs";
import { BackLink } from "@/features/admin/admin-ui";
import type { NodeAllocationFilter } from "@/features/admin-servers/admin-queries";
import { NodePorts } from "@/features/allocations/node-ports";
import { MacvlanPoolForm } from "@/features/nodes/macvlan-pool-form";
import { type NodeAccess, useNodeAccess } from "@/features/nodes/node-access";
import { NodeAddress } from "@/features/nodes/node-address";
import { NodeBulkPower } from "@/features/nodes/node-bulk-power";
import { MaintenanceBadge } from "@/features/nodes/node-card";
import { NodeDrafts } from "@/features/nodes/node-drafts";
import { NodeNotices } from "@/features/nodes/node-notices";
import { NodeOverview } from "@/features/nodes/node-overview";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { NodeServers } from "@/features/nodes/node-servers";
import { NodeSettings } from "@/features/nodes/node-settings";
import { NodeStatusBadge } from "@/features/nodes/node-status-badge";
import { Pill } from "@/features/resources/resource-ui";
import { isApiError, type Node } from "@/lib/api";

/** The tabs of the node page, in order; `?tab=` picks one, "ports" has its own address. */
export const NODE_TABS = ["overview", "ports", "servers", "settings"] as const;
export type NodeTab = (typeof NODE_TABS)[number];

export function NodePage({
  nodeId,
  tab: tabProp,
  onTab,
  filter,
  onFilter,
}: {
  nodeId: string;
  /** The selected tab from the URL; the overview when absent. */
  tab: NodeTab | undefined;
  onTab: (tab: NodeTab) => void;
  /** The filter of the ports from the URL. */
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
}) {
  const { t } = useLingui();
  const access = useNodeAccess(nodeId);
  // A link to the servers opens the overview for a viewer who may not see them.
  const tab =
    tabProp === undefined || (tabProp === "servers" && !access.servers) ? "overview" : tabProp;
  // The open page decides, not the sum of both: a viewer of the ports only
  // needs the right to the ports, and the other way round.
  const allowed = tab === "ports" ? access.ports : access.node;
  const query = useQuery({ ...nodeQueryOptions(nodeId), enabled: allowed });
  const node = allowed ? query.data : undefined;
  const notFound = allowed && query.isError && isApiError(query.error, "not_found");
  const title = node?.name ?? (notFound ? t`Node not found` : t`Node`);
  const selectTab = useTabFocus(tab, onTab);

  let body: ReactNode;
  if (!allowed) {
    body = <NoPermission />;
  } else if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-5">
        <p role="status" className="sr-only">
          {t`Loading the node…`}
        </p>
        <Skeleton className="h-10 w-80 max-w-full" />
        <Skeleton className="h-72 w-full" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  } else if (query.isError) {
    body = isApiError(query.error, "forbidden") ? (
      <NoPermission />
    ) : (
      <LoadError
        title={
          notFound ? (
            <Trans>This node does not exist.</Trans>
          ) : (
            <Trans>The node could not be loaded</Trans>
          )
        }
        {...(notFound ? {} : { error: query.error, onRetry: () => query.refetch() })}
        actions={
          <Link to="/admin/nodes" className={buttonVariants({ variant: "outline" })}>
            <Trans>Back to nodes</Trans>
          </Link>
        }
      />
    );
  } else {
    body = (
      <NodeTabs
        node={query.data}
        access={access}
        tab={tab}
        onTab={selectTab}
        filter={filter}
        onFilter={onFilter}
      />
    );
  }

  return (
    <>
      <BackLink to="/admin/nodes">
        <Trans>All nodes</Trans>
      </BackLink>
      <PageHeader
        title={title}
        meta={
          node !== undefined && access.node ? (
            <span className="flex flex-wrap items-center gap-2">
              <NodeStatusBadge status={node.status} />
              {node.maintenance_mode === true && <MaintenanceBadge />}
              {node.public === false && <Pill data-badge="not-public">{t`Not public`}</Pill>}
              <NodeAddress address={node.public_url} />
            </span>
          ) : undefined
        }
      />
      {body}
    </>
  );
}

/**
 * The ports have their own path, and after a change of the path the app moves
 * the focus to the page's heading (lib/focus.ts). Inside one row of tabs that
 * would throw keyboard users out of it, so the chosen tab keeps the focus. The
 * listener is added with the choice and only for it: it has to run after the
 * app's own, which is not there yet when this page is the first one to mount.
 */
function useTabFocus(tab: NodeTab, onTab: (tab: NodeTab) => void): (next: NodeTab) => void {
  const router = useRouter();
  const stop = useRef<() => void>(undefined);
  useEffect(() => () => stop.current?.(), []);
  return (next) => {
    stop.current?.();
    if (next !== tab && (next === "ports" || tab === "ports")) {
      const unsubscribe = router.subscribe("onRendered", (event) => {
        unsubscribe();
        if (!event.pathChanged) return;
        document
          .querySelector<HTMLElement>(`[data-admin-tabs] [role="tab"][data-tab="${next}"]`)
          ?.focus({ preventScroll: true });
      });
      stop.current = unsubscribe;
    }
    onTab(next);
  };
}

function mayOpen(access: NodeAccess, tab: NodeTab): boolean {
  if (tab === "ports") return access.ports;
  return access.node && (tab !== "servers" || access.servers);
}

function NoPermission() {
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription>
        <Trans>You do not have permission to manage nodes.</Trans>
      </AlertDescription>
    </Alert>
  );
}

function NodeTabs({
  node,
  access,
  tab,
  onTab,
  filter,
  onFilter,
}: {
  node: Node;
  access: NodeAccess;
  tab: NodeTab;
  onTab: (tab: NodeTab) => void;
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
}) {
  const { t } = useLingui();
  const tabs: AdminTab<NodeTab>[] = [
    { id: "overview", label: t`Overview` },
    { id: "ports", label: t`Ports` },
    { id: "servers", label: t`Servers` },
    { id: "settings", label: t`Settings` },
  ];
  return (
    // Closer to the header than a panel would be, like the tabs of a server.
    <div className="-mt-3 min-w-0">
      <NodeDrafts nodeId={node.id}>
        <AdminTabs
          label={t`Sections of this node`}
          tabs={tabs.filter((entry) => mayOpen(access, entry.id))}
          active={tab}
          onSelect={onTab}
          notice={access.node ? <NodeNotices node={node} /> : undefined}
        >
          {(id) => (
            <>
              {id === "overview" && <NodeOverview node={node} />}
              {id === "ports" && (
                <>
                  {/* Leaving the ports asks about an unsaved range and drops it, and the
                    table follows the filter of the URL: both live only while open. */}
                  {tab === "ports" && <NodePorts node={node} filter={filter} onFilter={onFilter} />}
                  <MacvlanPoolForm node={node} />
                </>
              )}
              {id === "servers" && (
                <>
                  <NodeServers node={node} />
                  <NodeBulkPower node={node} />
                </>
              )}
              {id === "settings" && <NodeSettings node={node} />}
            </>
          )}
        </AdminTabs>
      </NodeDrafts>
    </div>
  );
}
