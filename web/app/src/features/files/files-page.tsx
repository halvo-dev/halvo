import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { RestoreBanner } from "@/features/backups/backup-ui";
import { FileBrowser, FolderSkeleton } from "@/features/files/file-browser";
import { errorCode, fileErrorMessage } from "@/features/files/file-messages";
import { hasParityRemainder } from "@/features/files/remainder";
import { useFilesApi } from "@/features/files/use-files-api";
import { NodeMaintenanceBanner } from "@/features/servers/node-maintenance-banner";
import { PowerFailure } from "@/features/servers/power-failure";
import { ServerHeader, useServerMissing } from "@/features/servers/server-frame";
import { isRestoring, serverQueryOptions } from "@/features/servers/server-queries";
import { ServerTabs } from "@/features/servers/server-tabs";
import { SuspendedBanner } from "@/features/servers/server-ui";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** Why the file manager cannot open at all (the read token was refused, § 2.2). */
export function FilesUnavailable({
  error,
  onRetry,
  retrying,
}: {
  error: unknown;
  onRetry: () => void;
  retrying?: boolean | undefined;
}) {
  const { t, i18n } = useLingui();
  const code = errorCode(error);
  let title: string;
  let retry = true;
  switch (code) {
    case "not_found":
      title = t`This server does not exist or you cannot access it.`;
      retry = false;
      break;
    case "forbidden":
      title = t`You do not have permission to see the files of this server.`;
      retry = false;
      break;
    case "node_offline":
      title = t`The node of this server is offline. Files are available again when it is back.`;
      break;
    case "server_not_ready":
      title = t`The server is not set up on its node yet.`;
      break;
    default:
      title = t`The files could not be opened`;
  }
  const detail =
    code === undefined ||
    !["not_found", "forbidden", "node_offline", "server_not_ready"].includes(code);
  return (
    <LoadError
      title={title}
      {...(detail ? { description: fileErrorMessage(i18n, error) } : {})}
      {...(retry ? { onRetry, retrying } : {})}
      actions={
        <Link to="/servers" className={buttonVariants({ variant: "outline" })}>
          <Trans>Back to servers</Trans>
        </Link>
      }
    />
  );
}

/**
 * The tokens could not be renewed any more (review finding 3): the page and any
 * editor buffer stay, writes are locked, and "Reconnect" renews the tokens in place.
 */
export function ConnectionLostAlert({
  error,
  onReconnect,
  children,
}: {
  error: unknown;
  onReconnect: () => Promise<void>;
  children?: ReactNode;
}) {
  const { i18n } = useLingui();
  const [pending, setPending] = useState(false);
  return (
    <Alert variant="destructive" className="mb-4">
      <CircleAlertIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>The connection to the server files was lost</Trans>
      </AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-3">
        <p>{fileErrorMessage(i18n, error)}</p>
        <p>
          <Trans>
            Nothing on this page was discarded. Saving and other changes are locked until you
            reconnect.
          </Trans>
        </p>
        <div className="flex flex-wrap gap-2">
          <Button
            variant="outline"
            aria-busy={pending}
            aria-disabled={pending}
            onClick={() => {
              if (pending) return;
              setPending(true);
              void onReconnect().finally(() => setPending(false));
            }}
          >
            {pending ? <Trans>Reconnecting…</Trans> : <Trans>Reconnect</Trans>}
          </Button>
          {children}
        </div>
      </AlertDescription>
    </Alert>
  );
}

/** `/servers/$serverId/files?path=<dir>` (§ 7.1). */
export function FilesPage({ serverId, path }: { serverId: string; path: string }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const server = useQuery(serverQueryOptions(serverId));
  const missing = useServerMissing(server);
  const { state, retry, reconnect } = useFilesApi(serverId);

  let body: ReactNode;
  if (state.kind === "loading") {
    body = (
      <div aria-busy="true" className="flex min-w-0 flex-col gap-4">
        {/* The page's own head, so only the list still has to come. */}
        <p className="flex min-h-10 items-center text-section">
          <Trans>Server files</Trans>
        </p>
        <Skeleton aria-hidden="true" className="h-10 w-full" />
        <FolderSkeleton label={t`Opening the files…`} />
      </div>
    );
  } else if (state.kind === "error") {
    body = <FilesUnavailable error={state.error} onRetry={retry} retrying={state.retrying} />;
  } else {
    body = (
      <>
        {state.lost !== undefined && (
          <ConnectionLostAlert error={state.lost} onReconnect={reconnect} />
        )}
        <FileBrowser
          api={state.api}
          path={path}
          userId={user?.id}
          restoring={server.data !== undefined && isRestoring(server.data)}
          remainder={hasParityRemainder(server.data)}
          sftp={server.data !== undefined && canPerform(user, "server.files.sftp", server.data)}
        />
      </>
    );
  }

  return (
    <>
      {/* TASK-0298 (P-02): the same header as every other server tab. */}
      <ServerHeader
        title={server.data?.name ?? (missing ? t`Server not found` : t`Server`)}
        server={server.data}
      />
      {!missing && <ServerTabs serverId={serverId} server={server.data} />}
      {server.data !== undefined && <PowerFailure server={server.data} />}
      {server.data !== undefined && <SuspendedBanner server={server.data} />}
      {server.data !== undefined && <RestoreBanner server={server.data} />}
      {server.data !== undefined && <NodeMaintenanceBanner server={server.data} />}
      {body}
    </>
  );
}
