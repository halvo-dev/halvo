// Admin lifecycle (SPEC-0005 D28, D30, D32, AC-33): suspend and unsuspend, the
// install-state toggle, the deletion state and delete with the force option.
// The delete dialog names the server and says what force means.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { BanIcon, CheckIcon, CircleAlertIcon, PlayIcon, Trash2Icon, XIcon } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Label } from "@/components/ui/label";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass } from "@/features/eggs/form-fields";
import { serverKeys } from "@/features/servers/server-queries";
import { useDeletionStateLabel } from "@/features/servers/server-ui";
import { type AdminServer, ApiError, api, problemCodeFromType, unwrap } from "@/lib/api";
import { failureText, idempotencyKey } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

/** The deletion state of a server (D32), with a retry for a failed deletion. */
export function DeletionNotice({ admin }: { admin: AdminServer }) {
  const { i18n } = useLingui();
  const label = useDeletionStateLabel();
  const deletion = admin.deletion;
  if (deletion === null || deletion === undefined) return null;
  const code = deletion.error_type !== null ? problemCodeFromType(deletion.error_type) : undefined;
  return (
    <Alert variant="destructive" className="mb-6" data-banner={`deletion-${deletion.state}`}>
      <Trash2Icon aria-hidden="true" />
      <AlertTitle>{label(deletion.state)}</AlertTitle>
      <AlertDescription className="flex flex-col gap-1">
        {deletion.state === "pending" && (
          <p>
            <Trans>
              The node is deleting the server. Its allocations stay assigned until the node
              confirms.
            </Trans>
          </p>
        )}
        {deletion.state === "failed" && (
          <p>
            <Trans>
              The node could not delete the server; it is retried automatically. Delete again to
              retry now, or force the deletion.
            </Trans>
          </p>
        )}
        {deletion.state === "forced" && (
          <p>
            <Trans>
              Allocations and subusers were released. The panel keeps asking the node to remove the
              server's data until it confirms.
            </Trans>
          </p>
        )}
        {code !== undefined && (
          <p>
            {problemMessage(i18n, code)} <code className="text-xs">({code})</code>
          </p>
        )}
      </AlertDescription>
    </Alert>
  );
}

