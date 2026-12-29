// Mounts of one server (SPEC-0011 AC-07, D15, D19, D29; P-INFRA-07, P-UI-12):
// the admin section of the admin server page (every fitting mount, set as a
// whole with admin.mounts.manage) and the client page `/servers/$id/mounts`
// (users switch user-mountable mounts with server.mounts.update). Both never
// show a host path (ServerMount). Changes apply at the next start
// (config_pending_restart); while the server transfers they are refused (D29).

import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { HardDriveIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { EmptyState } from "@/components/ui/empty-state";
import { Badge, QueryFrame } from "@/features/account/account-ui";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass } from "@/features/eggs/form-fields";
import { MOUNT_LIMITS, type ServerMount } from "@/features/mounts/mount-model";
import {
  adminServerMountsQueryOptions,
  mountKeys,
  serverMountsQueryOptions,
} from "@/features/mounts/mount-queries";
import { SectionHead } from "@/features/servers/section-head";
import { serverKeys } from "@/features/servers/server-queries";
import { useFocusKeeper } from "@/lib/action-focus";
import { type AdminServer, ApiError, api, type Server, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

function useMountFailureText() {
  const { t, i18n } = useLingui();
  return (error: unknown): string => {
    if (error instanceof ApiError) {
      switch (error.code) {
        case "mount_invalid":
          return t`Two of the mounts would use the same or nested container paths, or more than 32 mounts would be enabled.`;
        case "mount_not_allowed":
          return t`One of the mounts is not allowed for this server's node or egg (any more). Reload the list.`;
        case "server_transferring":
          return t`The server is being moved to another node. Change its mounts when the transfer has finished.`;
        default:
          break;
      }
    }
    return failureText(i18n, error, t`The mounts could not be saved. Try again.`);
  };
}

function MountLine({ mount, nameId }: { mount: ServerMount; nameId?: string }) {
  const { t } = useLingui();
  return (
    <span className="flex min-w-0 flex-col gap-1">
      <span className="flex min-w-0 flex-wrap items-center gap-2">
        <span id={nameId} className="font-medium break-words">
          {mount.name}
        </span>
        {mount.read_only ? (
          <Badge>{t`Read-only`}</Badge>
        ) : (
          <Badge tone="warning">{t`Writable`}</Badge>
        )}
      </span>
      <code translate="no" className="font-mono text-xs break-all text-muted-foreground">
        {mount.target_path}
      </code>
      {mount.description !== "" && (
        <span className="text-sm break-words text-muted-foreground">{mount.description}</span>
      )}
    </span>
  );
}

/**
 * TASK-0677: the server last started without this enabled mount. The panel gets
 * only a code from the node. An admin reads what to do about it, everybody else
 * whom to ask.
 */
function SkippedMountNote({
  mount,
  id,
  admin,
}: {
  mount: ServerMount;
  id: string;
  admin: boolean;
}) {
  const { t } = useLingui();
  const reason = mount.skipped_reason;
  if (reason === undefined) return null;
  const text = {
    mount_invalid: t`The host directory or the path in the container breaks a rule of the node, or the directory does not exist there. The daemon log on the node has the details.`,
    mount_not_allowed: t`The path is among the files of the server. The operator of the node does not allow that.`,
    mount_shares_filesystem: t`The mount is writable and on the same filesystem as the server data or backups. Move the host directory to a filesystem of its own, or make the mount read-only.`,
  };
  return (
    <Callout
      id={id}
      variant="warning"
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={t`The server last started without this mount`}
      description={admin ? text[reason] : t`Ask an admin if the server needs it.`}
      data-skipped-mount={reason}
    />
  );
}

/** The admin server page section: the fitting mounts, enabled ones checked. */
export function AdminServerMounts({
  admin,
  deleting,
  onChanged,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const failureFor = useMountFailureText();
  const noteId = useId();
  const server = admin.server;
  const query = useQuery(adminServerMountsQueryOptions(server.id));
  // admin.mounts.manage is node-independent (D42); the server must be readable.
  const canManage = canPerform(user, "admin.mounts.manage") && !deleting;
  const transferring = server.transferring === true;
  const [draft, setDraft] = useState<Set<string> | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const enabled = new Set((query.data?.data ?? []).filter((m) => m.enabled).map((m) => m.mount_id));
  const selected = draft ?? enabled;
  const tooMany = selected.size > MOUNT_LIMITS.serverMounts;
  // Nothing is left to save after a save: its button is disabled again.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const keepFocus = useFocusKeeper(headingRef);

  async function save(event: FormEvent) {
    event.preventDefault();
    if (pending || tooMany) return;
    setPending(true);
    setFailure(undefined);
    setStatus("");
    try {
      const next = await unwrap(
        api.PUT("/api/application/servers/{server_id}/mounts", {
          params: { path: { server_id: server.id } },
          body: { mount_ids: [...selected] },
        }),
      );
      queryClient.setQueryData(mountKeys.adminServer(server.id), next);
      setDraft(undefined);
      setStatus(t`Mounts saved. They apply at the server's next start.`);
      await Promise.all([
        onChanged(),
        queryClient.invalidateQueries({ queryKey: mountKeys.server(server.id) }),
        queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) }),
      ]);
    } catch (error) {
      setFailure(failureFor(error));
    } finally {
      setPending(false);
    }
  }

  return (
    <PreviewSection title={t`Mounts`} headingRef={headingRef}>
      <QueryFrame
        query={query}
        loadingLabel={t`Loading the mounts…`}
        errorTitle={t`The mounts could not be loaded`}
      >
        {(list) =>
          list.data.length === 0 ? (
            <p className="text-sm break-words text-muted-foreground" data-empty="server-mounts">
              <Trans>No mount fits this server's node and egg.</Trans>
            </p>
          ) : (
            <form
              className="flex min-w-0 flex-col gap-3"
              onSubmit={(event) => void save(event)}
              {...keepFocus}
            >
              <fieldset
                className="flex min-w-0 flex-col gap-3"
                disabled={!canManage || transferring}
              >
                <legend className="sr-only">{t`Enabled mounts`}</legend>
                <ul className="flex min-w-0 flex-col gap-3">
                  {list.data.map((mount) => (
                    <li key={mount.mount_id} className="flex min-w-0 flex-col gap-2">
                      <label className="flex min-w-0 items-start gap-2 text-sm">
                        <input
                          type="checkbox"
                          className={`${checkboxClass} mt-0.5`}
                          checked={selected.has(mount.mount_id)}
                          aria-describedby={
                            mount.skipped_reason !== undefined
                              ? `${noteId}-${mount.mount_id}`
                              : undefined
                          }
                          onChange={(event) => {
                            const next = new Set(selected);
                            if (event.currentTarget.checked) next.add(mount.mount_id);
                            else next.delete(mount.mount_id);
                            setDraft(next);
                          }}
                        />
                        <MountLine mount={mount} />
                      </label>
                      <SkippedMountNote mount={mount} id={`${noteId}-${mount.mount_id}`} admin />
                    </li>
                  ))}
                </ul>
              </fieldset>
              {transferring && (
                <p className="text-sm break-words text-muted-foreground">
                  <Trans>
                    The server is being moved to another node; its mounts cannot change now.
                  </Trans>
                </p>
              )}
              {!canManage && !deleting && (
                <p
                  className="text-sm break-words text-muted-foreground"
                  data-reason="mounts-manage"
                >
                  <Trans>Changing a server's mounts needs the permission to manage mounts.</Trans>
                </p>
              )}
              {tooMany && (
                <p className="text-sm break-words text-destructive">
                  <Trans>A server can have at most 32 enabled mounts.</Trans>
                </p>
              )}
              {failure !== undefined && (
                <p role="alert" className="text-sm break-words text-destructive">
                  {failure}
                </p>
              )}
              {canManage && !transferring && (
                <Button
                  type="submit"
                  variant="outline"
                  className="w-fit"
                  aria-busy={pending}
                  aria-disabled={pending}
                  disabled={draft === undefined || tooMany}
                >
                  {pending ? <Trans>Saving…</Trans> : <Trans>Save mounts</Trans>}
                </Button>
              )}
            </form>
          )
        }
      </QueryFrame>
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
    </PreviewSection>
  );
}

