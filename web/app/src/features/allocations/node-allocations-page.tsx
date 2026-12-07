// `/admin/nodes/$nodeId/allocations` (SPEC-0005 § Behavior 1, P-INFRA-04,
// AC-32; page audit P-09): the node's ports as one table grouped by address
// with filters, bulk delete and a sticky action bar; "Ports anlegen" opens the
// create form in a dialog; the owner auto range (D8) sits in a side card with a
// range bar. Admins only (admin.nodes.manage).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeftIcon, CircleAlertIcon } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  NO_FILTER,
  type NodeAllocationFilter,
  nodeAllocationsQueryOptions,
} from "@/features/admin-servers/admin-queries";
import { AutoAllocationForm, RangeSummary } from "@/features/allocations/auto-allocation-form";
import { CreatePortsDialog } from "@/features/allocations/create-ports-dialog";
import { PortsTable } from "@/features/allocations/ports-table";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { isApiError, type Node } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

export { ALIAS_MAX, PORT_ENTRY, parsePorts } from "@/features/allocations/ports";

export function NodeAllocationsPage({
  nodeId,
  filter,
  onFilter,
}: {
  nodeId: string;
  /** The applied list filter from the URL. */
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.nodes.manage", { nodeId });
  const node = useQuery({ ...nodeQueryOptions(nodeId), enabled: allowed });
  const notFound = node.isError && isApiError(node.error, "not_found");
  const name = node.data?.name;
  const title = name !== undefined ? t`Ports of ${name}` : t`Ports`;
  const [announcement, setAnnouncement] = useState("");

  let body: ReactNode;
  if (!allowed || (node.isError && isApiError(node.error, "forbidden"))) {
    body = (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to manage nodes.</Trans>
        </AlertDescription>
      </Alert>
    );
  } else if (node.isPending) {
    body = (
      <div aria-busy="true" className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_20rem]">
        <p role="status" className="sr-only">
          {t`Loading the node…`}
        </p>
        <div className="flex flex-col gap-4">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-72 w-full" />
        </div>
        <Skeleton className="h-64 w-full" />
      </div>
    );
  } else if (node.isError) {
    body = (
      <LoadError
        title={
          notFound ? (
            <Trans>This node does not exist.</Trans>
          ) : (
            <Trans>The node could not be loaded</Trans>
          )
        }
        {...(notFound ? {} : { error: node.error, onRetry: () => node.refetch() })}
      />
    );
  } else {
    body = (
      <NodePorts
        node={node.data}
        filter={filter}
        onFilter={onFilter}
        onAnnounce={setAnnouncement}
      />
    );
  }

  return (
    <>
      <PageHeader
        title={title}
        description={<Trans>Addresses and ports that servers on this node can publish.</Trans>}
        action={
          <div className="flex flex-wrap gap-2">
            <Link
              to="/admin/nodes/$nodeId"
              params={{ nodeId }}
              className={buttonVariants({ variant: "outline", size: "lg" })}
            >
              <ArrowLeftIcon aria-hidden="true" />
              <Trans>Back to the node</Trans>
            </Link>
            {node.data !== undefined && allowed && (
              <CreatePortsDialog node={node.data} onCreated={setAnnouncement} />
            )}
          </div>
        }
      />
      <p role="status" className="mb-4 text-sm break-words empty:sr-only">
        {announcement}
      </p>
      {body}
    </>
  );
}

function NodePorts({
  node,
  filter,
  onFilter,
  onAnnounce,
}: {
  node: Node;
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
  onAnnounce: (message: string) => void;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const query = useInfiniteQuery(nodeAllocationsQueryOptions(node.id, filter));
  // The range card counts from the unfiltered list (the same cache when no filter is set).
  const all = useInfiniteQuery(nodeAllocationsQueryOptions(node.id, NO_FILTER));
  const allLoaded = all.data?.pages.flatMap((page) => page.data) ?? [];
  return (
    <div className="grid items-start gap-6 xl:grid-cols-[minmax(0,1fr)_20rem]">
      <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-4">
        <h2
          id={headingId}
          ref={headingRef}
          tabIndex={-1}
          className={cn("text-section", headingFocusClass)}
        >
          {t`Ports`}
        </h2>
        <PortsTable
          node={node}
          filter={filter}
          onFilter={onFilter}
          query={query}
          headingRef={headingRef}
          onAnnounce={onAnnounce}
        />
      </section>
      <aside className="flex min-w-0 flex-col gap-4 xl:sticky xl:top-20">
        <PreviewSection title={t`Automatic range for owners`}>
          {all.isPending ? (
            <Skeleton className="h-24 w-full" />
          ) : (
            <RangeSummary node={node} allocations={allLoaded} partial={all.hasNextPage} />
          )}
          <AutoAllocationForm node={node} />
        </PreviewSection>
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              The node publishes the ports through Docker. If the host has its own firewall, allow
              the assigned ports there (TCP and UDP).
            </Trans>
          </AlertDescription>
        </Alert>
      </aside>
    </div>
  );
}
