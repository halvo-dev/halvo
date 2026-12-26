// Admin mount pages (SPEC-0011 AC-07, D15, D47(4); P-INFRA-07): `/admin/mounts`
// (list), `/admin/mounts/new` and `/admin/mounts/$mountId` (edit, delete).
// Reading needs admin.mounts.read, changes admin.mounts.manage; the panel
// decides every request (S-01). A deletion while a server with the mount
// transfers is refused (409 server_transferring) and explained.
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { FolderInputIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadMoreButton } from "@/components/ui/load-more";
import { Badge, SectionCard } from "@/features/account/account-ui";
import {
  AdminQueryFrame,
  BackLink,
  framedItemClass,
  framedListClass,
  ListSkeleton,
  NoAccess,
  rowLinkClass,
  useNumber,
} from "@/features/admin/admin-ui";
import { MountEditor } from "@/features/mounts/mount-editor";
import { type Mount, mountCreate, mountDraft, mountUpdate } from "@/features/mounts/mount-model";
import {
  mountKeys,
  mountListQueryOptions,
  mountQueryOptions,
} from "@/features/mounts/mount-queries";
import { ApiError, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function MountBadges({ mount }: { mount: Pick<Mount, "read_only" | "user_mountable"> }) {
  const { t } = useLingui();
  return (
    <>
      {mount.read_only ? <Badge>{t`Read-only`}</Badge> : <Badge>{t`Writable`}</Badge>}
      {mount.user_mountable && <Badge>{t`Users may switch it on`}</Badge>}
    </>
  );
}

function ScopeText({ mount }: { mount: Mount }) {
  const { t } = useLingui();
  const n = useNumber();
  const nodes =
    mount.node_ids.length === 0
      ? t`every node`
      : mount.node_ids.length === 1
        ? t`1 node`
        : t`${n(mount.node_ids.length)} nodes`;
  const eggs =
    mount.egg_ids.length === 0
      ? t`every egg`
      : mount.egg_ids.length === 1
        ? t`1 egg`
        : t`${n(mount.egg_ids.length)} eggs`;
  return <>{t`Allowed on ${nodes}, for ${eggs}`}</>;
}

export function MountsPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.mounts.read");
  const mounts = useInfiniteQuery({ ...mountListQueryOptions, enabled: allowed });
  const list = mounts.data?.pages.flatMap((page) => page.data);
  return (
    <>
      <PageHeader
        title={t`Mounts`}
        description={
          <Trans>
            Host directories that servers see below /mnt/, for example shared maps or plugins.
          </Trans>
        }
        action={
          mounts.isSuccess && canPerform(user, "admin.mounts.manage") ? (
            <Link to="/admin/mounts/new" className={buttonVariants({})}>
              <PlusIcon aria-hidden="true" />
              <Trans>New mount</Trans>
            </Link>
          ) : undefined
        }
      />
      {!allowed ? (
        <NoAccess>
          <Trans>You do not have permission to see mounts.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-4">
          <div className="flex min-w-0 flex-col gap-3">
            <AdminQueryFrame
              query={{ ...mounts, data: list }}
              skeleton={<ListSkeleton />}
              loadingLabel={t`Loading mounts…`}
              errorTitle={t`The mounts could not be loaded`}
              noAccess={<Trans>You do not have permission to see mounts.</Trans>}
            >
              {(rows) =>
                rows.length === 0 ? (
                  <EmptyState
                    data-empty="mounts"
                    icon={<FolderInputIcon />}
                    title={<Trans>No mounts yet</Trans>}
                    description={
                      <Trans>
                        No mount exists yet. A node only mounts directories below the mount roots
                        configured on it; the installer offers /srv/halvo/mounts.
                      </Trans>
                    }
                  />
                ) : (
                  <ul aria-label={t`Mounts`} className={framedListClass}>
                    {rows.map((mount) => (
                      <li key={mount.id} className={framedItemClass} data-mount={mount.id}>
                        <p className="flex min-w-0 flex-wrap items-center gap-2 font-medium">
                          <Link
                            to="/admin/mounts/$mountId"
                            params={{ mountId: mount.id }}
                            className={rowLinkClass}
                          >
                            {mount.name}
                          </Link>
                          <MountBadges mount={mount} />
                        </p>
                        <p className="min-w-0 text-sm wrap-anywhere text-muted-foreground">
                          <code translate="no" className="font-mono text-xs">
                            {mount.source_path}
                          </code>{" "}
                          {/* The arrow stays with the path it points to. */}
                          <span className="inline-block max-w-full">
                            {"→ "}
                            <code translate="no" className="font-mono text-xs">
                              {mount.target_path}
                            </code>
                          </span>
                        </p>
                        <p className="text-sm break-words text-muted-foreground">
                          <ScopeText mount={mount} />
                        </p>
                      </li>
                    ))}
                  </ul>
                )
              }
            </AdminQueryFrame>
            {mounts.hasNextPage && (
              <LoadMoreButton pending={mounts.isFetchingNextPage} onLoad={mounts.fetchNextPage}>
                <Trans>Load more</Trans>
              </LoadMoreButton>
            )}
          </div>
        </div>
      )}
    </>
  );
}

