// SPEC-0014 D19, D48, D60 (TASK-0137, P-UI-03): the full install output for
// admins with admin.servers.install_log on the server's node. The panel
// issues an `install.read` data-path token (createInstallLogToken); the live
// output comes from the node's install stream WebSocket (the token in the
// auth message, never in a URL), the full log from GET …/install/log with the
// token as a Bearer header. Output is written to a read-only terminal as
// text, never rendered as HTML. Owners keep the shortened log tail.
import { createDaemonClient } from "@halvo/api-client";
import type { ServerInstallStateState } from "@halvo/ws-types";
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, DownloadIcon, PlayIcon, SquareIcon } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { NodeTrustHint } from "@/components/node-trust-hint";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { TerminalView } from "@/features/console/terminal-view";
import { useTerminalStream } from "@/features/console/use-terminal-stream";
import { isDaemonError, unwrapDaemon } from "@/features/files/daemon";
import { fileErrorMessage } from "@/features/files/file-messages";
import { hasParityRemainder } from "@/features/files/remainder";
import { ApiError, api, type Schemas, type Server, unwrap } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { probeNodeTrust } from "@/lib/node-trust";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import type { useCurrentUser } from "@/lib/session";
import { type ConnectionState, ConsoleSocket } from "@/lib/ws";

type InstallLogToken = Schemas["InstallLogToken"];

function issueToken(serverId: string): Promise<InstallLogToken> {
  return unwrap(
    api.POST("/api/client/servers/{server_id}/install-log-token", {
      params: { path: { server_id: serverId } },
    }),
  );
}

function isFinalTokenError(error: unknown): boolean {
  return error instanceof ApiError && [401, 403, 404, 503].includes(error.status);
}

/** The node origin of `log_url`, checked against the server's install log path. */
export function installLogClient(token: InstallLogToken, serverId: string) {
  const url = new URL(token.log_url);
  if (url.pathname !== `/api/servers/${serverId}/install/log`) {
    throw new Error("install log: unexpected log_url");
  }
  // The generated daemon client takes a File API base URL; only its origin is used.
  return createDaemonClient({
    baseUrl: `${url.origin}/api/servers/${serverId}/fs`,
    token: token.token,
  });
}

/** Saves the full log as a local text file; the token only lives for the request. */
async function downloadFullLog(serverId: string, serverName: string): Promise<void> {
  const token = await issueToken(serverId);
  const client = installLogClient(token, serverId);
  const text = await unwrapDaemon(
    await client.GET("/api/servers/{server_id}/install/log", {
      params: { path: { server_id: serverId } },
      parseAs: "text",
    }),
  );
  saveTextFile(
    `install-${serverName.replace(/[^A-Za-z0-9._-]+/g, "_")}.log`,
    text,
    "text/plain;charset=utf-8",
  );
}

export function canReadInstallLog(
  user: ReturnType<typeof useCurrentUser>,
  server: Server,
): boolean {
  return canPerform(user, "admin.servers.install_log", server) && hasParityRemainder(server);
}

