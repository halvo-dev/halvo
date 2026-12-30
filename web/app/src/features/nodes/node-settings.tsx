// The settings of a node (TASK-0640 Q2), in the look of the panel settings:
// a list of the groups at the left, rows of label, help and control, and one
// save per request in the last row of its group. What changes the node as a
// whole comes last; only decommissioning has the danger border.
import { Trans, useLingui } from "@lingui/react/macro";
import { LockIcon } from "lucide-react";
import {
  SettingsLayout,
  type SettingsNavSection,
  SettingsPanel,
  SettingsSection,
} from "@/components/layout/settings-layout";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { NodeBackups } from "@/features/backups/node-backups";
import { useMayEnrollNodes, useMayManageNode } from "@/features/nodes/node-access";
import { NodeAddressesForm } from "@/features/nodes/node-addresses-form";
import { NodeBackupDownloadsForm } from "@/features/nodes/node-backup-downloads-form";
import { NodeContainerForm } from "@/features/nodes/node-container-form";
import { NODE_DAEMON_SECTION, NodeDaemonSettings } from "@/features/nodes/node-daemon-settings";
import { NodeDecommissionSection } from "@/features/nodes/node-decommission";
import { NodeGeneralForm } from "@/features/nodes/node-general-form";
import { NodeIdentity } from "@/features/nodes/node-identity";
import { NodeMaintenanceSection } from "@/features/nodes/node-maintenance";
import { NodePullForm } from "@/features/nodes/node-pull-form";
import { NodeTagsForm } from "@/features/nodes/node-remainder";
import { NodeServerDefaultsForm } from "@/features/nodes/node-server-defaults-form";
import { NodeSettingsForm } from "@/features/nodes/node-settings-form";
import { NodeSftpForm } from "@/features/nodes/node-sftp-form";
import { RepointNode } from "@/features/nodes/repoint-node";
import type { Node } from "@/lib/api";
import { useCurrentUser } from "@/lib/session";

export function NodeSettings({ node }: { node: Node }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const mayManage = useMayManageNode(node.id);
  const mayEnroll = useMayEnrollNodes();
  const sections: SettingsNavSection[] = [
    { id: "node-general", title: t`General` },
    { id: "node-capacity", title: t`Capacity` },
    { id: "node-containers", title: t`Container defaults` },
    { id: "node-server-defaults", title: t`Server defaults` },
    { id: "node-sftp", title: t`SFTP and uploads` },
    { id: "node-pulls", title: t`Downloads from a URL` },
    { id: NODE_DAEMON_SECTION, title: t`Daemon` },
    { id: "node-backups", title: t`Backups` },
    { id: "node-backup-downloads", title: t`Backup downloads` },
    ...(mayEnroll ? [{ id: "node-panel-address", title: t`Panel address` }] : []),
    ...(mayManage ? [{ id: "node-maintenance", title: t`Maintenance mode` }] : []),
    // The section itself is for root admins only.
    ...(user?.root_admin === true
      ? [{ id: "node-decommission", title: t`Decommission node` }]
      : []),
  ];
  return (
    <div className="flex min-w-0 flex-col gap-5">
      {!mayManage && (
        <Alert data-settings-read-only="">
          <LockIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You can see the settings of this node, but not change them.</Trans>
          </AlertDescription>
        </Alert>
      )}
      <SettingsLayout sections={sections} label={t`Settings of this node`}>
        <SettingsSection id="node-general" title={t`General`} framed={false}>
          <SettingsPanel>
            <NodeIdentity node={node} />
          </SettingsPanel>
          <SettingsPanel>
            <NodeGeneralForm node={node} />
          </SettingsPanel>
          <section aria-label={t`Tags`} className="min-w-0">
            <SettingsPanel>
              <NodeTagsForm node={node} />
            </SettingsPanel>
          </section>
          <section aria-label={t`Further addresses`} className="min-w-0">
            <SettingsPanel>
              <NodeAddressesForm node={node} />
            </SettingsPanel>
          </section>
        </SettingsSection>
        <SettingsSection id="node-capacity" title={t`Capacity`}>
          <NodeSettingsForm node={node} />
        </SettingsSection>
        <SettingsSection
          id="node-containers"
          title={t`Container defaults`}
          description={<Trans>For the servers of this node.</Trans>}
          framed={false}
        >
          <SettingsPanel>
            <NodeContainerForm node={node} group="containers" />
          </SettingsPanel>
          <section aria-label={t`Server network`} className="min-w-0">
            <SettingsPanel>
              <NodeContainerForm node={node} group="network" />
            </SettingsPanel>
          </section>
          <section aria-label={t`Console limits`} className="min-w-0">
            <SettingsPanel>
              <NodeContainerForm node={node} group="console" />
            </SettingsPanel>
          </section>
        </SettingsSection>
        <SettingsSection
          id="node-server-defaults"
          title={t`Server defaults`}
          description={<Trans>For servers of this node without a value of their own.</Trans>}
        >
          <NodeServerDefaultsForm node={node} />
        </SettingsSection>
        <SettingsSection id="node-sftp" title={t`SFTP and uploads`}>
          <NodeSftpForm node={node} />
        </SettingsSection>
        <SettingsSection id="node-pulls" title={t`Downloads from a URL`}>
          <NodePullForm node={node} />
        </SettingsSection>
        <NodeDaemonSettings node={node} />
        <NodeBackups node={node} />
        <SettingsSection id="node-backup-downloads" title={t`Backup downloads`}>
          <NodeBackupDownloadsForm node={node} />
        </SettingsSection>
        {mayEnroll && <RepointNode node={node} />}
        {mayManage && <NodeMaintenanceSection node={node} />}
        <NodeDecommissionSection node={node} />
      </SettingsLayout>
    </div>
  );
}
