// SPEC-0014 D70 (TASK-0183): while the server's node is in maintenance mode,
// power, console, files, SFTP, backups and schedule runs answer 409
// node_maintenance. The notice says why before an action fails; it names no
// node and shows nothing else about it.
import { Trans } from "@lingui/react/macro";
import { WrenchIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import type { Server } from "@/lib/api";

export function NodeMaintenanceBanner({ server }: { server: Pick<Server, "node_maintenance"> }) {
  if (server.node_maintenance !== true) return null;
  // TASK-0309 (density rule 10): the effect stays visible; the full list of
  // paused actions sits behind "What is paused". Static notice, no live region.
  return (
    <Callout
      className="mb-3 md:mb-4"
      data-banner="node-maintenance"
      icon={<WrenchIcon aria-hidden="true" />}
      title={<Trans>The node of this server is in maintenance</Trans>}
      description={
        <Trans>
          You can look at the server, but most actions are paused. Please try again later.
        </Trans>
      }
      detailsLabel={<Trans>What is paused</Trans>}
      details={
        <p>
          <Trans>
            An admin is working on the node. Until the maintenance has finished you can look at the
            server, but not start or stop it, use the console, files or SFTP, or create, restore,
            download or delete backups. Scheduled tasks do not run. Please try again later.
          </Trans>
        </p>
      }
    />
  );
}
