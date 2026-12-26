import { useContext } from "react";
import {
  ConsolePanel,
  ConsoleUnavailable,
  type LiveConsole,
  useServerConsole,
} from "@/features/console/console-panel";
import { ServerMeters } from "@/features/console/server-charts";
import { useConsoleStats } from "@/features/console/use-console";
import { LastExitSummary, ServerDiagnostics } from "@/features/resources/server-resources";
import { LiveStateContext, useDropLiveState } from "@/features/servers/live-state";
import { StartServerAction } from "@/features/servers/power-controls";
import { ServerFrame } from "@/features/servers/server-frame";
import { useStatusRefreshBurst } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function ServerPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId} overview>
      {(server) => <ServerOverview key={server.id} server={server} />}
    </ServerFrame>
  );
}

function ServerOverview({ server }: { server: Server }) {
  const user = useCurrentUser();
  // Before provisioning is ready, the node would close the console with 4410.
  if (canPerform(user, "server.console.read", server) && server.provisioning === "ready") {
    return <LiveOverview server={server} />;
  }
  return <OverviewLayout server={server} />;
}

function LiveOverview({ server }: { server: Server }) {
  // REST can receive last_exit and last_crash after the change reaches the socket.
  const onStatus = useStatusRefreshBurst(server.id);
  const reportLive = useContext(LiveStateContext);
  const live = useServerConsole(server.id, {
    onStatus: (state) => {
      onStatus(state);
      reportLive(state);
    },
  });
  useDropLiveState(live.connection.kind === "open");
  return <OverviewLayout server={server} live={live} />;
}

function OverviewLayout({ server, live }: { server: Server; live?: LiveConsole }) {
  const user = useCurrentUser();
  const canDetails = canPerform(user, "server.details.read", server);
  const canConsole = canPerform(user, "server.console.read", server);
  const history = canDetails ? <LastExitSummary server={server} /> : undefined;
  return (
    // The negative margin takes back a part of the page's end padding, so the
    // console and the diagnostics line stay close to one screen at 1440×900.
    <div className="-mb-4 flex min-w-0 flex-col gap-3 md:-mb-6 md:gap-4">
      <OverviewMeters server={server} live={live} />
      {live !== undefined ? (
        <ConsolePanel
          server={server}
          live={live}
          startAction={<StartServerAction server={server} />}
          history={history}
        />
      ) : (
        <ConsoleUnavailable
          reason={
            !canConsole ? "forbidden" : server.provisioning === "failed" ? "failed" : "pending"
          }
          history={history}
        />
      )}
      {canDetails && <ServerDiagnostics server={server} />}
    </div>
  );
}

function OverviewMeters({ server, live }: { server: Server; live: LiveConsole | undefined }) {
  const user = useCurrentUser();
  const canConsole = canPerform(user, "server.console.read", server);
  const samples = useConsoleStats(live?.stats);
  return (
    <ServerMeters
      samples={samples}
      windowMs={live?.windowMs ?? 10 * 60_000}
      stale={live !== undefined && live.connection.kind !== "open"}
      fallback={
        canPerform(user, "server.details.read", server) ||
        canPerform(user, "admin.servers.read", server)
          ? server.resources
          : undefined
      }
      unavailable={
        !canConsole
          ? "forbidden"
          : !server.node_online
            ? "node_offline"
            : server.provisioning !== "ready"
              ? "pending"
              : server.runtime_state === "offline"
                ? "offline"
                : undefined
      }
      cpuLimitPercent={
        server.limits.unlimited?.cpu === true ? undefined : server.limits.cpu_percent
      }
      diskLimitBytes={
        server.limits.unlimited?.disk === true ? undefined : server.limits.disk_mib * 1024 * 1024
      }
      historyServerId={canConsole ? server.id : undefined}
    />
  );
}
