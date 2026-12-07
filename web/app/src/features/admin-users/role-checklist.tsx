// The roles of a user as checkboxes (SPEC-0010 D1, D5, D8): at most 20 per
// user; assigning or removing a role needs every permission of that role
// (403 role_permission_not_held, the panel decides).
import { Trans, useLingui } from "@lingui/react/macro";
import { Badge } from "@/features/account/account-ui";
import { isForbidden, useNumber } from "@/features/admin/admin-ui";
import { ROLE_LIMITS, type Role } from "@/features/admin-roles/role-model";
import { checkboxClass } from "@/features/eggs/form-fields";
import { failureText } from "@/lib/form-errors";

interface RolesQuery {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  data: Role[] | undefined;
}

export function RoleChecklist({
  id,
  roles,
  selected,
  onChange,
  error,
  errorId,
  readOnly = false,
}: {
  id: string;
  roles: RolesQuery;
  selected: ReadonlySet<string>;
  onChange: (next: ReadonlySet<string>) => void;
  error: string | undefined;
  errorId: string;
  readOnly?: boolean;
}) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  if (roles.isPending) {
    return (
      <p role="status" className="text-sm text-muted-foreground">
        {t`Loading roles…`}
      </p>
    );
  }
  if (roles.isError || roles.data === undefined) {
    return (
      <p className="text-sm break-words text-muted-foreground">
        {isForbidden(roles.error)
          ? t`You cannot see the roles, so you cannot assign any.`
          : failureText(i18n, roles.error, t`The roles could not be loaded.`)}
      </p>
    );
  }
  if (roles.data.length === 0) {
    return (
      <p className="text-sm text-muted-foreground" data-empty="roles">
        <Trans>No role exists yet. Create roles under Roles first.</Trans>
      </p>
    );
  }
  return (
    <fieldset
      id={id}
      tabIndex={-1}
      className="flex min-w-0 flex-col gap-2 outline-none"
      aria-describedby={error !== undefined ? errorId : undefined}
    >
      <legend className="sr-only">{t`Roles`}</legend>
      <p className="text-sm text-muted-foreground" aria-live="polite">
        {t`${n(selected.size)} of at most ${n(ROLE_LIMITS.rolesPerUser)} roles chosen.`}
      </p>
      {roles.data.map((role) => (
        <label
          key={role.id}
          className="flex min-h-6 w-fit max-w-full cursor-pointer items-start gap-2 text-sm break-words"
        >
          <input
            type="checkbox"
            className={`${checkboxClass} mt-0.5`}
            checked={selected.has(role.id)}
            aria-disabled={readOnly || undefined}
            onChange={(event) => {
              if (readOnly) return;
              const next = new Set(selected);
              if (event.currentTarget.checked) next.add(role.id);
              else next.delete(role.id);
              onChange(next);
            }}
          />
          <span className="flex min-w-0 flex-wrap items-center gap-2">
            <span className="min-w-0 break-words">{role.name}</span>
            {role.nodes.all ? (
              <Badge>{t`All nodes`}</Badge>
            ) : (
              <Badge tone="warning">
                {role.nodes.node_ids.length === 1
                  ? t`1 node`
                  : t`${n(role.nodes.node_ids.length)} nodes`}
              </Badge>
            )}
          </span>
        </label>
      ))}
    </fieldset>
  );
}
