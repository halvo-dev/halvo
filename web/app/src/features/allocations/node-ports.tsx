// The "Ports" tab of a node (`/admin/nodes/$nodeId/allocations`, SPEC-0005
// § Behavior 1, P-INFRA-04, AC-32; page audit P-09): the node's ports as one
// table grouped by address with filters, bulk delete and a sticky action bar;
// "Create ports" opens the form in a dialog; the owner auto range (D8) sits in
// a side card with a range bar, the macvlan pool below. The node page
// (node-page.tsx) checks the permission and loads the node.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery } from "@tanstack/react-query";
import { CircleAlertIcon } from "lucide-react";
import { useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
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
import { useMayManageNode } from "@/features/nodes/node-access";
import type { Node } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

export function NodePorts({
  node,
  filter,
  onFilter,
}: {
  node: Node;
  /** The applied list filter from the URL. */
  filter: NodeAllocationFilter;
  onFilter: (filter: NodeAllocationFilter) => void;
}) {
  const { t } = useLingui();
  const mayManage = useMayManageNode(node.id);
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [announcement, setAnnouncement] = useState("");
  const query = useInfiniteQuery(nodeAllocationsQueryOptions(node.id, filter));
  // The range card counts from the unfiltered list (the same cache when no filter is set).
  const all = useInfiniteQuery(nodeAllocationsQueryOptions(node.id, NO_FILTER));
  const allLoaded = all.data?.pages.flatMap((page) => page.data) ?? [];
  return (
    <>
      <div className="flex min-w-0 flex-wrap items-start justify-between gap-x-4 gap-y-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h2
            id={headingId}
            ref={headingRef}
            tabIndex={-1}
            className={cn("text-section", headingFocusClass)}
          >
            {t`Ports`}
          </h2>
          <p className="text-sm break-words text-muted-foreground">
            <Trans>Addresses and ports that servers on this node can publish.</Trans>
          </p>
        </div>
        {mayManage && <CreatePortsDialog node={node} onCreated={setAnnouncement} />}
      </div>
      <p role="status" className="text-sm break-words empty:sr-only">
        {announcement}
      </p>
      <div className="grid min-w-0 items-start gap-5 min-[90rem]:grid-cols-[minmax(0,1fr)_20rem]">
        <section aria-labelledby={headingId} className="flex min-w-0 flex-col gap-4">
          <PortsTable
            node={node}
            editable={mayManage}
            filter={filter}
            onFilter={onFilter}
            query={query}
            headingRef={headingRef}
            onAnnounce={setAnnouncement}
          />
        </section>
        <aside className="flex min-w-0 flex-col gap-5">
          <PreviewSection title={t`Automatic range for owners`}>
            {all.isPending ? (
              <Skeleton className="h-24 w-full" />
            ) : (
              <RangeSummary node={node} allocations={allLoaded} partial={all.hasNextPage} />
            )}
            {mayManage && <AutoAllocationForm node={node} />}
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
    </>
  );
}
