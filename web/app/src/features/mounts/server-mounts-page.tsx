// `/servers/$serverId/mounts` (SPEC-0011 AC-07; P-UI-12): the server's mounts.
// TASK-0435: an admin sees the admin editor (the node's fitting mounts, the
// enabled ones checked) instead of the owner's read-only list.
import { AdminServerSection } from "@/features/admin-servers/admin-server-sections";
import { AdminGroup, useAdminView } from "@/features/eggs/admin-server-page";
import { AdminServerMounts, ServerMountsSection } from "@/features/mounts/server-mounts";
import { ServerFrame } from "@/features/servers/server-frame";
import type { Server } from "@/lib/api";

export function ServerMountsPage({ serverId }: { serverId: string }) {
  return <ServerFrame serverId={serverId}>{(server) => <MountsTab server={server} />}</ServerFrame>;
}

function MountsTab({ server }: { server: Server }) {
  const view = useAdminView(server);
  // The owner's list also stands in, below the error, when the admin data could
  // not be loaded. The group keeps its place in the tree, so its switch keeps
  // the focus.
  return (
    <div className="flex min-w-0 flex-col gap-6">
      {!view.enabled && <ServerMountsSection server={server} />}
      <AdminGroup key="admin" view={view} first={view.enabled}>
        {(admin) => (
          <AdminServerSection id="server-mounts" report={view.report}>
            <AdminServerMounts admin={admin} deleting={view.deleting} onChanged={view.onChanged} />
          </AdminServerSection>
        )}
      </AdminGroup>
      {view.enabled && view.state.isError && <ServerMountsSection server={server} />}
    </div>
  );
}
