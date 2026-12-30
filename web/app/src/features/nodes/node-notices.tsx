// What is wrong with a node, above the content of every tab of its page
// (TASK-0640 Q2): each problem once, with its remedy. The most severe first:
// no connection, servers that were stopped, a known vulnerability, the cookie
// exposure of a shared host name, soft disk limits. Last, what is different about
// the node: its Docker runs rootless, or the panel cannot update it.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, HardDriveIcon, TriangleAlertIcon } from "lucide-react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Callout } from "@/components/ui/callout";
import { DiskQuotaWarning } from "@/features/nodes/disk-quota-warning";
import { RuntimeAdvisoryAlert } from "@/features/nodes/node-advisories";
import { NodeTroubleshootingSteps } from "@/features/nodes/node-card";
import { NodeImageCallout } from "@/features/nodes/node-image-update";
import { LocalNetworkNotice } from "@/features/nodes/node-local-network";
import { NodeRootlessCallout, runsRootless } from "@/features/nodes/node-rootless";
import { SameHostWarning, usePanelUrls } from "@/features/nodes/same-host-warning";
import { NodeSelfUpdateCallout, runsAsImage } from "@/features/updates/node-self-update";
import type { Node } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

/** The command on the node that checks it and prints the exact fixes. */
export const DOCTOR_HINT = "halvod doctor";

export function NodeNotices({ node }: { node: Node }) {
  const panelUrls = usePanelUrls();
  const connected = node.disk_quota_mode !== null && node.disk_quota_mode !== undefined;
  return (
    <div className="flex min-w-0 flex-col gap-3 pt-5 empty:hidden" data-node-notices="">
      {node.status === "offline" && <OfflineNotice node={node} />}
      {!connected && (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>
              Host facts, checks and cores appear after the daemon has connected with version 1.3 or
              later.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      {node.usage?.reserve_monitor_tripped === true && (
        <Callout
          variant="destructive"
          data-warning="reserve-monitor"
          icon={<HardDriveIcon aria-hidden="true" />}
          title={<Trans>The free disk space reached the node reserve</Trans>}
          description={
            <Trans>
              Servers with unlimited disk were stopped and cannot start until space is freed.
            </Trans>
          }
        />
      )}
      <RuntimeAdvisoryAlert node={node} />
      <SameHostWarning nodeUrl={node.public_url} panelUrls={panelUrls} />
      <LocalNetworkNotice nodeUrl={node.public_url} panelUrls={panelUrls} />
      <DiskQuotaWarning node={node} />
      <LegacyVolumesNotice count={node.legacy_volume_count ?? 0} />
      {runsRootless(node) && <NodeRootlessCallout />}
      {runsAsImage(node) ? <NodeImageCallout /> : <NodeSelfUpdateCallout nodeId={node.id} />}
    </div>
  );
}

function OfflineNotice({ node }: { node: Node }) {
  const { i18n } = useLingui();
  const lastSeen =
    node.last_seen_at !== null ? formatDateTime(node.last_seen_at, i18n.locale) : null;
  return (
    <Callout
      variant="destructive"
      data-warning="offline"
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={<Trans>The node is offline</Trans>}
      description={
        lastSeen !== null ? (
          <Trans>The values below are from its last connection at {lastSeen}.</Trans>
        ) : (
          <Trans>The node has never connected.</Trans>
        )
      }
      detailsLabel={<Trans>How to fix this</Trans>}
      details={<NodeTroubleshootingSteps />}
    />
  );
}

function LegacyVolumesNotice({ count }: { count: number }) {
  if (count === 0) return null;
  return (
    <Callout
      variant="warning"
      data-warning="legacy-volumes"
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={
        <Plural
          value={count}
          one="# server still uses an old loop volume"
          other="# servers still use an old loop volume"
        />
      }
      description={
        <Trans>
          The daemon moves them to the new storage layout automatically. Run{" "}
          <code translate="no" className="font-mono text-xs">
            {DOCTOR_HINT}
          </code>{" "}
          on the node if a migration does not finish.
        </Trans>
      }
    />
  );
}
