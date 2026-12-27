// TASK-0594: names, external ID and the managed mark of a user, the same on the
// user page and for a new user. The checks follow AdminUserCreate and
// AdminUserUpdate; the panel checks every value again.
import { Trans, useLingui } from "@lingui/react/macro";
import { TextField } from "@/features/admin-users/user-ui";
import { checkboxClass } from "@/features/eggs/form-fields";

export const NAME_MAX = 64;
const EXTERNAL_ID = /^[.]*[A-Za-z0-9_:-][A-Za-z0-9._:-]*$/;
// Control characters, line separators and characters that turn the writing direction.
const NOT_IN_A_NAME = /[\p{Cc}\p{Bidi_Control}\p{Zl}\p{Zp}]/u;

export type IdentityField = "first_name" | "last_name" | "external_id";
export const IDENTITY_FIELDS: readonly IdentityField[] = ["first_name", "last_name", "external_id"];

export interface IdentityValues {
  first_name: string;
  last_name: string;
  external_id: string;
}

export function isIdentityField(name: string | undefined): name is IdentityField {
  return (IDENTITY_FIELDS as readonly (string | undefined)[]).includes(name);
}

/** What is wrong with a value, or undefined. An empty value is always right: it means "none". */
export function useIdentityProblem() {
  const { t } = useLingui();
  return (field: IdentityField, value: string): string | undefined => {
    const text = value.trim();
    if (text === "") return undefined;
    if (field === "external_id") {
      return text.length <= NAME_MAX && EXTERNAL_ID.test(text)
        ? undefined
        : t`Use at most ${NAME_MAX} letters, digits, dots, dashes, colons or underscores, and not only dots.`;
    }
    return [...text].length <= NAME_MAX && !NOT_IN_A_NAME.test(text)
      ? undefined
      : t`Use at most ${NAME_MAX} characters and no control characters.`;
  };
}

/** The text for a value the panel refused with a conflict. */
export function useTakenExternalId(): string {
  const { t } = useLingui();
  return t`This external ID is already used by another user.`;
}

export function NameFields({
  id,
  values,
  errors,
  onChange,
  lockedBy,
}: {
  id: string;
  values: IdentityValues;
  errors: Partial<Record<IdentityField, string>>;
  onChange: (field: IdentityField, value: string) => void;
  lockedBy?: string | undefined;
}) {
  const { t } = useLingui();
  return (
    <div className="grid min-w-0 gap-4 sm:grid-cols-2">
      <TextField
        id={`${id}-first_name`}
        label={t`First name`}
        value={values.first_name}
        onChange={(value) => onChange("first_name", value)}
        error={errors.first_name}
        lockedBy={lockedBy}
      />
      <TextField
        id={`${id}-last_name`}
        label={t`Last name`}
        value={values.last_name}
        onChange={(value) => onChange("last_name", value)}
        error={errors.last_name}
        lockedBy={lockedBy}
      />
    </div>
  );
}

export function ExternalIdField({
  id,
  value,
  error,
  onChange,
  lockedBy,
}: {
  id: string;
  value: string;
  error: string | undefined;
  onChange: (value: string) => void;
  lockedBy?: string | undefined;
}) {
  const { t } = useLingui();
  return (
    <TextField
      id={`${id}-external_id`}
      label={t`External ID`}
      hint={
        <Trans>
          The number of this user in another system, for example in billing. Unique across users;
          leave it empty for none.
        </Trans>
      }
      value={value}
      onChange={onChange}
      error={error}
      mono
      lockedBy={lockedBy}
    />
  );
}

export function ManagedCheckbox({
  id,
  checked,
  onChange,
}: {
  id: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <label className="flex min-h-6 w-fit max-w-full cursor-pointer items-start gap-2 text-sm break-words">
        <input
          type="checkbox"
          name="is_managed_externally"
          className={`${checkboxClass} mt-0.5`}
          checked={checked}
          onChange={(event) => onChange(event.currentTarget.checked)}
          aria-describedby={`${id}-managed-hint`}
        />
        <span className="min-w-0">
          <Trans>Managed by another system</Trans>
        </span>
      </label>
      <p id={`${id}-managed-hint`} className="pl-6 text-sm break-words text-muted-foreground">
        <Trans>
          The user can then no longer change username, email address and names in their own account.
        </Trans>
      </p>
    </div>
  );
}
