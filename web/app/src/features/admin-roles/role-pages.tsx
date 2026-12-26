// Admin roles (SPEC-0010 AC-06, D1, D5, D6, D52; P-PERM-02): `/admin/roles`
// (list), `/admin/roles/new` and `/admin/roles/$roleId` (edit, delete).
// Reading needs `admin.roles.read`, changes `admin.roles.manage`; the panel
// decides every request (S-01), this page shows its answers.
import { type Permission, permissions } from "@halvo/permissions";
import { plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { PlusIcon, ShieldIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Badge, SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import {
  AdminQueryFrame,
  BackLink,
  NoAccess,
  RowMeta,
  rowLinkClass,
  TableSkeleton,
  useNumber,
} from "@/features/admin/admin-ui";
import { RoleEditor } from "@/features/admin-roles/role-editor";
import {
  draftPermissions,
  draftScope,
  type Role,
  roleDraft,
  roleUpdate,
} from "@/features/admin-roles/role-model";
import {
  roleKeys,
  roleListQueryOptions,
  roleQueryOptions,
} from "@/features/admin-roles/role-queries";
import { permissionDescription } from "@/features/subusers/permission-matrix";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useAdminPermission, useCurrentUser } from "@/lib/session";

function ScopeBadge({ role }: { role: Role }) {
  const { t } = useLingui();
  const n = useNumber();
  if (role.nodes.all) return <Badge>{t`All nodes`}</Badge>;
  const count = role.nodes.node_ids.length;
  return <Badge>{count === 1 ? t`1 node` : t`${n(count)} nodes`}</Badge>;
}

export function RolesPage() {
  const { t } = useLingui();
  const n = useNumber();
  const roles = useQuery(roleListQueryOptions);
  // SPEC-0010 D53: changes need admin.roles.manage (hidden only, S-01).
  const canManage = canPerform(useCurrentUser(), "admin.roles.manage");
  return (
    <>
      <PageHeader
        title={t`Roles`}
        description={
          <Trans>
            A role is a set of admin permissions, optionally limited to some nodes. Root admins need
            no role.
          </Trans>
        }
        action={
          roles.isSuccess &&
          canManage && (
            <Link to="/admin/roles/new" className={buttonVariants({})}>
              <PlusIcon aria-hidden="true" />
              <Trans>New role</Trans>
            </Link>
          )
        }
      />
      <AdminQueryFrame
        query={roles}
        loadingLabel={t`Loading roles…`}
        errorTitle={t`The roles could not be loaded`}
        noAccess={<Trans>You do not have permission to see the roles.</Trans>}
        skeleton={<TableSkeleton columns={4} />}
      >
        {(list) =>
          list.length === 0 ? (
            <EmptyState
              data-empty="roles"
              icon={<ShieldIcon />}
              title={<Trans>No role yet</Trans>}
              description={
                <Trans>
                  No role exists yet. Create one to give admins only the permissions they need
                  instead of making them root admins.
                </Trans>
              }
            />
          ) : (
            <TableFrame
              aria-label={t`Roles`}
              className="[&_tbody_:is(a,button,input,select)]:scroll-mt-12"
            >
              <Table aria-label={t`Roles`}>
                <TableHeader sticky>
                  <TableRow className="hover:bg-transparent">
                    <TableHead>{t`Role`}</TableHead>
                    <TableHead className="hidden sm:table-cell">{t`Scope`}</TableHead>
                    <TableHead numeric className="hidden sm:table-cell">
                      {t`Permissions`}
                    </TableHead>
                    <TableHead numeric>{t`Users`}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list.map((role) => (
                    <TableRow key={role.id} data-role-id={role.id}>
                      <TableCell className="min-w-0 py-3">
                        <Link
                          to="/admin/roles/$roleId"
                          params={{ roleId: role.id }}
                          className={rowLinkClass}
                        >
                          {role.name}
                        </Link>
                        {role.description !== "" && <RowMeta>{role.description}</RowMeta>}
                        <div className="mt-1.5 sm:hidden">
                          <ScopeBadge role={role} />
                        </div>
                      </TableCell>
                      <TableCell className="hidden py-3 sm:table-cell">
                        <ScopeBadge role={role} />
                      </TableCell>
                      <TableCell numeric className="hidden py-3 sm:table-cell">
                        {n(role.permissions.length)}
                      </TableCell>
                      <TableCell numeric className="py-3">
                        {n(role.user_count)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </TableFrame>
          )
        }
      </AdminQueryFrame>
    </>
  );
}

function NewRoleForm() {
  const { t } = useLingui();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  return (
    <>
      <BackLink to="/admin/roles">
        <Trans>All roles</Trans>
      </BackLink>
      <PageHeader title={t`New role`} />
      <div className="min-w-0">
        <RoleEditor
          initial={roleDraft()}
          submitLabel={t`Create role`}
          pendingLabel={t`Creating…`}
          onCancel={() => void navigate({ to: "/admin/roles" })}
          onSubmit={async (draft) => {
            const created = await unwrap(
              api.POST("/api/application/roles", {
                body: {
                  name: draft.name.trim(),
                  ...(draft.description !== "" ? { description: draft.description } : {}),
                  permissions: draftPermissions(draft),
                  nodes: draftScope(draft),
                },
              }),
            );
            queryClient.setQueryData(roleKeys.detail(created.id), created);
            await queryClient.invalidateQueries({ queryKey: roleKeys.list() });
            await navigate({
              to: "/admin/roles/$roleId",
              params: { roleId: created.id },
              ignoreBlocker: true,
            });
          }}
        />
      </div>
    </>
  );
}

export function RolePage({ roleId }: { roleId: string }) {
  const { t } = useLingui();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const role = useQuery(roleQueryOptions(roleId));
  const [removing, setRemoving] = useState(false);
  const [status, setStatus] = useState("");
  const title = role.data?.name ?? t`Role`;
  const canManage = canPerform(useCurrentUser(), "admin.roles.manage");
  const inUse = role.data !== undefined && role.data.user_count > 0;

  return (
    <>
      <BackLink to="/admin/roles">
        <Trans>All roles</Trans>
      </BackLink>
      <PageHeader
        title={title}
        action={
          role.isSuccess &&
          canManage && (
            <Button variant="destructive" onClick={() => setRemoving(true)}>
              <Trash2Icon aria-hidden="true" />
              <Trans>Delete role</Trans>
            </Button>
          )
        }
      />
      <p role="status" className="mb-4 text-sm break-words empty:sr-only">
        {status}
      </p>
      <div className="min-w-0">
        <AdminQueryFrame
          query={role}
          loadingLabel={t`Loading the role…`}
          errorTitle={t`The role could not be loaded`}
          noAccess={<Trans>You do not have permission to see this role.</Trans>}
          notFound={
            <Trans>
              This role does not exist (any more).{" "}
              <Link to="/admin/roles" className="underline underline-offset-3">
                Back to all roles
              </Link>
            </Trans>
          }
        >
          {(current) =>
            !canManage ? (
              <RoleSummary role={current} />
            ) : (
              <RoleEditor
                // The draft survives a save (focus stays); the diff is taken against the saved role.
                key={current.id}
                initial={roleDraft(current)}
                holders={current.user_count}
                submitLabel={t`Save role`}
                pendingLabel={t`Saving…`}
                onCancel={() => void navigate({ to: "/admin/roles" })}
                onSubmit={async (draft) => {
                  const body = roleUpdate(current, draft);
                  if (Object.keys(body).length === 0) {
                    setStatus(t`Nothing to save: nothing was changed.`);
                    return;
                  }
                  const saved = await unwrap(
                    api.PATCH("/api/application/roles/{role_id}", {
                      params: { path: { role_id: current.id } },
                      body,
                    }),
                  );
                  queryClient.setQueryData(roleKeys.detail(saved.id), saved);
                  await queryClient.invalidateQueries({ queryKey: roleKeys.list() });
                  setStatus(t`The role “${saved.name}” was saved.`);
                }}
              />
            )
          }
        </AdminQueryFrame>
      </div>
      <SudoConfirmDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t`Delete the role “${role.data?.name ?? ""}”?`}
        description={
          role.data !== undefined && inUse ? (
            t`${plural(role.data.user_count, {
              one: "# user still has the role. Remove it from this user first; a role in use cannot be deleted.",
              other:
                "# users still have the role. Remove it from every user first; a role in use cannot be deleted.",
            })}`
          ) : (
            <Trans>The role is deleted. This cannot be undone.</Trans>
          )
        }
        confirmDisabled={inUse}
        confirmLabel={t`Delete role`}
        pendingLabel={t`Deleting…`}
        onConfirm={async () => {
          await unwrap(
            api.DELETE("/api/application/roles/{role_id}", {
              params: { path: { role_id: roleId } },
            }),
          );
          queryClient.removeQueries({ queryKey: roleKeys.detail(roleId) });
          await queryClient.invalidateQueries({ queryKey: roleKeys.list() });
          await navigate({ to: "/admin/roles", ignoreBlocker: true });
        }}
      />
    </>
  );
}

/** A role for a caller who may read but not change roles (SPEC-0010 D53). */
function RoleSummary({ role }: { role: Role }) {
  const { t, i18n } = useLingui();
  return (
    <SectionCard
      title={t`Permissions`}
      description={<Trans>You can view this role but not change it.</Trans>}
    >
      <div className="flex min-w-0 flex-col gap-3">
        <ScopeBadge role={role} />
        <ul className="flex flex-col gap-1 text-sm" data-role="permissions">
          {role.permissions.map((key) => (
            <li key={key} className="break-words">
              {/* A key of a newer panel has no text here: it stays as it is. */}
              {Object.hasOwn(permissions, key)
                ? permissionDescription(key as Permission, i18n.locale)
                : key}
            </li>
          ))}
        </ul>
      </div>
    </SectionCard>
  );
}

/**
 * The creation page only for a holder of admin.roles.manage (SPEC-0010 D53): a direct URL
 * or a grant revoked while the page is open shows no form (the panel still
 * refuses the write, S-01).
 */
export function NewRolePage() {
  const { t } = useLingui();
  const allowed = useAdminPermission("admin.roles.manage");
  if (allowed === "pending") {
    return (
      <>
        <PageHeader title={t`New role`} />
        <p role="status" aria-busy="true" className="text-sm text-muted-foreground">
          {t`Checking your permissions…`}
        </p>
      </>
    );
  }
  if (!allowed) {
    return (
      <>
        <PageHeader title={t`New role`} />
        <NoAccess>
          <Trans>You do not have permission to create roles.</Trans>
        </NoAccess>
      </>
    );
  }
  return <NewRoleForm />;
}
