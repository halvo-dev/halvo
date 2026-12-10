import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { KeyRoundIcon, ShieldIcon } from "lucide-react";
import { type ReactNode, useEffect, useId, useState } from "react";
import { CopyButton } from "@/components/ui/copy-button";
import {
  ConsolePanel,
  ConsoleUnavailable,
  type LiveConsole,
  useServerConsole,
} from "@/features/console/console-panel";
import { ServerMeters } from "@/features/console/server-charts";
import { LastExitSummary, ServerDiagnostics } from "@/features/resources/server-resources";
import { PowerControls, StartServerAction } from "@/features/servers/power-controls";
import { CrashFacts } from "@/features/servers/runtime-notices";
import { ServerFrame } from "@/features/servers/server-frame";
import { useStatusRefreshBurst } from "@/features/servers/server-queries";
import { ServerStateBadge } from "@/features/servers/server-state-badge";
import { formatAddress } from "@/features/servers/server-ui";
import type { Server } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/**
 * `/servers/$serverId`: console first (TASK-0292, page audit P-02). From
 * 1280 px two columns: the console on the left (down to the viewport bottom,
 * resizable, TASK-0322), a calm rail on the right (TASK-0433): "State and
 * controls" (state, address, power, the links to the SFTP connection and the
 * admin view), the compact usage tiles with the history behind a
 * disclosure, and the resource facts as one closed "Diagnostics" disclosure.
 * Narrower, the same blocks stack: state and controls, console, usage.
 */
export function ServerPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId} factsInPage>
      {(server) => <ServerOverview server={server} />}
    </ServerFrame>
  );
}

function ServerOverview({ server }: { server: Server }) {
  const user = useCurrentUser();
  // The server exists on the node only once provisioning is ready; before
  // that the daemon closes the console with the final 4410.
  if (canPerform(user, "server.console.read", server) && server.provisioning === "ready") {
    return <LiveOverview server={server} />;
  }
  return <OverviewLayout server={server} live={undefined} />;
}

/**
 * The page owns the console connection, so the console and the meters share
 * its frames. TASK-0473: every state change the console sees starts a burst
 * of rereads of the server, so the state, the last exit, the crash facts and
 * the crash card do not wait for the next refresh.
 */
function LiveOverview({ server }: { server: Server }) {
  const onStatus = useStatusRefreshBurst(server.id);
  const live = useServerConsole(server.id, { onStatus });
  return <OverviewLayout server={server} live={live} />;
}

