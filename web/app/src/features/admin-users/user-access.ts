// TASK-0594: what the viewer is offered on the page of another user. Every
// action has its own permission, so a role may hold only one of them (SPEC-0010
// D53). Hidden only: the panel decides every request, also about dominance.
import type { Permission } from "@halvo/permissions";
import { userActionsBackend } from "@/features/admin-users/user-actions-backend";
import type { AdminUser } from "@/features/admin-users/user-queries";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export interface UserAccess {
  manage: boolean;
  setup: boolean;
  preferences: boolean;
  passwordReset: boolean;
  readApiKeys: boolean;
  deleteApiKeys: boolean;
  readSshKeys: boolean;
  deleteSshKeys: boolean;
  suspendServers: boolean;
}

export function useUserAccess(target: AdminUser): UserAccess {
  const current = useCurrentUser();
  // The own account has its own pages; a root admin needs a root admin (D25).
  const open = current?.id !== target.id && (!target.root_admin || current?.root_admin === true);
  const may = (permission: Permission) => open && canPerform(current, permission);
  const served = (permission: Permission) => userActionsBackend.ready && may(permission);
  return {
    manage: may("admin.users.manage"),
    setup: may("admin.users.setup"),
    preferences: served("admin.users.preferences"),
    passwordReset: served("admin.users.password_reset"),
    readApiKeys: served("admin.users.api_keys_read"),
    deleteApiKeys: served("admin.users.api_keys_delete") && may("admin.users.api_keys_read"),
    readSshKeys: served("admin.users.ssh_keys_read"),
    deleteSshKeys: served("admin.users.ssh_keys_delete") && may("admin.users.ssh_keys_read"),
    suspendServers: served("admin.users.servers_suspension") && may("admin.servers.suspend"),
  };
}