/** `/servers/$serverId/mounts` (P-UI-12): switch user-mountable mounts. */
export function ServerMountsSection({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const failureFor = useMountFailureText();
  const statusId = useId();
  const query = useQuery(serverMountsQueryOptions(server.id));
  const canToggle = canPerform(user, "server.mounts.update", server);
  const transferring = server.transferring === true;
  const [pendingId, setPendingId] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<{ id: string; text: string } | undefined>(undefined);
  const [status, setStatus] = useState("");

  async function toggle(mount: ServerMount, enabled: boolean) {
    if (pendingId !== undefined) return;
    setPendingId(mount.mount_id);
    setFailure(undefined);
    setStatus("");
    try {
      const next = await unwrap(
        api.PUT("/api/client/servers/{server_id}/mounts/{mount_id}", {
          params: { path: { server_id: server.id, mount_id: mount.mount_id } },
          body: { enabled },
        }),
      );
      queryClient.setQueryData(mountKeys.server(server.id), (current: typeof query.data) =>
        current === undefined
          ? current
          : {
              ...current,
              data: current.data.map((item) => (item.mount_id === next.mount_id ? next : item)),
            },
      );
      const name = mount.name;
      setStatus(
        enabled
          ? t`${name} is enabled. It is available after the next start.`
          : t`${name} is disabled. It is removed at the next start.`,
      );
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
    } catch (error) {
      setFailure({ id: mount.mount_id, text: failureFor(error) });
    } finally {
      setPendingId(undefined);
    }
  }

  return (
    <section aria-labelledby={`${statusId}-title`} className="flex min-w-0 flex-col gap-4">
      <SectionHead
        id={`${statusId}-title`}
        title={t`Mounts`}
        count={
          query.isSuccess &&
          query.data.data.length > 0 && (
            <p className="text-muted-foreground">
              <Trans>Changes apply when the server starts the next time.</Trans>
            </p>
          )
        }
        aboutLabel={t`About mounts`}
        about={
          <Trans>
            Directories of the node that an admin shares with servers. Each one appears in the
            server at the path below its name.
          </Trans>
        }
      />
      {/* The rows load inside the same panel they will stand in. */}
      <div className="has-[>[aria-busy=true]]:rounded-xl has-[>[aria-busy=true]]:border has-[>[aria-busy=true]]:bg-card has-[>[aria-busy=true]]:px-4 has-[>[aria-busy=true]]:py-3.5">
        <QueryFrame
          query={query}
          loadingLabel={t`Loading the mounts…`}
          errorTitle={t`The mounts could not be loaded`}
        >
          {(list) =>
            list.data.length === 0 ? (
              <EmptyState
                data-empty="mounts"
                icon={<HardDriveIcon />}
                titleAs="h3"
                title={<Trans>No mount is available for this server.</Trans>}
              />
            ) : (
              <ul
                aria-label={t`Mounts`}
                className="flex min-w-0 flex-col divide-y rounded-xl border bg-card"
              >
                {list.data.map((mount) => {
                  const toggleable = mount.user_mountable && canToggle && !transferring;
                  const reasonId = `${statusId}-${mount.mount_id}`;
                  return (
                    <li
                      key={mount.mount_id}
                      className="grid min-w-0 gap-3 px-4 py-3.5 sm:grid-cols-[minmax(0,1fr)_auto] sm:items-start sm:gap-6 sm:px-[1.4375rem]"
                      data-mount={mount.mount_id}
                    >
                      <MountLine mount={mount} nameId={`${reasonId}-name`} />
                      <div className="flex min-w-0 flex-col items-start gap-1 sm:max-w-64 sm:items-end">
                        <label className="flex min-h-6 items-center gap-2 text-sm pointer-coarse:min-h-11">
                          <input
                            type="checkbox"
                            className={checkboxClass}
                            checked={mount.enabled}
                            disabled={!toggleable}
                            aria-disabled={pendingId !== undefined}
                            aria-busy={pendingId === mount.mount_id}
                            aria-labelledby={`${reasonId}-name ${reasonId}-label`}
                            aria-describedby={
                              [
                                !toggleable && reasonId,
                                mount.skipped_reason !== undefined && `${reasonId}-skipped`,
                              ]
                                .filter(Boolean)
                                .join(" ") || undefined
                            }
                            onChange={(event) => void toggle(mount, event.currentTarget.checked)}
                          />
                          {/* Named "<mount> Enabled": the checked state says whether it is. */}
                          <span id={`${reasonId}-label`}>
                            <Trans>Enabled</Trans>
                          </span>
                        </label>
                        {!toggleable && (
                          <p
                            id={reasonId}
                            className="text-xs break-words text-muted-foreground sm:text-end"
                          >
                            {!mount.user_mountable ? (
                              <Trans>Set by an admin</Trans>
                            ) : transferring ? (
                              <Trans>Not while the server is moving</Trans>
                            ) : (
                              <Trans>You may not change mounts</Trans>
                            )}
                          </p>
                        )}
                        {failure?.id === mount.mount_id && (
                          <p role="alert" className="text-sm break-words text-destructive">
                            {failure.text}
                          </p>
                        )}
                      </div>
                      <div className="min-w-0 empty:hidden sm:col-span-2">
                        <SkippedMountNote mount={mount} id={`${reasonId}-skipped`} admin={false} />
                      </div>
                    </li>
                  );
                })}
              </ul>
            )
          }
        </QueryFrame>
      </div>
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
    </section>
  );
}
