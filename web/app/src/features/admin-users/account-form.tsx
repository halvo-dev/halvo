// The account form of a user's page (SPEC-0010 D25, D26; TASK-0594): username,
// email address, names, external ID, the managed mark, the confirmed mark and a
// new password. While another system manages the account, its values are shown
// but locked, with who sets them and how to unlock them: whatever is typed here
// would be overwritten by the next change over there.
import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { SectionCard } from "@/features/account/account-ui";
import { Mono } from "@/features/admin/admin-ui";
import {
  ExternalIdField,
  IDENTITY_FIELDS,
  type IdentityField,
  type IdentityValues,
  isIdentityField,
  ManagedCheckbox,
  NameFields,
  useIdentityProblem,
  useTakenExternalId,
} from "@/features/admin-users/identity-fields";
import { useEdits } from "@/features/admin-users/use-edits";
import type { AdminUser, AdminUserUpdate } from "@/features/admin-users/user-queries";
import { TextField } from "@/features/admin-users/user-ui";
import { NewPasswordFields, useValidateNewPassword } from "@/features/auth/new-password-fields";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { checkboxClass } from "@/features/eggs/form-fields";
import { ApiError, isApiError } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

type Field = "username" | "email" | IdentityField | "password" | "confirm";
type Errors = Partial<Record<Field, string>>;

interface Values extends IdentityValues {
  username: string;
  email: string;
  managed: boolean;
}

/** In the order of the form: the first wrong one takes the focus. */
const TEXT_FIELDS = ["username", "email", ...IDENTITY_FIELDS] as const;

function valuesOf(user: AdminUser): Values {
  return {
    username: user.username,
    email: user.email,
    first_name: user.first_name ?? "",
    last_name: user.last_name ?? "",
    external_id: user.external_id ?? "",
    managed: user.is_managed_externally === true,
  };
}

