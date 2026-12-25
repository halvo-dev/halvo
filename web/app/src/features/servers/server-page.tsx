import { Trans } from "@lingui/react/macro";
import {
  ConsolePanel,
  ConsoleUnavailable,
  type LiveConsole,
  useServerConsole,
} from "@/features/console/console-panel";
import { ServerMeters } from "@/features/console/server-charts";
import { useConsoleStats } from "@/features/console/use-console";
import { LastExitSummary, ServerDiagnostics } from "@/features/resources/server-resources";
import { StartServerAction } from "@/features/servers/power-controls";
import { ServerFrame } from "@/features/servers/server-frame";
import { useStatusRefreshBurst } from "@/features/servers/server-queries";
import type { Server } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function ServerPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>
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
  const live = useServerConsole(server.id, { onStatus });
  return <OverviewLayout server={server} live={live} />;
}

function OverviewLayout({ server, live }: { server: Server; live?: LiveConsole }) {
  const user = useCurrentUser();
  const canDetails = canPerform(user, "server.details.read", server);
  const canConsole = canPerform(user, "server.console.read", server);
  const offline = server.provisioning === "ready" && server.runtime_state === "offline";
  const history = canDetails ? <LastExitSummary server={server} /> : undefined;
  const notice =
    offline && server.install_state !== "failed" && !server.crash_locked ? (
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <p className="text-sm">
          <Trans>Start the server to send commands.</Trans>
        </p>
        <StartServerAction server={server} />
      </div>
    ) : undefined;
  return (
    <div className="flex min-w-0 flex-col gap-3 md:gap-4">
      <OverviewMeters server={server} live={live} />
      {live !== undefined ? (
        <ConsolePanel server={server} live={live} notice={notice} history={history} />
      ) : (
        <ConsoleUnavailable
          reason={
            !canConsole ? "forbidden" : server.provisioning === "failed" ? "failed" : "pending"
          }
          notice={notice}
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