export function InstallOutput({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const [open, setOpen] = useState(false);
  const [downloadState, setDownloadState] = useState<
    { kind: "idle" } | { kind: "pending" } | { kind: "error"; text: string }
  >({ kind: "idle" });

  async function download() {
    if (downloadState.kind === "pending") return;
    setDownloadState({ kind: "pending" });
    try {
      await downloadFullLog(server.id, server.name);
      setDownloadState({ kind: "idle" });
    } catch (error) {
      setDownloadState({
        kind: "error",
        text: isDaemonError(error, "install_log_missing")
          ? t`There is no install log for this server yet.`
          : error instanceof ApiError
            ? problemMessage(i18n, error.code ?? "internal")
            : fileErrorMessage(i18n, error),
      });
    }
  }

  return (
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-3"
      data-install-output=""
    >
      <h3 id={headingId} className="font-semibold">
        <Trans>Full install output</Trans>
      </h3>
      <p className="text-sm text-muted-foreground">
        <Trans>
          The complete output of the last install, with hidden variable values replaced by
          [redacted]. Only admins with the permission to read install logs see it.
        </Trans>
      </p>
      <div className="flex flex-wrap gap-2">
        <Button
          variant="outline"
          className="keeps-label"
          aria-expanded={open}
          onClick={() => setOpen((value) => !value)}
        >
          {open ? <SquareIcon aria-hidden="true" /> : <PlayIcon aria-hidden="true" />}
          {open ? (
            <Trans>Stop following the output</Trans>
          ) : (
            <Trans>Follow the install output</Trans>
          )}
        </Button>
        <Button
          variant="outline"
          aria-busy={downloadState.kind === "pending"}
          aria-disabled={downloadState.kind === "pending"}
          onClick={() => void download()}
        >
          <DownloadIcon aria-hidden="true" />
          {downloadState.kind === "pending" ? (
            <Trans>Preparing…</Trans>
          ) : (
            <Trans>Download the full log</Trans>
          )}
        </Button>
      </div>
      {downloadState.kind === "error" && (
        <p role="alert" className="text-sm break-words text-destructive">
          {downloadState.text}
        </p>
      )}
      {open && <InstallStream serverId={server.id} />}
    </section>
  );
}

function InstallStream({ serverId }: { serverId: string }) {
  const { t, i18n } = useLingui();
  const [connection, setConnection] = useState<ConnectionState>({ kind: "connecting" });
  const [state, setState] = useState<ServerInstallStateState | undefined>(undefined);
  const [generation, setGeneration] = useState(0);
  const stream = useTerminalStream();

  useEffect(() => {
    void generation;
    const socket = new ConsoleSocket({
      fetchToken: () => issueToken(serverId),
      isFinalTokenError,
      probeNode: probeNodeTrust,
      onStateChange: (next) => {
        stream.onConnectionState(next);
        setConnection(next);
      },
      onMessage: (message) => {
        if (message.type === "install_state") setState(message.state);
        else if (message.type === "install_output") stream.writeLines(message.lines);
      },
    });
    socket.start();
    return () => socket.dispose();
  }, [serverId, generation, stream]);

  let status: string;
  switch (connection.kind) {
    case "connecting":
      status = t`Connecting to the install output…`;
      break;
    case "open":
      status =
        state === "running"
          ? t`An install is running. New lines appear as they are written.`
          : state === "succeeded"
            ? t`The last install succeeded.`
            : state === "failed"
              ? t`The last install failed.`
              : state === "none"
                ? t`There is no install log for this server yet.`
                : t`Connected.`;
      break;
    case "reconnecting":
      status = t`Connection lost. Reconnecting…`;
      break;
    case "closed":
      status =
        connection.untrustedNode !== undefined
          ? t`Your browser cannot reach the node securely.`
          : connection.tokenError instanceof ApiError
            ? problemMessage(i18n, connection.tokenError.code ?? "internal")
            : t`Disconnected.`;
      break;
  }

  return (
    <div className="flex min-w-0 flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        {/* A token failure is announced once, by the Alert below (review N5). */}
        <p role="status" className="text-sm text-muted-foreground" data-install-state={state ?? ""}>
          {connection.kind === "closed" && connection.tokenError !== undefined ? "" : status}
        </p>
        {connection.kind === "closed" && connection.untrustedNode === undefined && (
          <Button variant="outline" size="sm" onClick={() => setGeneration((value) => value + 1)}>
            <Trans>Reconnect</Trans>
          </Button>
        )}
      </div>
      {connection.kind === "closed" && connection.tokenError !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>{t`The install output could not be opened`}</AlertTitle>
          <AlertDescription>{status}</AlertDescription>
        </Alert>
      )}
      {connection.kind === "closed" && connection.untrustedNode !== undefined && (
        <NodeTrustHint
          origin={connection.untrustedNode.origin}
          onRetry={() => setGeneration((value) => value + 1)}
        />
      )}
      <TerminalView label={t`Install output`} onReady={stream.attach} />
    </div>
  );
}