function OverviewLayout({ server, live }: { server: Server; live: LiveConsole | undefined }) {
  const user = useCurrentUser();
  const canDetails = canPerform(user, "server.details.read", server);
  const canConsole = canPerform(user, "server.console.read", server);
  const offline = server.provisioning === "ready" && server.runtime_state === "offline";
  // SPEC-0014 D37: the crash-loop alert above the page already shows the crash.
  const crash =
    canDetails && server.crash_locked !== true && server.last_crash != null
      ? server.last_crash
      : undefined;
  const exitFacts = canDetails ? (
    <>
      <LastExitSummary server={server} />
      {crash !== undefined && <CrashFacts crash={crash} />}
    </>
  ) : null;
  const hasExitFacts =
    canDetails &&
    ((server.last_exit !== null && server.last_exit !== undefined) || crash !== undefined);
  // TASK-0485: while the console's crash summary is shown (also before the
  // server resource reports the stop), it alone shows the last exit.
  const [consoleCrash, setConsoleCrash] = useState(false);

  // Offline: the start call and the last exit sit in the console area. Running:
  // the last exit (e.g. an automatic restart after a crash) stays a quiet line above.
  const consoleNotice = offline ? <OfflineNotice server={server} facts={exitFacts} /> : undefined;

  let consoleArea: ReactNode;
  if (live !== undefined) {
    consoleArea = (
      <ConsolePanel
        server={server}
        live={live}
        notice={consoleNotice}
        onCrashSummary={setConsoleCrash}
      />
    );
  } else if (!canConsole) {
    consoleArea = <ConsoleUnavailable reason="forbidden" notice={consoleNotice} />;
  } else {
    consoleArea = (
      <ConsoleUnavailable
        reason={server.provisioning === "failed" ? "failed" : "pending"}
        notice={consoleNotice}
      />
    );
  }

  return (
    <div className="flex flex-col gap-6">
      {!offline && hasExitFacts && !consoleCrash && (
        <div className="flex flex-col gap-1">{exitFacts}</div>
      )}
      <div className="grid min-w-0 grid-cols-1 gap-3 md:gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(19rem,22rem)] xl:grid-rows-[auto_auto_1fr] xl:gap-x-6 xl:gap-y-4">
        <StatusPanel server={server} className="xl:col-start-2 xl:row-start-1" />
        {/* TASK-0322: the console sizes itself (to the viewport bottom or the
            height the person dragged), not to the rail's height. */}
        <div className="min-w-0 xl:col-start-1 xl:row-span-3 xl:row-start-1 xl:self-start">
          {consoleArea}
        </div>
        <RailBlock className="xl:col-start-2 xl:row-start-2 xl:self-start">
          <ServerMeters
            samples={live?.samples ?? []}
            windowMs={live?.windowMs ?? 10 * 60_000}
            stale={live !== undefined && live.connection.kind !== "open"}
            // Review B3: an admin reads the panel's sample through the admin
            // API (a delegated node admin has no server.* key), as on the
            // former admin page; console, history and actions keep their keys.
            fallback={
              canDetails || canPerform(user, "admin.servers.read", server)
                ? server.resources
                : undefined
            }
            cpuLimitPercent={
              server.limits.unlimited?.cpu === true ? undefined : server.limits.cpu_percent
            }
            // TASK-0343: the history needs server.console.read, like the live values.
            historyServerId={canConsole ? server.id : undefined}
          />
        </RailBlock>
        {/* TASK-0433: the closed disclosure sits at the end of the rail, so
            the console keeps the viewport and the page does not scroll. */}
        {canDetails && (
          <div className="min-w-0 xl:col-start-2 xl:row-start-3 xl:self-start">
            <ServerDiagnostics server={server} />
          </div>
        )}
        {/* Phones: the state row above the console has no room for the links. */}
        <RailLinks server={server} className="md:hidden" />
      </div>
    </div>
  );
}

function RailBlock({ className, children }: { className?: string; children: ReactNode }) {
  return (
    <div className={`min-w-0 rounded-xl border bg-panel p-4 shadow-sm ${className ?? ""}`}>
      {children}
    </div>
  );
}

/** The start call inside an offline console, with the last exit as its reason. */
function OfflineNotice({ server, facts }: { server: Server; facts: ReactNode }) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
      <div className="flex min-w-0 flex-col gap-1">
        <p className="text-sm font-semibold">
          <Trans>The server is offline.</Trans>
        </p>
        {facts}
      </div>
      <StartServerAction server={server} />
    </div>
  );
}

/**
 * The rail's first block, "State and controls" (TASK-0433 AC-01): the state
 * with how long it has run, the game address with copy, the power group and
 * the links to the SFTP connection (Settings > About this server, TASK-0322)
 * and the admin view.
 */
