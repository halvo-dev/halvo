// One user in the admin area (SPEC-0010 AC-06, D6–D9, D25, D26, D40, D52;
// TASK-0594). In the order an admin needs it: what the account is, the account
// form, language and time zone, roles, the setup mail (SPEC-0008), access
// (reset mail, second factors, root flag), linked accounts, keys, servers, the
// data export (TASK-0490), and at the end, like on a server's admin page,
// everything that takes something away: suspending the user or their servers,
// and deleting them.
// Every action has its own permission (user-access.ts). Every change of another
// account is checked by the panel against the dominance rule (403
// target_not_dominated) and the one root guard (409 last_root_admin). The own
// account is changed in the account settings (SPEC-0009 personal rules).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  type FormEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { Avatar } from "@/components/avatar";
import { Fact, Facts } from "@/components/facts";
import { PageHeader } from "@/components/layout/page-header";
import { Button } from "@/components/ui/button";
import { Badge, SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import { AdminQueryFrame, BackLink, Mono, Notice } from "@/features/admin/admin-ui";
import { roleListQueryOptions } from "@/features/admin-roles/role-queries";
import { useMailSetup } from "@/features/admin-settings/settings-model";
import { AccountForm } from "@/features/admin-users/account-form";
import { ExportUserSection } from "@/features/admin-users/export-user-section";
import { LinkedAccountsSection } from "@/features/admin-users/linked-accounts";
import { OwnedServersSection, useOwnedServers } from "@/features/admin-users/owned-servers";
import { PasswordResetRow } from "@/features/admin-users/password-reset";
import { PreferencesForm } from "@/features/admin-users/preferences-form";
import { RoleChecklist } from "@/features/admin-users/role-checklist";
import { ServersSuspensionRow } from "@/features/admin-users/servers-suspension";
import { useEdits } from "@/features/admin-users/use-edits";
import { useUserAccess } from "@/features/admin-users/user-access";
import { UserKeysSection, useFocusAfterClose } from "@/features/admin-users/user-keys";
import { UserBadges } from "@/features/admin-users/user-list-pages";
import { UserPictureSection } from "@/features/admin-users/user-picture-section";
import {
  type AdminUser,
  type AdminUserUpdate,
  adminUserQueryOptions,
  readAdminUser,
  userKeys,
} from "@/features/admin-users/user-queries";
import { ActionRow, ActionStatus } from "@/features/admin-users/user-ui";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { pageHeading, useFocusTarget } from "@/lib/action-focus";
import { api, isApiError, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { localeName } from "@/lib/i18n";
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
      {user.is_managed_externally === true && <Badge>{t`Managed externally`}</Badge>}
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
  // What became of an action, said in the group of the action.
  const [accessStatus, setAccessStatus] = useState("");
  const [endStatus, setEndStatus] = useState("");
  // One question for the whole page, whichever of its forms was edited.
  const [profileDirty, setProfileDirty] = useState(false);
  const [preferencesDirty, setPreferencesDirty] = useState(false);
  const [rolesDirty, setRolesDirty] = useState(false);
  useUnsavedChangesGuard(profileDirty || preferencesDirty || rolesDirty);
  const self = current?.id === target.id;
  const actorRoot = current?.root_admin === true;
  const access = useUserAccess(target);
  const canSetup = access.setup && target.setup_pending;
  const canReset = access.passwordReset && !target.setup_pending;
  const canChange =
    access.manage ||
    access.preferences ||
    canReset ||
    access.deleteApiKeys ||
    access.deleteSshKeys ||
    access.unlinkIdentity ||
    access.suspendServers;
  const owned = useOwnedServers(target.id);
  // Only a number that is certain.
  const ownedCount = owned.complete ? owned.servers?.length : undefined;
  // The reset mail goes away when the panel says that the setup is open: then
  // the setup mail is the way on.
  const resendRef = useRef<HTMLButtonElement>(null);
  useFocusAfterClose(canReset, resendRef, pageHeading);

  async function saved(next: AdminUser) {
    // An answer from before the change must not undo it here.
    await queryClient.cancelQueries({ queryKey: userKeys.detail(next.id), exact: true });
    queryClient.setQueryData(userKeys.detail(next.id), next);
    void queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
    void queryClient.invalidateQueries({ queryKey: ["admin", "roles"] });
  }

  /** After a failed save. The page keeps what it has when this fails as well. */
  async function readAgain() {
    await readAdminUser(target.id).then(saved, () => undefined);
  }

  async function patch(body: AdminUserUpdate): Promise<AdminUser> {
    return unwrap(
      api.PATCH("/api/application/users/{user_id}", {
        params: { path: { user_id: target.id } },
        body,
      }),
    );
  }

  // Back to the button that asked, or to the heading when it goes away.
  const opener = useRef<HTMLElement | null>(null);
  const finalFocus = useFocusTarget(() =>
    opener.current?.isConnected === true ? opener.current : pageHeading.current,
  );
  function ask(next: Action, button: HTMLElement) {
    opener.current = button;
    setAction(next);
  }

  const signedOut = (
    <Trans>
      {target.username} is signed out everywhere at once: every session ends, also open consoles,
      file transfers and SFTP connections.
    </Trans>
  );
  const dialogs: Record<
    Action,
    { title: string; description: ReactNode; confirm: string; run: () => Promise<void> }
  > = {
    suspend: {
      title: t`Suspend ${target.username}?`,
      description: (
        <>
          <p>{signedOut}</p>
          <p>
            <Trans>
              They can no longer sign in or use API keys until you lift the suspension. Nothing is
              deleted.
            </Trans>
          </p>
          <p>
            {ownedCount === undefined ? (
              <Trans>Their servers keep running.</Trans>
            ) : (
              <Plural
                value={ownedCount}
                _0="The user owns no server."
                one="Their # server keeps running."
                other="Their # servers keep running."
              />
            )}
          </p>
        </>
      ),
      confirm: t`Suspend user`,
      run: async () => {
        await saved(await patch({ suspended: true }));
        setEndStatus(t`${target.username} is suspended.`);
      },
    },
    unsuspend: {
      title: t`Lift the suspension of ${target.username}?`,
      description: t`The user can sign in again.`,
      confirm: t`Lift suspension`,
      run: async () => {
        await saved(await patch({ suspended: false }));
        setEndStatus(t`The suspension of ${target.username} is lifted.`);
      },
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
        // The answer is empty, and `target` may be old by now.
        const key = userKeys.detail(target.id);
        await queryClient.cancelQueries({ queryKey: key, exact: true });
        queryClient.setQueryData(key, (user: AdminUser | undefined) =>
          user === undefined ? user : { ...user, mfa_enabled: false },
        );
        void queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
        setAccessStatus(t`The second factors of ${target.username} were removed.`);
      },
    },
    "grant-root": {
      title: t`Make ${target.username} a root admin?`,
      description: t`A root admin holds every admin permission on every node, independent of roles. The user is signed out everywhere and signs in again with the new rights.`,
      confirm: t`Make root admin`,
      run: async () => {
        await saved(await setRoot(target.id, true));
        setAccessStatus(t`${target.username} is now a root admin.`);
      },
    },
    "revoke-root": {
      title: t`Remove root admin from ${target.username}?`,
      description: t`The user keeps only the permissions of their roles. The user is signed out everywhere. The last active root admin cannot lose the flag.`,
      confirm: t`Remove root admin`,
      run: async () => {
        await saved(await setRoot(target.id, false));
        setAccessStatus(t`${target.username} is no longer a root admin.`);
      },
    },
    delete: {
      title: t`Delete ${target.username}?`,
      description: (
        <>
          <p>{signedOut}</p>
          <p>
            <Trans>
              Their API keys, SSH keys, passkeys and linked accounts are deleted, and they lose
              access to the servers of other users. This cannot be undone.
            </Trans>
          </p>
          <p>
            {ownedCount === undefined ? (
              <Trans>
                A user who still owns servers cannot be deleted; transfer or delete their servers
                first.
              </Trans>
            ) : (
              <Plural
                value={ownedCount}
                _0="The user owns no server."
                one="The user still owns # server. The panel refuses the deletion until it is transferred or deleted."
                other="The user still owns # servers. The panel refuses the deletion until they are transferred or deleted."
              />
            )}
          </p>
        </>
      ),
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
  const fullName = [target.first_name, target.last_name].filter(Boolean).join(" ");

  return (
    <>
      <SectionCard title={t`Overview`}>
        <Facts>
          {fullName !== "" && <Fact label={t`Name`}>{fullName}</Fact>}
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
          {target.external_id != null && (
            <Fact label={t`External ID`}>
              <Mono className="text-sm">{target.external_id}</Mono>
            </Fact>
          )}
          {target.is_managed_externally === true && (
            <Fact label={t`Managed by`}>{t`Another system, not this panel`}</Fact>
          )}
          <Fact label={t`Language`}>
            {target.language === undefined ? (
              t`Not chosen`
            ) : (
              <span lang={target.language}>{localeName(target.language)}</span>
            )}
          </Fact>
          <Fact label={t`Time zone`}>
            {target.timezone === undefined ? (
              t`Not chosen`
            ) : (
              <span translate="no">{target.timezone}</span>
            )}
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
        <Notice>
          <Trans>
            This is your own account. Change your email address, password and second factors in{" "}
            <Link to="/account" className="underline underline-offset-3">
              your account settings
            </Link>
            . Nobody can change their own roles, suspension or root flag.
          </Trans>
        </Notice>
      ) : target.root_admin && !actorRoot ? (
        // D25: a root target needs a human root actor; every change would be refused.
        <Notice>
          <Trans>This user is a root admin. Only root admins can change root admins.</Trans>
        </Notice>
      ) : (
        !canChange && (
          <Notice>
            <Trans>You can view this user but not change them.</Trans>
          </Notice>
        )
      )}
      {access.manage && (
        <AccountForm
          target={target}
          actorRoot={actorRoot}
          onSaved={saved}
          onFailed={readAgain}
          onDirty={setProfileDirty}
          patch={patch}
        />
      )}
      {access.manage && <UserPictureSection target={target} />}
      {access.preferences && (
        <PreferencesForm target={target} onSaved={saved} onDirty={setPreferencesDirty} />
      )}
      {access.manage && (
        <RolesForm target={target} onSaved={saved} onDirty={setRolesDirty} patch={patch} />
      )}
      {canSetup && (
        <SetupMailSection target={target} canSetPassword={access.manage} buttonRef={resendRef} />
      )}
      {(access.manage || canReset) && (
        <SectionCard
          title={t`Access`}
          description={
            <Trans>
              You can only change users who hold no right that you lack, on any node or server.
            </Trans>
          }
        >
          {canReset && <PasswordResetRow target={target} onStatus={setAccessStatus} />}
          {access.manage && (
            <>
              <ActionRow
                title={t`Second factors`}
                text={
                  target.mfa_enabled
                    ? t`For a user who lost their second factors. Needs a fresh confirmation of your identity.`
                    : t`The user has no second factor.`
                }
              >
                {target.mfa_enabled && (
                  <Button
                    variant="destructive"
                    onClick={(event) => ask("mfa", event.currentTarget)}
                  >
                    <Trans>Reset second factors</Trans>
                  </Button>
                )}
              </ActionRow>
              <ActionRow
                title={t`Root admin`}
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
                    <Button
                      variant="outline"
                      onClick={(event) => ask("revoke-root", event.currentTarget)}
                    >
                      <Trans>Remove root admin</Trans>
                    </Button>
                  ) : (
                    <Button
                      variant="outline"
                      onClick={(event) => ask("grant-root", event.currentTarget)}
                    >
                      <Trans>Make root admin</Trans>
                    </Button>
                  ))}
              </ActionRow>
            </>
          )}
          <ActionStatus>{accessStatus}</ActionStatus>
        </SectionCard>
      )}
      <LinkedAccountsSection target={target} access={access} />
      <UserKeysSection target={target} access={access} />
      <OwnedServersSection target={target} />
      <ExportUserSection target={target} />
      {(access.manage || access.suspendServers) && (
        <PreviewSection title={t`Status and deletion`} className="border-destructive/40">
          {access.manage && (
            <ActionRow
              title={target.suspended ? t`User is suspended` : t`Suspend user`}
              text={
                target.suspended
                  ? t`The user is suspended and cannot sign in.`
                  : t`Suspend the user to stop every sign-in and API key at once.`
              }
            >
              {target.suspended ? (
                <Button
                  variant="outline"
                  onClick={(event) => ask("unsuspend", event.currentTarget)}
                >
                  <Trans>Lift suspension</Trans>
                </Button>
              ) : (
                <Button
                  variant="destructive"
                  onClick={(event) => ask("suspend", event.currentTarget)}
                >
                  <Trans>Suspend user</Trans>
                </Button>
              )}
            </ActionRow>
          )}
          {access.suspendServers && <ServersSuspensionRow target={target} />}
          {access.manage && (
            <ActionRow
              title={t`Delete user`}
              text={
                ownedCount === undefined || ownedCount === 0
                  ? t`Deletes the account. Servers of the user must be gone first.`
                  : ownedCount === 1
                    ? t`The user still owns 1 server. Transfer or delete it first (see Owned servers); until then the panel refuses the deletion.`
                    : t`The user still owns ${ownedCount} servers. Transfer or delete them first (see Owned servers); until then the panel refuses the deletion.`
              }
            >
              <Button variant="destructive" onClick={(event) => ask("delete", event.currentTarget)}>
                <Trans>Delete user</Trans>
              </Button>
            </ActionRow>
          )}
          <ActionStatus>{endStatus}</ActionStatus>
        </PreviewSection>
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
        finalFocus={finalFocus}
        onConfirm={async () => {
          await dialog?.run();
          // Its button goes away with the last factor.
          if (action === "mfa") opener.current = null;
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

function RolesForm({
  target,
  onSaved,
  onDirty,
  patch,
}: {
  target: AdminUser;
  onSaved: (user: AdminUser) => Promise<void>;
  onDirty: (dirty: boolean) => void;
  patch: (body: AdminUserUpdate) => Promise<AdminUser>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const roles = useQuery(roleListQueryOptions);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  // Every role with whether the user has it; an edit is a tick that was changed.
  const held: Record<string, boolean> = Object.fromEntries([
    ...(roles.data ?? []).map((role) => [role.id, false]),
    ...target.roles.map((role) => [role.id, true]),
  ]);
  const ticks = useEdits(held, pending);
  const selected = new Set(Object.keys(ticks.values).filter((role) => ticks.values[role]));
  const changed = Object.keys(ticks.edits).some(
    (role) => ticks.values[role] !== (held[role] ?? false),
  );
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
    const sent = ticks.edits;
    setPending(true);
    try {
      const next = await patch({ role_ids: [...selected] });
      await onSaved(next);
      ticks.settle(sent);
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
          onChange={(next) => {
            for (const role of new Set([...selected, ...next])) {
              if (selected.has(role) !== next.has(role)) ticks.change(role, next.has(role));
            }
          }}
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
  buttonRef,
}: {
  target: AdminUser;
  canSetPassword: boolean;
  buttonRef: RefObject<HTMLButtonElement | null>;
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
          title={t`Setup mail`}
          text={t`The user has not chosen a password yet. A new mail replaces the link of the previous one.`}
        >
          <Button
            ref={buttonRef}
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
