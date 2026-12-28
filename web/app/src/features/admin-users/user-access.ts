// TASK-0594: what the viewer is offered on the page of another user. Every
// action has its own permission, so a role may hold only one of them (SPEC-0010
// D53). Hidden only: the panel decides every request, also about dominance.
import type { Permission } from "@halvo/permissions";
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
  unlinkIdentity: boolean;
  suspendServers: boolean;
}

export function useUserAccess(target: AdminUser): UserAccess {
  const current = useCurrentUser();
  // The own account has its own pages; a root admin needs a root admin (D25).
  const open = current?.id !== target.id && (!target.root_admin || current?.root_admin === true);
  const may = (permission: Permission) => open && canPerform(current, permission);
  return {
    manage: may("admin.users.manage"),
    setup: may("admin.users.setup"),
    preferences: may("admin.users.preferences"),
    passwordReset: may("admin.users.password_reset"),
    readApiKeys: may("admin.users.api_keys_read"),
    deleteApiKeys: may("admin.users.api_keys_delete") && may("admin.users.api_keys_read"),
    readSshKeys: may("admin.users.ssh_keys_read"),
    deleteSshKeys: may("admin.users.ssh_keys_delete") && may("admin.users.ssh_keys_read"),
    unlinkIdentity: may("admin.users.identity_unlink"),
    suspendServers: may("admin.users.servers_suspension") && may("admin.servers.suspend"),
  };
}
