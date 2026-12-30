// TASK-0327: a node whose daemon turns self-update off (`HALVOD_SELF_UPDATE=
// disabled`, TASK-0317) refuses node updates with `feature_unavailable`. The
// panel learns the switch only from such a refused run, so the state is read
// from the node's latest run in the update overview (no contract field). The
// Updates page, the node page and the node cards show the same compact state
// with the one-line hint and the docs link.
// TASK-0685: a node that runs as a Docker image says so itself
// (`Node.deployment`), and its update is another one.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { ExternalLinkIcon, PowerOffIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import {
  NODE_IMAGE_UPDATE_URL,
  NODE_MANUAL_UPDATE_URL,
  nodeSelfUpdateOff,
} from "@/features/updates/update-model";
import { updatesQueryOptions } from "@/features/updates/update-queries";
import type { Node } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** The external link to the operator guide's manual node update (opens in a new tab). */
export function ManualUpdateLink({ className }: { className?: string }) {
  const { t } = useLingui();
  return (
    <a
      href={NODE_MANUAL_UPDATE_URL}
      target="_blank"
      rel="noopener noreferrer"
      data-link="manual-update"
      className={cn(
        "inline-flex max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4",
        className,
      )}
    >
      {t`How to update a node by hand`}
      <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">{t`(opens in a new tab)`}</span>
    </a>
  );
}

/** Whether the daemon runs from the container image; false until a node says so. */
export function runsAsImage(node: Pick<Node, "deployment">): boolean {
  return node.deployment === "image";
}

/** The external link to the operator guide's update of such a node (opens in a new tab). */
export function ImageUpdateLink() {
  const { t } = useLingui();
  return (
    <a
      href={NODE_IMAGE_UPDATE_URL}
      target="_blank"
      rel="noopener noreferrer"
      data-link="image-update"
      className="inline-flex max-w-full items-center gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
    >
      {t`How to update a node in a container`}
      <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">{t`(opens in a new tab)`}</span>
    </a>
  );
}

/**
 * Whether this node refused its latest update because self-update is off.
 * False without admin.updates.read, while the overview loads or when it
 * fails: the state is secondary on the node pages and never blocks them.
 */
export function useNodeSelfUpdateOff(nodeId: string): boolean {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.updates.read");
  const overview = useQuery({ ...updatesQueryOptions, enabled: allowed });
  const node = overview.data?.nodes.find((candidate) => candidate.node_id === nodeId);
  return node !== undefined && nodeSelfUpdateOff(node);
}

/** The node page's notice (density rule 10): title, the next step and the docs link. */
export function NodeSelfUpdateCallout({ nodeId }: { nodeId: string }) {
  const off = useNodeSelfUpdateOff(nodeId);
  if (!off) return null;
  return (
    <Callout
      data-self-update="off"
      icon={<PowerOffIcon aria-hidden="true" />}
      title={<Trans>Self-update turned off on this node</Trans>}
      description={
        <Trans>The panel cannot update this node. Update its packages on the node itself.</Trans>
      }
      actions={<ManualUpdateLink />}
    />
  );
}

/** The node card's line under its facts: the same state, one muted line with the link. */
export function NodeSelfUpdateMark({ nodeId }: { nodeId: string }) {
  const off = useNodeSelfUpdateOff(nodeId);
  if (!off) return null;
  return (
    <p
      className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted-foreground"
      data-self-update="off"
    >
      <PowerOffIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="min-w-0 break-words">
        <Trans>Self-update turned off on this node.</Trans>
      </span>
      <ManualUpdateLink />
    </p>
  );
}