export function NewMountPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  return (
    <>
      <BackLink to="/admin/mounts">
        <Trans>All mounts</Trans>
      </BackLink>
      <PageHeader title={t`New mount`} />
      <div className="min-w-0">
        {!canPerform(user, "admin.mounts.manage") ? (
          <NoAccess>
            <Trans>You do not have permission to manage mounts.</Trans>
          </NoAccess>
        ) : (
          <MountEditor
            initial={mountDraft()}
            submitLabel={t`Create mount`}
            pendingLabel={t`Creating…`}
            onCancel={() => void navigate({ to: "/admin/mounts" })}
            onSubmit={async (draft) => {
              const created = await unwrap(
                api.POST("/api/application/mounts", { body: mountCreate(draft) }),
              );
              queryClient.setQueryData(mountKeys.detail(created.id), created);
              await queryClient.invalidateQueries({ queryKey: mountKeys.list() });
              await navigate({
                to: "/admin/mounts/$mountId",
                params: { mountId: created.id },
                ignoreBlocker: true,
              });
            }}
          />
        )}
      </div>
    </>
  );
}

export function MountPage({ mountId }: { mountId: string }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const mount = useQuery(mountQueryOptions(mountId));
  const [removing, setRemoving] = useState(false);
  const [status, setStatus] = useState("");
  const canManage = canPerform(user, "admin.mounts.manage");
  const title = mount.data?.name ?? t`Mount`;
  return (
    <>
      <BackLink to="/admin/mounts">
        <Trans>All mounts</Trans>
      </BackLink>
      <PageHeader
        title={title}
        action={
          mount.isSuccess && canManage ? (
            <Button variant="destructive" onClick={() => setRemoving(true)}>
              <Trash2Icon aria-hidden="true" />
              <Trans>Delete mount</Trans>
            </Button>
          ) : undefined
        }
      />
      <p role="status" className="mb-4 text-sm break-words empty:sr-only">
        {status}
      </p>
      <div className="min-w-0">
        <AdminQueryFrame
          query={mount}
          loadingLabel={t`Loading the mount…`}
          errorTitle={t`The mount could not be loaded`}
          noAccess={<Trans>You do not have permission to see mounts.</Trans>}
          notFound={
            <Trans>
              This mount does not exist (any more).{" "}
              <Link to="/admin/mounts" className="underline underline-offset-3">
                Back to all mounts
              </Link>
            </Trans>
          }
        >
          {(current) =>
            canManage ? (
              <MountEditor
                key={current.id}
                initial={mountDraft(current)}
                saved={current}
                submitLabel={t`Save mount`}
                pendingLabel={t`Saving…`}
                onCancel={() => void navigate({ to: "/admin/mounts" })}
                onSubmit={async (draft) => {
                  const update = mountUpdate(current, draft);
                  if (update === undefined) {
                    setStatus(t`Nothing to save: nothing was changed.`);
                    return;
                  }
                  const saved = await unwrap(
                    api.PATCH("/api/application/mounts/{mount_id}", {
                      params: { path: { mount_id: current.id } },
                      body: update,
                    }),
                  );
                  queryClient.setQueryData(mountKeys.detail(saved.id), saved);
                  await queryClient.invalidateQueries({ queryKey: mountKeys.all });
                  setStatus(t`The mount was saved. Servers apply it at their next start.`);
                }}
              />
            ) : (
              <SectionCard title={t`Mount`}>
                <p className="flex flex-wrap gap-2">
                  <MountBadges mount={current} />
                </p>
                <p className="text-sm break-all">
                  <code className="font-mono text-xs">{current.source_path}</code>
                  {" → "}
                  <code className="font-mono text-xs">{current.target_path}</code>
                </p>
                <p className="text-sm break-words text-muted-foreground">
                  <ScopeText mount={current} />
                </p>
              </SectionCard>
            )
          }
        </AdminQueryFrame>
      </div>
      <DeleteMountDialog
        open={removing}
        onOpenChange={setRemoving}
        name={title}
        onConfirm={async () => {
          await unwrap(
            api.DELETE("/api/application/mounts/{mount_id}", {
              params: { path: { mount_id: mountId } },
            }),
          );
          queryClient.removeQueries({ queryKey: mountKeys.detail(mountId) });
          await queryClient.invalidateQueries({ queryKey: mountKeys.all });
          await navigate({ to: "/admin/mounts", ignoreBlocker: true });
        }}
      />
    </>
  );
}

/**
 * The delete confirmation; its failure stays in the dialog. While a server with
 * the mount transfers, the panel refuses (409 server_transferring, D47(4)).
 */
function DeleteMountDialog({
  open,
  onOpenChange,
  name,
  onConfirm,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  name: string;
  onConfirm: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={t`Delete the mount ${name}?`}
      description={
        <Trans>
          The mount is removed from every server. Running servers keep it until their next start.
          The host directory and its files stay on the nodes.
        </Trans>
      }
      confirmLabel={t`Delete mount`}
      pendingLabel={t`Deleting…`}
      destructive
      onConfirm={async () => {
        try {
          await onConfirm();
          return undefined;
        } catch (error) {
          return error instanceof ApiError && error.code === "server_transferring"
            ? t`A server that uses this mount is being moved to another node. Delete the mount when the transfer has finished.`
            : failureText(i18n, error, t`The mount could not be deleted. Try again.`);
        }
      }}
    />
  );
}
