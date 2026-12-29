// TASK-0330 (S-16 decision 6.15): a node whose disk limits are not hard
// (disk_quota_mode measured, or project quotas without userns-remap) shows
// that state in the panel instead of only in the daemon log: a Callout on the
// node page, one line in the node's row of the list. What it means is always
// visible; the why and the fix sit behind the closed disclosure.
import { Trans, useLingui } from "@lingui/react/macro";
import { ExternalLinkIcon, HardDriveIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { NodeAttentionLine } from "@/features/nodes/node-attention";
import type { Node } from "@/lib/api";

/** The operator guide's section on hard quotas (docs/operator/nodes.md). */
export const NODE_HARD_QUOTA_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/nodes.md#getting-hard-quotas";

const DOCTOR_PROBE = "sudo halvod doctor --probe";

/** True when the node reported limits that the kernel does not hold hard. */
export function softDiskQuota(node: Pick<Node, "disk_quota_mode">): boolean {
  return (
    node.disk_quota_mode === "measured" || node.disk_quota_mode === "project_quota_without_userns"
  );
}

function quotaTitle(measured: boolean) {
  return measured ? (
    <Trans>Disk limits are only measured, not enforced</Trans>
  ) : (
    <Trans>Disk limits are not fully enforced</Trans>
  );
}

function quotaEffect(measured: boolean) {
  return measured ? (
    <Trans>Until the next measurement, a server can write past its limit.</Trans>
  ) : (
    <Trans>Without user namespace remapping, a server can move files out of its quota.</Trans>
  );
}

/** Why the limits are soft and how to get hard ones. */
function QuotaFix({ measured }: { measured: boolean }) {
  const { t } = useLingui();
  return (
    <>
      {measured ? (
        <p>
          <Trans>
            At every start the daemon tests whether the data filesystem enforces project quotas. The
            test failed or took longer than 30 seconds: the filesystem has no project quotas (for
            example ext4 without the project feature), or the disk was too slow or busy. The node
            checks disk usage every minute and stops a server above its limit.
          </Trans>
        </p>
      ) : (
        <p>
          <Trans>
            The kernel limits each server's disk usage, but Docker runs without user namespace
            remapping, so a server process can move its files out of its quota. The daemon also
            measures usage.
          </Trans>
        </p>
      )}
      <p>
        {measured ? (
          <Trans>
            For hard limits, put the servers directory on an XFS volume, or an ext4 volume with the
            project feature, mounted with prjquota. Then restart the daemon and confirm with{" "}
            <code translate="no" className="font-mono text-xs break-all">
              {DOCTOR_PROBE}
            </code>
            .
          </Trans>
        ) : (
          <Trans>
            For hard limits, turn on user namespace remapping on a node without servers. Then
            restart the daemon and confirm with{" "}
            <code translate="no" className="font-mono text-xs break-all">
              {DOCTOR_PROBE}
            </code>
            .
          </Trans>
        )}
      </p>
      <a
        href={NODE_HARD_QUOTA_URL}
        target="_blank"
        rel="noopener noreferrer"
        className="inline-flex min-h-6 max-w-full items-center pointer-coarse:min-h-11 gap-1.5 rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4"
      >
        {t`Getting hard quotas`}
        <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
        <span className="sr-only">{t`(opens in a new tab)`}</span>
      </a>
    </>
  );
}

/** On the node page: a Callout with the reason and, folded, the fix. */
export function DiskQuotaWarning({ node, className }: { node: Node; className?: string }) {
  if (!softDiskQuota(node)) return null;
  const measured = node.disk_quota_mode === "measured";
  return (
    <Callout
      variant="warning"
      className={className}
      data-warning="disk-quota-mode"
      data-quota-mode={node.disk_quota_mode}
      icon={<HardDriveIcon aria-hidden="true" />}
      title={quotaTitle(measured)}
      description={quotaEffect(measured)}
      detailsLabel={<Trans>Why and how to fix this</Trans>}
      details={<QuotaFix measured={measured} />}
    />
  );
}

/** In the node list: the same words as one line of the row. */
export function DiskQuotaLine({ node }: { node: Node }) {
  if (!softDiskQuota(node)) return null;
  const measured = node.disk_quota_mode === "measured";
  return (
    <NodeAttentionLine
      tone="warning"
      data-warning="disk-quota-mode"
      data-quota-mode={node.disk_quota_mode ?? undefined}
      icon={<HardDriveIcon />}
      reason={
        <>
          <span className="font-semibold">{quotaTitle(measured)}</span>{" "}
          <span className="text-muted-foreground">{quotaEffect(measured)}</span>
        </>
      }
      label={<Trans>Why and how to fix this</Trans>}
    >
      <QuotaFix measured={measured} />
    </NodeAttentionLine>
  );
}