function StatusPanel({ server, className }: { server: Server; className?: string }) {
  const { t } = useLingui();
  const headingId = useId();
  const primary = server.primary_allocation;
  const address =
    primary !== null && primary !== undefined ? formatAddress(primary.ip, primary.port) : undefined;
  const startedAt = server.applied_resources?.container?.started_at;
  return (
    <section
      aria-labelledby={headingId}
      // TASK-0433 (phones, < md): no card, one row with the state and the
      // power buttons, the address under it, so the console gets the screen.
      className={`grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1.5 md:flex md:flex-col md:items-stretch md:gap-4 md:rounded-xl md:border md:bg-panel md:p-4 md:shadow-sm ${className ?? ""}`}
      data-state-panel=""
    >
      <h2 id={headingId} className="text-section max-md:sr-only">
        <Trans>State and controls</Trans>
      </h2>
      <div className="contents md:flex md:min-w-0 md:flex-col md:gap-1">
        <div className="col-start-1 row-start-1 flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 text-base font-semibold">
          <ServerStateBadge server={server} />
          {server.runtime_state === "running" && startedAt !== undefined && startedAt !== null && (
            <Uptime since={startedAt} />
          )}
        </div>
        {address !== undefined && (
          <div
            className="col-span-2 row-start-2 flex min-w-0 items-center justify-between gap-2"
            data-fact="game-address"
          >
            <span className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
              <span className="sr-only">
                <Trans>Address:</Trans>{" "}
              </span>
              <code translate="no" className="font-mono text-sm break-all">
                {address}
              </code>
              {/* TASK-0322: the alias moved here from the removed header block. */}
              {primary?.alias != null && primary.alias !== "" && (
                <span
                  translate="no"
                  className="font-mono text-sm break-all text-muted-foreground"
                  data-fact="alias"
                >
                  ({primary.alias})
                </span>
              )}
            </span>
            <CopyButton iconOnly value={address} label={t`Copy the server address`} />
          </div>
        )}
      </div>
      <PowerControls server={server} phoneRow />
      <RailLinks server={server} className="max-md:hidden" />
    </section>
  );
}

const MINUTE = 60_000;

/** "for 3 h 12 min", from the start time of the running container; refreshed every minute. */
function Uptime({ since }: { since: string }) {
  const { t, i18n } = useLingui();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), MINUTE);
    return () => clearInterval(timer);
  }, []);
  const started = Date.parse(since);
  if (Number.isNaN(started)) return null;
  const total = Math.max(0, Math.floor((now - started) / MINUTE));
  const days = Math.floor(total / (24 * 60));
  const hours = Math.floor((total % (24 * 60)) / 60);
  const minutes = total % 60;
  const unit = (value: number, name: "day" | "hour" | "minute") =>
    new Intl.NumberFormat(i18n.locale, { style: "unit", unit: name, unitDisplay: "short" }).format(
      value,
    );
  const parts =
    days > 0
      ? [unit(days, "day"), unit(hours, "hour")]
      : hours > 0
        ? [unit(hours, "hour"), unit(minutes, "minute")]
        : [unit(minutes, "minute")];
  const span = parts.join(" ");
  return (
    <span className="text-sm font-normal text-muted-foreground max-md:sr-only" data-fact="uptime">
      <time dateTime={since} title={formatDateTime(since, i18n.locale)}>
        {t`for ${span}`}
      </time>
    </span>
  );
}

const railLinkClass =
  "inline-flex w-fit items-center gap-1 rounded-sm text-sm text-muted-foreground underline-offset-4 hover:text-foreground hover:underline focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

/**
 * The quiet links under the power group. "Connection (SFTP)" leads to
 * Settings > About this server, the one place with the whole SFTP connection
 * (TASK-0433 AC-01). Both are hidden only (S-01). TASK-0435: the admin
 * sections are part of this page's Settings tab now.
 */
function RailLinks({ server, className }: { server: Server; className?: string }) {
  const user = useCurrentUser();
  const sftp = canPerform(user, "server.files.sftp", server);
  const admin = canPerform(user, "admin.servers.read", server);
  if (!sftp && !admin) return null;
  return (
    <div className={`flex flex-wrap gap-x-4 gap-y-1 border-t pt-3 ${className ?? ""}`}>
      {sftp && (
        <Link
          to="/servers/$serverId/settings"
          params={{ serverId: server.id }}
          className={railLinkClass}
          data-rail-link="sftp"
        >
          <KeyRoundIcon aria-hidden="true" className="size-3.5" />
          <Trans>Connection (SFTP)</Trans>
        </Link>
      )}
      {admin && (
        <Link
          to="/servers/$serverId/settings"
          params={{ serverId: server.id }}
          hash="server-install"
          className={railLinkClass}
          data-rail-link="admin"
        >
          <ShieldIcon aria-hidden="true" className="size-3.5" />
          <Trans>Install and lifecycle (admin)</Trans>
        </Link>
      )}
    </div>
  );
}
