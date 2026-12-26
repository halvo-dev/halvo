// The settings of a node (TASK-0640 Q2), in the look of the panel settings:
// a list of the groups at the left, rows of label, help and control, and one
// save per request in the last row of its group. What changes the node as a
// whole comes last; only decommissioning has the danger border.
import { useLingui } from "@lingui/react/macro";
import {
  SettingsLayout,
  type SettingsNavSection,
  SettingsPanel,
  SettingsSection,
} from "@/components/layout/settings-layout";
import { NodeBackups } from "@/features/backups/node-backups";
import { NodeDecommissionSection } from "@/features/nodes/node-decommission";
import { NodeGeneralForm } from "@/features/nodes/node-general-form";
import { NodeMaintenanceSection } from "@/features/nodes/node-maintenance";
import { NodeTagsForm } from "@/features/nodes/node-remainder";
import { NodeSettingsForm } from "@/features/nodes/node-settings-form";
import { NodeSftpForm } from "@/features/nodes/node-sftp-form";
import { RepointNode } from "@/features/nodes/repoint-node";
import type { Node } from "@/lib/api";
import { useCurrentUser } from "@/lib/session";

export function NodeSettings({ node }: { node: Node }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const sections: SettingsNavSection[] = [
    { id: "node-general", title: t`General` },
    { id: "node-capacity", title: t`Capacity` },
    { id: "node-sftp", title: t`SFTP and uploads` },
    { id: "node-backups", title: t`Backups` },
    { id: "node-panel-address", title: t`Panel address` },
    { id: "node-maintenance", title: t`Maintenance mode` },
    // The section itself is for root admins only.
    ...(user?.root_admin === true
      ? [{ id: "node-decommission", title: t`Decommission node` }]
      : []),
  ];
  return (
    <SettingsLayout sections={sections} label={t`Settings of this node`}>
      <SettingsSection id="node-general" title={t`General`} framed={false}>
        <SettingsPanel>
          <NodeGeneralForm node={node} />
        </SettingsPanel>
        <section aria-label={t`Tags`} className="min-w-0">
          <SettingsPanel>
            <NodeTagsForm node={node} />
          </SettingsPanel>
        </section>
      </SettingsSection>
      <SettingsSection id="node-capacity" title={t`Capacity`}>
        <NodeSettingsForm node={node} />
      </SettingsSection>
      <SettingsSection id="node-sftp" title={t`SFTP and uploads`}>
        <NodeSftpForm node={node} />
      </SettingsSection>
      <NodeBackups node={node} />
      <RepointNode node={node} />
      <NodeMaintenanceSection node={node} />
      <NodeDecommissionSection node={node} />
    </SettingsLayout>
  );
}
