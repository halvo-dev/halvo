// One user in the admin area (SPEC-0010 AC-06, D6–D9, D25, D26, D40, D52):
// profile (username, email, verified mark, password), roles, the account
// setup mail (SPEC-0008, `admin.users.setup`), suspension, the reset of the
// second factors (sudo), the root flag (offered only to a root admin; human
// root session in sudo mode), the data export (TASK-0490, admin.users.export,
// sudo) and deletion. Every change of another account is
// checked by the panel against the dominance rule (403 target_not_dominated)
// and the one root guard (409 last_root_admin). The own account is changed in
// the account settings (SPEC-0009 personal rules), not here.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Avatar } from "@/components/avatar";
import { Fact, Facts } from "@/components/facts";
import { PageHeader } from "@/components/layout/page-header";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Badge, SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { AdminQueryFrame, BackLink, Notice } from "@/features/admin/admin-ui";
import { roleListQueryOptions } from "@/features/admin-roles/role-queries";
import { useMailSetup } from "@/features/admin-settings/settings-model";
import { ExportUserSection } from "@/features/admin-users/export-user-section";
import { OwnedServersSection, useOwnedServers } from "@/features/admin-users/owned-servers";
import { RoleChecklist } from "@/features/admin-users/role-checklist";
import { UserBadges } from "@/features/admin-users/user-list-pages";
import { UserPictureSection } from "@/features/admin-users/user-picture-section";
import {
  type AdminUser,
  type AdminUserUpdate,
  adminUserQueryOptions,
  userKeys,
} from "@/features/admin-users/user-queries";
import { NewPasswordFields, useValidateNewPassword } from "@/features/auth/new-password-fields";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { checkboxClass } from "@/features/eggs/form-fields";
import { ApiError, api, isApiError, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

type Action = "suspend" | "unsuspend" | "mfa" | "grant-root" | "revoke-root" | "delete";

export function AdminUserPage({ userId }: { userId: string }) {
  const { t } = useLingui();
  const user = useQuery(adminUserQueryOptions(userId));
  return (
    <>
      <BackLink to="/admin/users">
        <Trans>All users</Trans>
      </BackLink>
      <PageHeader
        title={user.data?.username ?? t`User`}
        picture={
          user.data !== undefined ? (
            <Avatar size="lg" name={user.data.username} src={user.data.avatar_url} />
          ) : undefined
        }
        meta={user.data !== undefined && <UserMeta user={user.data} />}
      />
      {/* TASK-0304 (density rule 3): from 1280 px the cards flow into two
          columns (top to bottom, then the second column), so reading and
          focus order stay the order of the cards. */}
      <div className="flex min-w-0 flex-col gap-5 xl:block xl:columns-2 xl:gap-x-5 xl:*:mb-5 xl:*:break-inside-avoid">
        <AdminQueryFrame
          query={user}
          loadingLabel={t`Loading the user…`}
          errorTitle={t`The user could not be loaded`}
          noAccess={<Trans>You do not have permission to see this user.</Trans>}
          notFound={
            <Trans>
              This user does not exist (any more).{" "}
              <Link to="/admin/users" className="underline underline-offset-3">
                Back to all users
              </Link>
            </Trans>
          }
        >
          {(target) => <UserDetail target={target} />}
        </AdminQueryFrame>
      </div>
    </>
  );
}

/** The account's state beside its name: suspended, pending, root, second factor. */
function UserMeta({ user }: { user: AdminUser }) {
  const { t } = useLingui();
  return (
    <span className="flex flex-wrap gap-2">
      <UserBadges user={user} />
      {user.mfa_enabled ? (
        <Badge tone="success">{t`Second factor on`}</Badge>
      ) : (
        <Badge>{t`No second factor`}</Badge>
      )}
    </span>
  );
}

function UserDetail({ target }: { target: AdminUser }) {
  const { t, i18n } = useLingui();
  const current = useCurrentUser();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [action, setAction] = useState<Action | undefined>(undefined);
  // What became of an action in "Access"; every other section says it itself.
  const [status, setStatus] = useState("");
  // One question for the whole page, whichever of its forms was edited.
  const [profileDirty, setProfileDirty] = useState(false);
  const [rolesDirty, setRolesDirty] = useState(false);
  useUnsavedChangesGuard(profileDirty || rolesDirty);
  const self = current?.id === target.id;
  const actorRoot = current?.root_admin === true;
  // SPEC-0010 D53: the actions follow the caller's grants (hidden only; the
  // panel decides every request, including dominance, D25).
  const canManage = canPerform(current, "admin.users.manage");
  const canSetup = canPerform(current, "admin.users.setup");
  const ownedCount = useOwnedServers(target.id).servers?.length;

  function saved(next: AdminUser, message = "") {
    queryClient.setQueryData(userKeys.detail(next.id), next);
    void queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
    void queryClient.invalidateQueries({ queryKey: ["admin", "roles"] });
    setStatus(message);
  }

  async function patch(body: AdminUserUpdate): Promise<AdminUser> {
    return unwrap(
      api.PATCH("/api/application/users/{user_id}", {
        params: { path: { user_id: target.id } },
        body,
      }),
    );
  }

  const dialogs: Record<
    Action,
    { title: string; description: string; confirm: string; run: () => Promise<void> }
  > = {
    suspend: {
      title: t`Suspend ${target.username}?`,
      description: t`The user is signed out everywhere and can no longer sign in or use API keys until you lift the suspension. Their servers keep running.`,
      confirm: t`Suspend user`,
      run: async () => saved(await patch({ suspended: true }), t`${target.username} is suspended.`),
    },
    unsuspend: {
      title: t`Lift the suspension of ${target.username}?`,
      description: t`The user can sign in again.`,
      confirm: t`Lift suspension`,
      run: async () =>
        saved(
          await patch({ suspended: false }),
          t`The suspension of ${target.username} is lifted.`,
        ),
    },
    mfa: {
      title: t`Reset the second factors of ${target.username}?`,
      description: t`Every authenticator app, email code, passkey and recovery code of the user is removed. The user is signed out everywhere and gets a mail. If a second factor is required, they set up a new one at their next sign-in.`,
      confirm: t`Reset second factors`,
      run: async () => {
        await unwrap(
          api.POST("/api/application/users/{user_id}/mfa/reset", {
            params: { path: { user_id: target.id } },
          }),
        );
        saved(
          { ...target, mfa_enabled: false },
          t`The second factors of ${target.username} were removed.`,
        );
      },
    },
    "grant-root": {
      title: t`Make ${target.username} a root admin?`,
      description: t`A root admin holds every admin permission on every node, independent of roles. The user is signed out everywhere and signs in again with the new rights.`,
      confirm: t`Make root admin`,
      run: async () =>
        saved(await setRoot(target.id, true), t`${target.username} is now a root admin.`),
    },
    "revoke-root": {
      title: t`Remove root admin from ${target.username}?`,
      description: t`The user keeps only the permissions of their roles. The user is signed out everywhere. The last active root admin cannot lose the flag.`,
      confirm: t`Remove root admin`,
      run: async () =>
        saved(await setRoot(target.id, false), t`${target.username} is no longer a root admin.`),
    },
    delete: {
      title: t`Delete ${target.username}?`,
      description: t`The account is deleted and signed out everywhere. A user who still owns servers cannot be deleted; transfer or delete their servers first. This cannot be undone.`,
      confirm: t`Delete user`,
      run: async () => {
        await unwrap(
          api.DELETE("/api/application/users/{user_id}", {
            params: { path: { user_id: target.id } },
          }),
        );
        queryClient.removeQueries({ queryKey: userKeys.detail(target.id) });
        await queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
        await navigate({ to: "/admin/users", ignoreBlocker: true });
      },
    },
  };
  const dialog = action === undefined ? undefined : dialogs[action];

  // What the admin came for (account, roles, access) comes first; the servers
  // and the export follow, right above the deletion they decide about.
  const rest = (
    <>
      <OwnedServersSection target={target} />
      <ExportUserSection target={target} />
    </>
  );

  return (
    <>
      <SectionCard title={t`Overview`}>
        <Facts>
          <Fact label={t`Email address`}>
            <span className="break-all">{target.email}</span>{" "}
            {target.email_verified ? (
              <span className="text-muted-foreground">{t`(confirmed)`}</span>
            ) : (
              <span className="text-muted-foreground">{t`(not confirmed)`}</span>
            )}
          </Fact>
          <Fact label={t`Password`}>{target.has_password ? t`Set` : t`Not set`}</Fact>
          <Fact label={t`Roles`}>
            {target.roles.length === 0 ? t`None` : target.roles.map((role) => role.name).join(", ")}
          </Fact>
          {target.suspended && target.suspended_at !== null && (
            <Fact label={t`Suspended since`}>
              {formatDateTime(target.suspended_at, i18n.locale)}
            </Fact>
          )}
          <Fact label={t`Created`}>{formatDateTime(target.created_at, i18n.locale)}</Fact>
        </Facts>
      </SectionCard>
      {self ? (
        <>
          <Notice>
            <Trans>
              This is your own account. Change your email address, password and second factors in{" "}
              <Link to="/account" className="underline underline-offset-3">
                your account settings
              </Link>
              . Nobody can change their own roles, suspension or root flag.
            </Trans>
          </Notice>
          {rest}
        </>
      ) : target.root_admin && !actorRoot ? (
        // D25: a root target needs a human root actor; every change would be refused.
        <>
          <Notice>
            <Trans>This user is a root admin. Only root admins can change root admins.</Trans>
          </Notice>
          {rest}
        </>
      ) : !canManage ? (
        <>
          {target.setup_pending && canSetup && (
            <SetupMailSection target={target} canSetPassword={false} />
          )}
          <Notice>
            <Trans>You can view this user but not change them.</Trans>
          </Notice>
          {rest}
        </>
      ) : (
        <>
          <ProfileForm
            target={target}
            actorRoot={actorRoot}
            onSaved={saved}
            onDirty={setProfileDirty}
            patch={patch}
          />
          <UserPictureSection target={target} />
          <RolesForm target={target} onSaved={saved} onDirty={setRolesDirty} patch={patch} />
          {target.setup_pending && canSetup && <SetupMailSection target={target} canSetPassword />}
          <SectionCard
            title={t`Access`}
            description={
              <Trans>
                You can only change users who hold no right that you lack, on any node or server.
              </Trans>
            }
          >
            <div className="flex flex-col divide-y [&>*]:py-3.5 [&>*:first-child]:pt-0 [&>*:last-child]:pb-0">
              <ActionRow
                text={
                  target.suspended
                    ? t`The user is suspended and cannot sign in.`
                    : t`Suspend the user to stop every sign-in and API key at once.`
                }
              >
                {target.suspended ? (
                  <Button variant="outline" onClick={() => setAction("unsuspend")}>
                    <Trans>Lift suspension</Trans>
                  </Button>
                ) : (
                  <Button variant="destructive" onClick={() => setAction("suspend")}>
                    <Trans>Suspend user</Trans>
                  </Button>
                )}
              </ActionRow>
              <ActionRow
                text={
                  target.mfa_enabled
                    ? t`For a user who lost their second factors. Needs a fresh confirmation of your identity.`
                    : t`The user has no second factor.`
                }
              >
                {target.mfa_enabled && (
                  <Button variant="destructive" onClick={() => setAction("mfa")}>
                    <Trans>Reset second factors</Trans>
                  </Button>
                )}
              </ActionRow>
              <ActionRow
                text={
                  actorRoot
                    ? target.root_admin
                      ? t`The user is a root admin. Only a root admin can change this, after confirming their identity.`
                      : t`Root admins hold every permission. Only a root admin can grant it, after confirming their identity.`
                    : t`Only root admins can make a user root admin.`
                }
              >
                {actorRoot &&
                  (target.root_admin ? (
                    <Button variant="outline" onClick={() => setAction("revoke-root")}>
                      <Trans>Remove root admin</Trans>
                    </Button>
                  ) : (
                    <Button variant="outline" onClick={() => setAction("grant-root")}>
                      <Trans>Make root admin</Trans>
                    </Button>
                  ))}
              </ActionRow>
            </div>
            <p role="status" className="text-sm break-words empty:sr-only">
              {status}
            </p>
          </SectionCard>
          {rest}
          <SectionCard title={t`Delete user`}>
            <ActionRow
              text={
                ownedCount === undefined || ownedCount === 0
                  ? t`Deletes the account. Servers of the user must be gone first.`
                  : ownedCount === 1
                    ? t`The user still owns 1 server. Transfer or delete it first (see Owned servers); until then the panel refuses the deletion.`
                    : t`The user still owns ${ownedCount} servers. Transfer or delete them first (see Owned servers); until then the panel refuses the deletion.`
              }
            >
              <Button variant="destructive" onClick={() => setAction("delete")}>
                <Trans>Delete user</Trans>
              </Button>
            </ActionRow>
          </SectionCard>
        </>
      )}
      <SudoConfirmDialog
        open={dialog !== undefined}
        onOpenChange={(open) => {
          if (!open) setAction(undefined);
        }}
        title={dialog?.title ?? ""}
        description={dialog?.description ?? ""}
        confirmLabel={dialog?.confirm ?? ""}
        pendingLabel={t`Working…`}
        destructive={action === "delete" || action === "suspend" || action === "mfa"}
        onConfirm={async () => {
          await dialog?.run();
        }}
      />
    </>
  );
}

function setRoot(userId: string, rootAdmin: boolean): Promise<AdminUser> {
  return unwrap(
    api.PUT("/api/application/users/{user_id}/root", {
      params: { path: { user_id: userId } },
      body: { root_admin: rootAdmin },
    }),
  );
}

function ActionRow({ text, children }: { text: string; children?: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
      <p className="min-w-0 flex-1 basis-64 text-sm break-words">{text}</p>
      {children}
    </div>
  );
}

type ProfileField = "username" | "email" | "password" | "confirm";

function ProfileForm({
  target,
  actorRoot,
  onSaved,
  onDirty,
  patch,
}: {
  target: AdminUser;
  actorRoot: boolean;
  onSaved: (user: AdminUser) => void;
  onDirty: (dirty: boolean) => void;
  patch: (body: AdminUserUpdate) => Promise<AdminUser>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const validatePassword = useValidateNewPassword();
  const [username, setUsername] = useState(target.username);
  const [email, setEmail] = useState(target.email);
  const [verify, setVerify] = useState(false);
  const [setPassword, setSetPassword] = useState(false);
  const [errors, setErrors] = useState<Partial<Record<ProfileField, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [notice, setNotice] = useState("");
  const dirty = username !== target.username || email !== target.email || verify || setPassword;
  useEffect(() => {
    onDirty(dirty && !pending);
  }, [dirty, pending, onDirty]);
  const formRef = useRef<HTMLFormElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);

  function focusFirst(found: Partial<Record<ProfileField, string>>) {
    if (found.username !== undefined) document.getElementById(`${id}-username`)?.focus();
    else if (found.email !== undefined) document.getElementById(`${id}-email`)?.focus();
    else if (found.password !== undefined) passwordRef.current?.focus();
    else if (found.confirm !== undefined) confirmRef.current?.focus();
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const body: AdminUserUpdate = {};
    const found: Partial<Record<ProfileField, string>> = {};
    const nextName = username.trim();
    const nextEmail = email.trim();
    if (nextName !== target.username) {
      if (!/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(nextName)) {
        found.username = t`Use 3 to 32 lowercase letters, digits, dots, dashes or underscores, starting with a letter or digit.`;
      } else body.username = nextName;
    }
    if (nextEmail !== target.email) {
      if (!/^[^\s@]+@[^\s@]+$/.test(nextEmail) || nextEmail.length > 254) {
        found.email = t`Enter a valid email address.`;
      } else body.email = nextEmail;
    }
    if (verify && actorRoot && !target.email_verified) body.email_verified = true;
    if (setPassword) {
      const password = String(data.get("password") ?? "");
      const problems = validatePassword(password, String(data.get("confirm") ?? ""));
      Object.assign(found, problems);
      if (problems.password === undefined && problems.confirm === undefined) {
        body.password = password;
      }
    }
    setFormError(undefined);
    setNotice("");
    setErrors(found);
    if (Object.keys(found).length > 0) {
      setFormError(t`Check the marked fields.`);
      focusFirst(found);
      return;
    }
    if (Object.keys(body).length === 0) {
      setNotice(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      // Marking an email verified needs a root session in sudo mode (D25); the
      // sudo dialog asks after a sudo_required answer and the save runs once more.
      const next = await sudo.run(() => patch(body));
      setVerify(false);
      setSetPassword(false);
      formRef.current?.reset();
      setUsername(next.username);
      setEmail(next.email);
      onSaved(next);
      setNotice(t`The account of ${next.username} was saved.`);
    } catch (error) {
      if (error instanceof SudoCancelled) {
        setFormError(t`Not saved: your identity was not confirmed.`);
        return;
      }
      const mapped: Partial<Record<ProfileField, string>> = {};
      if (error instanceof ApiError) {
        for (const fieldError of error.fieldErrors) {
          const head = fieldError.pointer.split("/")[1];
          if ((head === "username" || head === "email" || head === "password") && !mapped[head]) {
            mapped[head] = problemMessage(i18n, fieldError.code);
          }
        }
        if (error.code === "conflict") {
          mapped[body.username !== undefined ? "username" : "email"] =
            t`This username or email address is already used by another account.`;
        }
      }
      setErrors(mapped);
      focusFirst(mapped);
      setFormError(
        isApiError(error, "conflict")
          ? t`The account was not saved.`
          : failureText(i18n, error, t`The account could not be saved. Try again.`),
      );
    } finally {
      setPending(false);
    }
  }

  const fieldError = (field: ProfileField) =>
    errors[field] === undefined || field === "password" || field === "confirm" ? null : (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    );

  return (
    <SectionCard title={t`Account`}>
      <form
        ref={formRef}
        noValidate
        aria-label={t`Account`}
        className="flex min-w-0 flex-col gap-4"
        onSubmit={(event) => void submit(event)}
      >
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-username`}>{t`Username`}</Label>
          <Input
            id={`${id}-username`}
            className="h-10"
            autoComplete="off"
            spellCheck={false}
            autoCapitalize="none"
            value={username}
            aria-invalid={errors.username !== undefined}
            aria-describedby={errors.username !== undefined ? `${id}-username-error` : undefined}
            onChange={(event) => setUsername(event.currentTarget.value)}
          />
          {fieldError("username")}
        </div>
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-email`}>{t`Email address`}</Label>
          <Input
            id={`${id}-email`}
            type="email"
            className="h-10"
            autoComplete="off"
            spellCheck={false}
            value={email}
            aria-invalid={errors.email !== undefined}
            aria-describedby={errors.email !== undefined ? `${id}-email-error` : undefined}
            onChange={(event) => setEmail(event.currentTarget.value)}
          />
          {fieldError("email")}
        </div>
        {actorRoot && !target.email_verified && (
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

function RolesForm({
  target,
  onSaved,
  onDirty,
  patch,
}: {
  target: AdminUser;
  onSaved: (user: AdminUser) => void;
  onDirty: (dirty: boolean) => void;
  patch: (body: AdminUserUpdate) => Promise<AdminUser>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const roles = useQuery(roleListQueryOptions);
  const [selected, setSelected] = useState<ReadonlySet<string>>(
    new Set(target.roles.map((role) => role.id)),
  );
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const before = target.roles
    .map((role) => role.id)
    .sort()
    .join();
  const changed = [...selected].sort().join() !== before;
  const [notice, setNotice] = useState("");
  useEffect(() => {
    onDirty(changed && !pending);
  }, [changed, pending, onDirty]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setError(undefined);
    setNotice("");
    if (!changed) {
      setNotice(t`Nothing to save: nothing was changed.`);
      return;
    }
    if (selected.size > 20) {
      setError(t`A user can hold at most 20 roles.`);
      return;
    }
    setPending(true);
    try {
      const next = await patch({ role_ids: [...selected] });
      setSelected(new Set(next.roles.map((role) => role.id)));
      onSaved(next);
      setNotice(t`The roles of ${next.username} were saved.`);
    } catch (failure) {
      setError(failureText(i18n, failure, t`The roles could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <SectionCard
      title={t`Roles`}
      description={
        target.root_admin ? (
          <Trans>Root admins hold every permission; roles change nothing for them.</Trans>
        ) : (
          <Trans>Changing the roles signs the user out everywhere.</Trans>
        )
      }
    >
      <form
        noValidate
        aria-label={t`Roles`}
        className="flex min-w-0 flex-col gap-4"
        onSubmit={(event) => void submit(event)}
      >
        <RoleChecklist
          id={`${id}-roles`}
          roles={roles}
          selected={selected}
          onChange={setSelected}
          error={error}
          errorId={`${id}-roles-error`}
        />
        {error !== undefined && (
          <p id={`${id}-roles-error`} role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
        {roles.isSuccess && roles.data.length > 0 && (
          <Button
            type="submit"
            variant="outline"
            className="self-start"
            aria-busy={pending}
            aria-disabled={pending || undefined}
          >
            {pending ? t`Saving…` : t`Save roles`}
          </Button>
        )}
        <p role="status" className="text-sm break-words empty:sr-only">
          {notice}
        </p>
      </form>
    </SectionCard>
  );
}

/**
 * Resending the SPEC-0008 setup mail of a setup_pending account. Without a
 * mail server no setup mail reaches the user (audit J-15): the section says
 * so and points to setting a password in the account form instead.
 */
function SetupMailSection({
  target,
  canSetPassword,
}: {
  target: AdminUser;
  canSetPassword: boolean;
}) {
  const { t, i18n } = useLingui();
  const mail = useMailSetup();
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [notice, setNotice] = useState("");
  const noMailText = canSetPassword
    ? t`No mail server is set up, so this user gets no setup mail and cannot sign in yet. Set a password for them under Account above and give it to them in a safe way, or set up mail and resend the mail.`
    : t`No mail server is set up, so this user gets no setup mail and cannot sign in yet. Ask an admin who can change users to set a password for them, or set up mail and resend the mail.`;

  async function resend() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    setNotice("");
    try {
      await unwrap(
        api.POST("/api/application/users/{user_id}/account-setup/resend", {
          params: { path: { user_id: target.id } },
        }),
      );
      setNotice(t`A new account setup mail was sent to ${target.email}.`);
    } catch (failure) {
      setError(
        isApiError(failure, "mail_not_configured")
          ? noMailText
          : failureText(i18n, failure, t`The mail could not be sent. Try again.`),
      );
    } finally {
      setPending(false);
    }
  }

  return (
    <SectionCard title={t`Account setup`}>
      {mail === "missing" ? (
        <div className="flex min-w-0 flex-col gap-2" data-mail="missing">
          <p className="text-sm break-words">{noMailText}</p>
          <Link
            to="/admin/settings/mail"
            className="inline-flex min-h-6 items-center self-start text-sm font-medium underline underline-offset-3"
          >
            <Trans>Open the mail settings</Trans>
          </Link>
        </div>
      ) : (
        <ActionRow
          text={t`The user has not chosen a password yet. A new mail replaces the link of the previous one.`}
        >
          <Button
            variant="outline"
            aria-busy={pending}
            aria-disabled={pending}
            onClick={() => void resend()}
          >
            {pending ? t`Sending…` : t`Resend the setup mail`}
          </Button>
        </ActionRow>
      )}
      {error !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {notice}
      </p>
    </SectionCard>
  );
}