export function LifecycleSection({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const deleting = admin.deletion !== null && admin.deletion !== undefined;
  const canSuspend = canPerform(user, "admin.servers.suspend", admin.server) && !deleting;
  const canInstallState = canPerform(user, "admin.servers.reinstall", admin.server) && !deleting;
  const canDelete =
    canPerform(user, "admin.servers.delete", admin.server) && admin.deletion?.state !== "forced";
  if (!canSuspend && !canInstallState && !canDelete) return null;
  return (
    <PreviewSection title={t`Status and deletion`} className="border-destructive/40">
      {canSuspend && <SuspensionControl admin={admin} onChanged={onChanged} />}
      {canInstallState && <InstallStateControl admin={admin} onChanged={onChanged} />}
      {canDelete && <DeleteControl admin={admin} onChanged={onChanged} />}
    </PreviewSection>
  );
}

/** One action of the section: what it does on the left, its buttons on the right. */
function ActionRow({
  title,
  text,
  actions,
  children,
}: {
  title: string;
  text: ReactNode;
  actions: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-2 not-first:border-t not-first:pt-4">
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-8 gap-y-3">
        <div className="flex min-w-0 max-w-prose grow basis-80 flex-col gap-1">
          <h3 className="text-sm font-semibold">{title}</h3>
          <p className="text-sm text-muted-foreground">{text}</p>
        </div>
        <div className="flex flex-wrap gap-2">{actions}</div>
      </div>
      {children}
    </div>
  );
}

function SuspensionControl({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const [status, setStatus] = useState("");
  const server = admin.server;
  const suspended = server.suspended === true;

  async function toggle(): Promise<string | undefined> {
    try {
      const result = await unwrap(
        api.POST("/api/application/servers/{server_id}/suspension", {
          params: { path: { server_id: server.id } },
          body: { suspended: !suspended },
        }),
      );
      setStatus(
        result.suspended
          ? result.stop_command_id !== null
            ? t`The server is suspended and is being stopped.`
            : t`The server is suspended.`
          : t`The server is no longer suspended. It was not started.`,
      );
      await onChanged();
      await queryClient.invalidateQueries({ queryKey: serverKeys.all });
      await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
      return undefined;
    } catch (error) {
      return failureText(i18n, error, t`The change could not be saved. Try again.`);
    }
  }

  return (
    <ActionRow
      title={t`Suspension`}
      text={
        suspended
          ? t`The server is suspended: it cannot start, and owners and subusers can only look at it.`
          : t`Suspending stops the server, ends every open session and blocks every action of owners and subusers.`
      }
      actions={
        <ConfirmDialog
          trigger={
            suspended ? (
              <>
                <PlayIcon aria-hidden="true" />
                <Trans>Unsuspend</Trans>
              </>
            ) : (
              <>
                <BanIcon aria-hidden="true" />
                <Trans>Suspend</Trans>
              </>
            )
          }
          triggerVariant={suspended ? "outline" : "destructive"}
          title={suspended ? t`Unsuspend ${server.name}?` : t`Suspend ${server.name}?`}
          description={
            suspended ? (
              <Trans>
                The owner and subusers get their permissions back. The server is not started.
              </Trans>
            ) : (
              <Trans>
                A running server is stopped, every console, file and SFTP session ends, and the
                owner and subusers can only look at the server until you unsuspend it.
              </Trans>
            )
          }
          confirmLabel={suspended ? t`Unsuspend server` : t`Suspend server`}
          pendingLabel={t`Saving…`}
          destructive={!suspended}
          onConfirm={toggle}
        />
      }
    >
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </ActionRow>
  );
}

function InstallStateControl({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const reasonId = useId();
  const [status, setStatus] = useState("");
  const server = admin.server;
  const installing = admin.install.state === "pending" || admin.install.state === "running";

  async function set(installed: boolean): Promise<string | undefined> {
    try {
      await unwrap(
        api.POST("/api/application/servers/{server_id}/install-state", {
          params: { path: { server_id: server.id } },
          body: { installed },
        }),
      );
      setStatus(installed ? t`Marked as installed.` : t`Marked as failed.`);
      await onChanged();
      return undefined;
    } catch (error) {
      if (error instanceof ApiError && error.code === "server_installing") {
        return t`An install is pending or running. Wait until it has finished.`;
      }
      return failureText(i18n, error, t`The install state could not be changed. Try again.`);
    }
  }

  return (
    <ActionRow
      title={t`Install state`}
      text={
        <Trans>
          Override the install state when an install failed for reasons outside Halvo, or to block
          the start of a broken server.
        </Trans>
      }
      actions={
        <>
          <ConfirmDialog
            trigger={
              <>
                <CheckIcon aria-hidden="true" />
                <Trans>Mark as installed</Trans>
              </>
            }
            triggerDisabled={installing || admin.install.state === "succeeded"}
            triggerDescribedBy={installing ? reasonId : undefined}
            title={t`Mark ${server.name} as installed?`}
            description={
              <Trans>The server can start without running the install script again.</Trans>
            }
            confirmLabel={t`Mark as installed`}
            pendingLabel={t`Saving…`}
            onConfirm={() => set(true)}
          />
          <ConfirmDialog
            trigger={
              <>
                <XIcon aria-hidden="true" />
                <Trans>Mark as failed</Trans>
              </>
            }
            triggerDisabled={installing || admin.install.state === "failed"}
            triggerDescribedBy={installing ? reasonId : undefined}
            title={t`Mark ${server.name} as failed?`}
            description={
              <Trans>The server cannot start until it is reinstalled or marked as installed.</Trans>
            }
            confirmLabel={t`Mark as failed`}
            pendingLabel={t`Saving…`}
            destructive
            onConfirm={() => set(false)}
          />
        </>
      }
    >
      {installing && (
        <p id={reasonId} className="text-sm text-muted-foreground">
          <Trans>
            An install is pending or running; the state can be changed when it has finished.
          </Trans>
        </p>
      )}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </ActionRow>
  );
}

function DeleteControl({
  admin,
  onChanged,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const forceId = useId();
  const keepId = useId();
  const [force, setForce] = useState(false);
  // SPEC-0006 D29: kept by default (Pelican's checkbox default).
  const [keepBackups, setKeepBackups] = useState(true);
  const [status, setStatus] = useState("");
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);
  const server = admin.server;
  const name = server.name;
  const failed = admin.deletion?.state === "failed";

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/application/servers/{server_id}", {
          params: {
            path: { server_id: server.id },
            query: { force, keep_backups: keepBackups },
            header: {
              "Idempotency-Key": idempotencyKey(lastAttempt, {
                server: server.id,
                force,
                keepBackups,
                attempt: admin.deletion?.state ?? "none",
              }),
            },
          },
        }),
      );
      lastAttempt.current = undefined;
      setStatus(force ? t`The server was force-deleted.` : t`The deletion was queued.`);
      setForce(false);
      setKeepBackups(true);
      queryClient.removeQueries({ queryKey: serverKeys.detail(server.id) });
      await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
      await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
      await onChanged();
      return undefined;
    } catch (error) {
      if (error instanceof ApiError) lastAttempt.current = undefined;
      return failureText(i18n, error, t`The server could not be deleted. Try again.`);
    }
  }

  return (
    <ActionRow
      title={t`Delete`}
      text={
        <Trans>
          Deleting removes the server, its files and its subusers on the node. Owners and subusers
          lose access at once.
        </Trans>
      }
      actions={
        <ConfirmDialog
          trigger={
            <>
              <Trash2Icon aria-hidden="true" />
              {failed ? <Trans>Retry the deletion</Trans> : <Trans>Delete server</Trans>}
            </>
          }
          triggerVariant="destructive"
          title={t`Delete ${name}?`}
          description={
            <Trans>
              The server “{name}” and all its files are deleted on the node. This cannot be undone.
            </Trans>
          }
          confirmLabel={force ? t`Force delete server` : t`Delete server`}
          pendingLabel={t`Deleting…`}
          destructive
          onConfirm={remove}
          onOpenChange={(open) => {
            if (!open) {
              setForce(false);
              setKeepBackups(true);
            }
          }}
        >
          <div className="flex flex-col gap-1">
            <Label htmlFor={keepId} className="w-fit cursor-pointer leading-snug">
              <input
                id={keepId}
                type="checkbox"
                className={checkboxClass}
                checked={keepBackups}
                onChange={(event) => setKeepBackups(event.currentTarget.checked)}
                aria-describedby={`${keepId}-hint`}
              />
              {t`Keep the backups`}
            </Label>
            <p id={`${keepId}-hint`} className="ps-6 text-sm text-muted-foreground">
              {keepBackups ? (
                <Trans>
                  The backups stay in the backup list as backups of a deleted server; admins can
                  restore them or create a new server from them.
                </Trans>
              ) : (
                <Trans>All backups of the server are deleted too. This cannot be undone.</Trans>
              )}
            </p>
          </div>
          <div className="flex flex-col gap-1">
            <Label htmlFor={forceId} className="w-fit cursor-pointer leading-snug">
              <input
                id={forceId}
                type="checkbox"
                className={checkboxClass}
                checked={force}
                onChange={(event) => setForce(event.currentTarget.checked)}
                aria-describedby={`${forceId}-hint`}
              />
              {t`Force the deletion`}
            </Label>
            <p id={`${forceId}-hint`} className="ps-6 text-sm text-muted-foreground">
              <Trans>
                Releases the allocations and subusers now, even if the node is offline or the
                deletion failed. The panel keeps asking the node to remove the data; until then the
                node may still hold files and a container of this server.
              </Trans>
            </p>
          </div>
        </ConfirmDialog>
      }
    >
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
      {admin.deletion?.state === "pending" && (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <CircleAlertIcon aria-hidden="true" className="size-4 shrink-0" />
          <Trans>A deletion is already running; force it if the node does not finish.</Trans>
        </p>
      )}
    </ActionRow>
  );
}