export function AccountForm({
  target,
  actorRoot,
  onSaved,
  onFailed,
  onDirty,
  patch,
}: {
  target: AdminUser;
  actorRoot: boolean;
  onSaved: (user: AdminUser) => Promise<void>;
  /** Reads the user again: the panel may have stored some of the fields. */
  onFailed: () => Promise<void>;
  onDirty: (dirty: boolean) => void;
  patch: (body: AdminUserUpdate) => Promise<AdminUser>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const validatePassword = useValidateNewPassword();
  const identityProblem = useIdentityProblem();
  const takenExternalId = useTakenExternalId();
  const [verify, setVerify] = useState(false);
  const [setPassword, setSetPassword] = useState(false);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [notice, setNotice] = useState("");
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);

  const before = valuesOf(target);
  const edited = useEdits(before, pending);
  const wasManaged = before.managed;
  const { managed } = edited.values;
  // Also when another system took the account over meanwhile: its values count,
  // not what was typed here before.
  const locked = wasManaged && managed;
  const values = locked ? before : edited.values;
  // The box is offered only for this; a tick must not outlive it unseen.
  const canVerify = actorRoot && !target.email_verified;
  if (verify && !canVerify) setVerify(false);
  const lockedBy = locked ? `${id}-locked` : undefined;
  const dirty =
    TEXT_FIELDS.some((field) => values[field] !== before[field]) ||
    managed !== wasManaged ||
    verify ||
    setPassword;
  useEffect(() => {
    onDirty(dirty && !pending);
  }, [dirty, pending, onDirty]);

  function changeManaged(next: boolean) {
    // Locked and unlocked with the values of the other system.
    if (wasManaged) {
      edited.reset();
      setErrors({});
    }
    edited.change("managed", next);
  }

  function show(found: Errors) {
    setErrors(found);
    const field = TEXT_FIELDS.find((candidate) => found[candidate] !== undefined);
    if (field !== undefined) document.getElementById(`${id}-${field}`)?.focus();
    else if (found.password !== undefined) passwordRef.current?.focus();
    else if (found.confirm !== undefined) confirmRef.current?.focus();
  }

  /** What changed, or the problems of the entries. */
  function read(form: HTMLFormElement): { body: AdminUserUpdate; found: Errors } {
    const body: AdminUserUpdate = {};
    const found: Errors = {};
    // Compared as stored first: spaces somebody else left there are no change.
    const username = values.username.trim();
    const email = values.email.trim();
    if (values.username !== target.username && username !== target.username) {
      if (/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(username)) body.username = username;
      else {
        found.username = t`Use 3 to 32 lowercase letters, digits, dots, dashes or underscores, starting with a letter or digit.`;
      }
    }
    if (values.email !== target.email && email !== target.email) {
      if (/^[^\s@]+@[^\s@]+$/.test(email) && email.length <= 254) body.email = email;
      else found.email = t`Enter a valid email address.`;
    }
    for (const field of IDENTITY_FIELDS) {
      const value = values[field].trim();
      if (values[field] === before[field] || value === before[field]) continue;
      const problem = identityProblem(field, value);
      if (problem !== undefined) found[field] = problem;
      else if (field === "external_id") body.external_id = value === "" ? null : value;
      else body[field] = value;
    }
    if (managed !== wasManaged) body.is_managed_externally = managed;
    if (verify && canVerify) body.email_verified = true;
    if (setPassword) {
      const data = new FormData(form);
      const password = String(data.get("password") ?? "");
      const problems = validatePassword(password, String(data.get("confirm") ?? ""));
      Object.assign(found, problems);
      if (problems.password === undefined && problems.confirm === undefined) {
        body.password = password;
      }
    }
    return { body, found };
  }

  function showFailure(error: unknown, body: AdminUserUpdate) {
    if (error instanceof SudoCancelled) {
      setFormError(t`Not saved: your identity was not confirmed.`);
      return;
    }
    const conflict = isApiError(error, "conflict");
    const mapped: Errors = {};
    const textOf = (field: string | undefined, code: string): [Field, string] | undefined => {
      if (field === "username" || field === "email" || field === "password") {
        return [field, problemMessage(i18n, code)];
      }
      if (!isIdentityField(field)) return undefined;
      if (conflict && field === "external_id") return [field, takenExternalId];
      return [field, identityProblem(field, values[field]) ?? problemMessage(i18n, code)];
    };
    for (const { pointer, code } of error instanceof ApiError ? error.fieldErrors : []) {
      const found = textOf(pointer.split("/")[1], code);
      if (found !== undefined && mapped[found[0]] === undefined) mapped[found[0]] = found[1];
    }
    if (conflict && Object.keys(mapped).length === 0) {
      if (body.username !== undefined || body.email !== undefined) {
        mapped[body.username !== undefined ? "username" : "email"] =
          t`This username or email address is already used by another account.`;
      } else if (body.external_id !== undefined) mapped.external_id = takenExternalId;
    }
    show(mapped);
    setFormError(
      conflict
        ? t`The account was not saved.`
        : failureText(i18n, error, t`The account could not be saved. Try again.`),
    );
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const { body, found } = read(event.currentTarget);
    setFormError(undefined);
    setNotice("");
    show(found);
    if (Object.keys(found).length > 0) {
      setFormError(t`Check the marked fields.`);
      return;
    }
    if (Object.keys(body).length === 0) {
      setNotice(t`Nothing to save: nothing was changed.`);
      return;
    }
    const sent = edited.edits;
    setPending(true);
    await attempt(
      async () => {
        // A new password and marking an email verified need sudo mode (D25); the
        // sudo dialog asks after a sudo_required answer and the save runs once more.
        const next = await sudo.run(() => patch(body));
        await onSaved(next);
        // Only what was sent: something may have been typed since.
        edited.settle(sent);
        if (body.email_verified === true) setVerify(false);
        if (body.password !== undefined && passwordRef.current?.value === body.password) {
          setSetPassword(false);
        }
        setNotice(t`The account of ${next.username} was saved.`);
      },
      {
        onError: async (error) => {
          // Read first: the form takes no save until then, and whoever reads
          // the failure may press Enter at once.
          await onFailed();
          showFailure(error, body);
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <SectionCard title={t`Account`}>
      <form
        noValidate
        aria-label={t`Account`}
        className="flex min-w-0 flex-col gap-4"
        onSubmit={(event) => void submit(event)}
      >
        {locked && (
          <p
            id={`${id}-locked`}
            className="rounded-lg border bg-subtle px-4 py-3 text-sm break-words"
            data-managed=""
          >
            {target.external_id != null ? (
              <Trans>
                Another system manages this account under the external ID{" "}
                <Mono className="text-sm break-normal wrap-anywhere">{target.external_id}</Mono>.
              </Trans>
            ) : (
              <Trans>Another system manages this account.</Trans>
            )}{" "}
            <Trans>
              It sets the fields below and can overwrite changes made here, so they are locked. Turn
              off “Managed by another system” to change them here.
            </Trans>
          </p>
        )}
        <TextField
          id={`${id}-username`}
          label={t`Username`}
          value={values.username}
          onChange={(value) => edited.change("username", value)}
          error={errors.username}
          lockedBy={lockedBy}
        />
        <TextField
          id={`${id}-email`}
          type="email"
          label={t`Email address`}
          value={values.email}
          onChange={(value) => edited.change("email", value)}
          error={errors.email}
          lockedBy={lockedBy}
        />
        <NameFields
          id={id}
          values={values}
          errors={errors}
          onChange={edited.change}
          lockedBy={lockedBy}
        />
        <ExternalIdField
          id={id}
          value={values.external_id}
          error={errors.external_id}
          onChange={(value) => edited.change("external_id", value)}
          lockedBy={lockedBy}
        />
        <ManagedCheckbox id={id} checked={managed} onChange={changeManaged} />
        {canVerify && (
          <label className="flex min-h-6 w-fit max-w-full cursor-pointer items-start gap-2 text-sm break-words">
            <input
              type="checkbox"
              className={`${checkboxClass} mt-0.5`}
              checked={verify}
              onChange={(event) => setVerify(event.currentTarget.checked)}
            />
            <span className="min-w-0">
              <Trans>Mark the email address as confirmed (root admins only)</Trans>
            </span>
          </label>
        )}
        <label className="flex min-h-6 w-fit max-w-full cursor-pointer items-start gap-2 text-sm break-words">
          <input
            type="checkbox"
            className={`${checkboxClass} mt-0.5`}
            checked={setPassword}
            onChange={(event) => setSetPassword(event.currentTarget.checked)}
          />
          <span className="min-w-0">
            <Trans>Set a new password (signs the user out everywhere)</Trans>
          </span>
        </label>
        {setPassword && (
          <NewPasswordFields
            errors={{
              ...(errors.password !== undefined ? { password: errors.password } : {}),
              ...(errors.confirm !== undefined ? { confirm: errors.confirm } : {}),
            }}
            passwordRef={passwordRef}
            confirmRef={confirmRef}
          />
        )}
        {formError !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <Button
          type="submit"
          variant="outline"
          className="self-start"
          aria-busy={pending}
          aria-disabled={pending || undefined}
        >
          {pending ? t`Saving…` : t`Save account`}
        </Button>
        <p role="status" className="text-sm break-words empty:sr-only">
          {notice}
        </p>
      </form>
    </SectionCard>
  );
}
