// Admin users (SPEC-0010 AC-06, D8, D9, D25; P-API-02): `/admin/users`
// (search, filters, pages) and `/admin/users/new` (with a password or the
// SPEC-0008 account-setup mail, and roles). Reading needs `admin.users.read`,
// changes `admin.users.manage`; the panel decides (S-01, dominance D25).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { MailWarningIcon, PlusIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { Avatar } from "@/components/avatar";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { SearchField } from "@/components/ui/search-field";
import { StateLabel } from "@/components/ui/state-mark";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Badge, SectionCard } from "@/features/account/account-ui";
import { FilterBar, FilterSelect, filterSearchClass } from "@/features/admin/admin-filters";
import {
  AdminQueryFrame,
  BackLink,
  Disclosure,
  isForbidden,
  NoAccess,
  RowMeta,
  rowLinkClass,
  TableSkeleton,
  useNumber,
} from "@/features/admin/admin-ui";
import { roleListQueryOptions } from "@/features/admin-roles/role-queries";
import { useMailSetup } from "@/features/admin-settings/settings-model";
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
import { RoleChecklist } from "@/features/admin-users/role-checklist";
import {
  USER_QUERY_MIN,
  type UserFilters,
  type UserListEntry,
  type UserSearch,
  userFiltersOf,
  userKeys,
  userListQueryOptions,
  userSearchOf,
} from "@/features/admin-users/user-queries";
import { NewPasswordFields, useValidateNewPassword } from "@/features/auth/new-password-fields";
import { checkboxClass } from "@/features/eggs/form-fields";
import { ApiError, api, isApiError, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useAdminPermission, useCurrentUser } from "@/lib/session";
import { useEditedFormGuard } from "@/lib/unsaved";

export function UserBadges({
  user,
}: {
  user: Pick<UserListEntry, "root_admin" | "setup_pending"> & { suspended?: boolean };
}) {
  const { t } = useLingui();
  return (
    <>
      {user.root_admin && <Badge tone="success">{t`Root admin`}</Badge>}
      {user.suspended === true && <Badge tone="warning">{t`Suspended`}</Badge>}
      {user.setup_pending && <Badge>{t`Setup pending`}</Badge>}
    </>
  );
}

/**
 * TASK-0269: an account's state as a map symbol. Suspended is the crossed
 * square, an invited account still waiting for its setup the half circle.
 */
export function UserState({
  user,
}: {
  user: Pick<UserListEntry, "setup_pending"> & { suspended?: boolean };
}) {
  const { t } = useLingui();
  if (user.suspended === true) return <StateLabel state="error">{t`Suspended`}</StateLabel>;
  if (user.setup_pending) {
    return (
      <StateLabel state="starting" pulse={false}>
        {t`Setup pending`}
      </StateLabel>
    );
  }
  return <StateLabel state="running">{t`Active`}</StateLabel>;
}

/**
 * Audit J-15: invited accounts (setup_pending, SPEC-0005 D17) wait for a
 * setup mail that never comes while no mail server is set up. Shown when a
 * listed user is setup_pending and the settings say mail is missing.
 */
function NoMailForSetupNotice() {
  const id = useId();
  const mail = useMailSetup();
  if (mail !== "missing") return null;
  // TASK-0309 (density rule 10): the consequence and the mail settings link
  // stay visible; what to do for each user sits behind "What you can do".
  return (
    <Callout
      role="note"
      aria-labelledby={`${id}-title`}
      icon={<MailWarningIcon aria-hidden="true" />}
      title={
        <span id={`${id}-title`}>
          <Trans>Invited users get no setup mail</Trans>
        </span>
      }
      description={
        <Trans>No mail server is set up, so users marked “Setup pending” get no setup mail.</Trans>
      }
      actions={
        <Link to="/admin/settings/mail" className={buttonVariants({ variant: "outline" })}>
          <Trans>Open the mail settings</Trans>
        </Link>
      }
      detailsLabel={<Trans>What you can do</Trans>}
      details={
        <p className="break-words">
          <Trans>
            No mail server is set up. Users marked “Setup pending” have no password yet and Halvo
            cannot send them the setup mail. Open such a user and set a password for them, or set up
            mail and resend the mail.
          </Trans>
        </p>
      }
    />
  );
}

/** From 40rem (Tailwind `sm`) the user filters stand open in one row. */
const WIDE_FILTERS = "(min-width: 40rem)";

function subscribeWide(listener: () => void): () => void {
  if (typeof window.matchMedia !== "function") return () => undefined;
  const query = window.matchMedia(WIDE_FILTERS);
  query.addEventListener("change", listener);
  return () => query.removeEventListener("change", listener);
}

function wideFilters(): boolean {
  return typeof window.matchMedia !== "function" || window.matchMedia(WIDE_FILTERS).matches;
}

export function UsersPage({
  search,
  onSearch,
}: {
  search: UserSearch;
  onSearch: (search: UserSearch) => void;
}) {
  const { t, i18n } = useLingui();
  const n = useNumber();
  const filters = userFiltersOf(search);
  const roles = useQuery(roleListQueryOptions);
  // A one-character search is no search (the panel needs 2): the field says so on submit.
  const [queryError, setQueryError] = useState<string | undefined>(undefined);
  const effective: UserFilters =
    filters.query.length < USER_QUERY_MIN ? { ...filters, query: "" } : filters;
  const users = useInfiniteQuery(userListQueryOptions(effective));
  const list = users.data?.pages.flatMap((page) => page.data) ?? [];
  const filtered =
    effective.query.trim() !== "" ||
    effective.status !== "all" ||
    effective.kind !== "all" ||
    effective.roleId !== "";
  const forbidden = users.isError && isForbidden(users.error);
  const currentUser = useCurrentUser();

  function set(next: Partial<UserFilters>) {
    onSearch(userSearchOf({ ...filters, ...next }));
  }
  // P-12 (TASK-0298): on phones the search stays, and status, root admin and
  // role sit behind "More filters" so the list starts on the first screen.
  const wide = useSyncExternalStore(subscribeWide, wideFilters, () => true);
  const [moreOpen, setMoreOpen] = useState(false);
  const moreFilters = (
    <>
      <FilterSelect
        label={t`Status`}
        value={filters.status}
        onChange={(event) => set({ status: event.currentTarget.value as UserFilters["status"] })}
      >
        <option value="all">{t`All`}</option>
        <option value="active">{t`Active`}</option>
        <option value="suspended">{t`Suspended`}</option>
      </FilterSelect>
      <FilterSelect
        label={t`Root admin`}
        value={filters.kind}
        onChange={(event) => set({ kind: event.currentTarget.value as UserFilters["kind"] })}
      >
        <option value="all">{t`All`}</option>
        <option value="root">{t`Root admins`}</option>
        <option value="other">{t`Not root admins`}</option>
      </FilterSelect>
      {roles.isSuccess && roles.data.length > 0 && (
        <FilterSelect
          label={t`Role`}
          value={filters.roleId}
          onChange={(event) => set({ roleId: event.currentTarget.value })}
        >
          <option value="">{t`Any role`}</option>
          {roles.data.map((role) => (
            <option key={role.id} value={role.id}>
              {role.name}
            </option>
          ))}
        </FilterSelect>
      )}
    </>
  );
  const activeMore =
    (filters.status !== "all" ? 1 : 0) +
    (filters.kind !== "all" ? 1 : 0) +
    (filters.roleId !== "" ? 1 : 0);
  function reset() {
    setQueryError(undefined);
    onSearch({});
  }

  return (
    <>
      <PageHeader
        title={t`Users`}
        description={<Trans>Accounts of this panel: create, suspend and change users.</Trans>}
        action={
          !forbidden &&
          canPerform(currentUser, "admin.users.manage") && (
            <Link to="/admin/users/new" className={buttonVariants({})}>
              <PlusIcon aria-hidden="true" />
              <Trans>New user</Trans>
            </Link>
          )
        }
      />
      {forbidden ? (
        <NoAccess>
          <Trans>You do not have permission to see the users.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-4">
          <FilterBar
            label={t`Filter users`}
            status={
              users.isSuccess
                ? users.hasNextPage
                  ? t`${n(list.length)} users shown, more available.`
                  : list.length === 1
                    ? t`1 user shown.`
                    : t`${n(list.length)} users shown.`
                : ""
            }
            onReset={filtered && !(users.isSuccess && list.length === 0) ? reset : undefined}
          >
            <SearchField
              className={filterSearchClass}
              label={t`Username or email starts with`}
              value={filters.query}
              error={queryError}
              onSearch={(text) => {
                if (text.length > 0 && text.length < USER_QUERY_MIN) {
                  setQueryError(t`Enter at least ${USER_QUERY_MIN} characters to search.`);
                  return false;
                }
                setQueryError(undefined);
                set({ query: text });
                return true;
              }}
            />
            {wide ? (
              moreFilters
            ) : (
              <Disclosure
                className="w-full"
                open={moreOpen}
                onToggle={(event) => setMoreOpen(event.currentTarget.open)}
                data-more-filters=""
                label={activeMore > 0 ? t`More filters (${n(activeMore)} active)` : t`More filters`}
              >
                <div className="mt-2 flex min-w-0 flex-wrap gap-3">{moreFilters}</div>
              </Disclosure>
            )}
          </FilterBar>
          {list.some((user) => user.setup_pending) && <NoMailForSetupNotice />}
          <AdminQueryFrame
            query={users}
            loadingLabel={t`Loading users…`}
            errorTitle={t`The users could not be loaded`}
            skeleton={<TableSkeleton columns={3} />}
          >
            {() =>
              list.length === 0 ? (
                <EmptyState
                  data-empty="users"
                  vignette={filtered ? "search" : "users"}
                  title={
                    filtered ? (
                      <Trans>No user matches these filters.</Trans>
                    ) : (
                      <Trans>There are no users yet.</Trans>
                    )
                  }
                  action={
                    filtered ? (
                      <Button variant="outline" onClick={reset}>
                        <Trans>Reset filters</Trans>
                      </Button>
                    ) : undefined
                  }
                />
              ) : (
                <div className="flex min-w-0 flex-col gap-3">
                  <TableFrame
                    aria-label={filtered ? t`Matching users` : t`Users`}
                    className="[&_tbody_:is(a,button,input,select)]:scroll-mt-12"
                  >
                    <Table aria-label={filtered ? t`Matching users` : t`Users`}>
                      <TableHeader sticky>
                        <TableRow className="hover:bg-transparent">
                          <TableHead>{t`User`}</TableHead>
                          {wide && <TableHead className="w-0">{t`State`}</TableHead>}
                          <TableHead className="hidden md:table-cell">{t`Roles`}</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {list.map((user) => (
                          <TableRow key={user.id} data-user={user.id}>
                            <TableCell className="min-w-0 py-3">
                              <div className="flex min-w-0 items-start gap-3">
                                <Avatar name={user.username} src={user.avatar_url} />
                                <div className="min-w-0 flex-1">
                                  <span className="flex min-w-0 flex-wrap items-center gap-2">
                                    <Link
                                      to="/admin/users/$userId"
                                      params={{ userId: user.id }}
                                      className={rowLinkClass}
                                    >
                                      {user.username}
                                    </Link>
                                    {user.root_admin && <Badge>{t`Root admin`}</Badge>}
                                    {/* Phones: the state beside the name leaves the row to the address. */}
                                    {!wide && (
                                      <span className="ms-auto whitespace-nowrap">
                                        <UserState user={user} />
                                      </span>
                                    )}
                                  </span>
                                  <RowMeta className="break-all">{user.email}</RowMeta>
                                  {user.roles !== undefined && user.roles.length > 0 && (
                                    <RowMeta className="md:hidden">
                                      {t`Roles: ${user.roles.map((role) => role.name).join(", ")}`}
                                    </RowMeta>
                                  )}
                                </div>
                              </div>
                            </TableCell>
                            {wide && (
                              <TableCell className="py-3 whitespace-nowrap">
                                <UserState user={user} />
                              </TableCell>
                            )}
                            <TableCell className="hidden py-3 break-words text-muted-foreground md:table-cell">
                              {user.roles !== undefined && user.roles.length > 0 ? (
                                user.roles.map((role) => role.name).join(", ")
                              ) : (
                                <>
                                  <span aria-hidden="true">–</span>
                                  <span className="sr-only">{t`No role`}</span>
                                </>
                              )}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </TableFrame>
                  {users.hasNextPage && (
                    <LoadMoreButton pending={users.isFetchingNextPage} onLoad={users.fetchNextPage}>
                      <Trans>Load more users</Trans>
                    </LoadMoreButton>
                  )}
                  {users.isFetchNextPageError && (
                    <p role="alert" className="text-sm break-words text-destructive">
                      {failureText(i18n, users.error, t`More users could not be loaded.`)}
                    </p>
                  )}
                </div>
              )
            }
          </AdminQueryFrame>
        </div>
      )}
    </>
  );
}

type CreateField = "username" | "email" | IdentityField | "password" | "confirm" | "roles";

function NewUserForm() {
  const { t, i18n } = useLingui();
  const id = useId();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const validatePassword = useValidateNewPassword();
  const roles = useQuery(roleListQueryOptions);
  const [withPassword, setWithPassword] = useState(false);
  const [roleIds, setRoleIds] = useState<ReadonlySet<string>>(new Set());
  const identityProblem = useIdentityProblem();
  const takenExternalId = useTakenExternalId();
  const [identity, setIdentity] = useState<IdentityValues>({
    first_name: "",
    last_name: "",
    external_id: "",
  });
  const [managed, setManaged] = useState(false);
  const [moreOpen, setMoreOpen] = useState(false);
  const [errors, setErrors] = useState<Partial<Record<CreateField, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const guard = useEditedFormGuard(pending);
  const usernameRef = useRef<HTMLInputElement>(null);
  const emailRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);
  const focusAfterErrors = useRef(false);
  const identityError = IDENTITY_FIELDS.find((field) => errors[field] !== undefined);

  useEffect(() => {
    if (!focusAfterErrors.current) return;
    focusAfterErrors.current = false;
    if (errors.username !== undefined) usernameRef.current?.focus();
    else if (errors.email !== undefined) emailRef.current?.focus();
    else if (identityError !== undefined) {
      document.getElementById(`${id}-${identityError}`)?.focus();
    } else if (errors.password !== undefined) passwordRef.current?.focus();
    else if (errors.confirm !== undefined) confirmRef.current?.focus();
    else if (errors.roles !== undefined) document.getElementById(`${id}-roles`)?.focus();
  }, [errors, id, identityError]);

  function show(found: Partial<Record<CreateField, string>>) {
    focusAfterErrors.current = true;
    setErrors(found);
    // A wrong entry is never hidden behind the closed line.
    if (IDENTITY_FIELDS.some((field) => found[field] !== undefined)) setMoreOpen(true);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const username = String(data.get("username") ?? "").trim();
    const email = String(data.get("email") ?? "").trim();
    const password = String(data.get("password") ?? "");
    const confirm = String(data.get("confirm") ?? "");
    const found: Partial<Record<CreateField, string>> = {};
    if (!/^[a-z0-9][a-z0-9_.-]{2,31}$/.test(username)) {
      found.username = t`Use 3 to 32 lowercase letters, digits, dots, dashes or underscores, starting with a letter or digit.`;
    }
    if (!/^[^\s@]+@[^\s@]+$/.test(email) || email.length > 254) {
      found.email = t`Enter a valid email address.`;
    }
    for (const field of IDENTITY_FIELDS) {
      const problem = identityProblem(field, identity[field]);
      if (problem !== undefined) found[field] = problem;
    }
    if (withPassword) Object.assign(found, validatePassword(password, confirm));
    if (roleIds.size > 20) found.roles = t`A user can hold at most 20 roles.`;
    setFormError(undefined);
    if (Object.keys(found).length > 0) {
      show(found);
      setFormError(t`Check the marked fields.`);
      return;
    }
    setErrors({});
    setPending(true);
    try {
      const created = await unwrap(
        api.POST("/api/application/users", {
          body: {
            username,
            email,
            ...Object.fromEntries(
              IDENTITY_FIELDS.map((field) => [field, identity[field].trim()]).filter(
                ([, value]) => value !== "",
              ),
            ),
            ...(managed ? { is_managed_externally: true } : {}),
            ...(withPassword ? { password } : {}),
            ...(roleIds.size > 0 ? { role_ids: [...roleIds] } : {}),
          },
        }),
      );
      queryClient.setQueryData(userKeys.detail(created.id), created);
      await queryClient.invalidateQueries({ queryKey: [...userKeys.all, "list"] });
      await navigate({
        to: "/admin/users/$userId",
        params: { userId: created.id },
        ignoreBlocker: true,
      });
    } catch (error) {
      const mapped: Partial<Record<CreateField, string>> = {};
      if (error instanceof ApiError) {
        for (const fieldError of error.fieldErrors) {
          const head = fieldError.pointer.split("/")[1];
          const field: CreateField | undefined =
            head === "username" || head === "email" || head === "password"
              ? head
              : head === "role_ids"
                ? "roles"
                : isIdentityField(head)
                  ? head
                  : undefined;
          if (field !== undefined && mapped[field] === undefined) {
            mapped[field] =
              field === "external_id" && error.code === "conflict"
                ? takenExternalId
                : problemMessage(i18n, fieldError.code);
          }
        }
        if (error.code === "conflict" && mapped.external_id === undefined) {
          mapped.username = t`This username or email address is already used by another account.`;
        }
        if (error.code === "role_permission_not_held" || error.code === "role_limit_reached") {
          mapped.roles = problemMessage(i18n, error.code);
        }
      }
      if (Object.keys(mapped).length > 0) show(mapped);
      // The field says which entry is taken; reloading would only lose the form.
      setFormError(
        isApiError(error, "conflict")
          ? t`The user was not created.`
          : failureText(
              i18n,
              error,
              t`The user could not be created. Check your connection and try again.`,
            ),
      );
    } finally {
      setPending(false);
    }
  }

  const fieldError = (field: CreateField) =>
    errors[field] === undefined ? null : (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    );

  return (
    <>
      <BackLink to="/admin/users">
        <Trans>All users</Trans>
      </BackLink>
      <PageHeader title={t`New user`} />
      <form
        noValidate
        {...guard}
        onSubmit={(event) => void submit(event)}
        className="flex max-w-3xl min-w-0 flex-col gap-5"
      >
        <SectionCard title={t`Account`}>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-username`}>{t`Username`}</Label>
            <Input
              ref={usernameRef}
              id={`${id}-username`}
              name="username"
              className="h-10"
              autoComplete="off"
              spellCheck={false}
              autoCapitalize="none"
              aria-invalid={errors.username !== undefined}
              aria-describedby={errors.username !== undefined ? `${id}-username-error` : undefined}
            />
            {fieldError("username")}
          </div>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-email`}>{t`Email address`}</Label>
            <Input
              ref={emailRef}
              id={`${id}-email`}
              name="email"
              type="email"
              className="h-10"
              autoComplete="off"
              spellCheck={false}
              aria-invalid={errors.email !== undefined}
              aria-describedby={errors.email !== undefined ? `${id}-email-error` : undefined}
            />
            {fieldError("email")}
          </div>
          <fieldset className="flex min-w-0 flex-col gap-2">
            <legend className="mb-1 text-sm font-medium">{t`Password`}</legend>
            <label className="flex min-h-6 w-fit cursor-pointer items-start gap-2 text-sm break-words">
              <input
                type="radio"
                name={`${id}-password-mode`}
                className={`${checkboxClass} mt-0.5`}
                checked={!withPassword}
                onChange={() => setWithPassword(false)}
              />
              <span className="min-w-0">
                <Trans>Send an account setup mail: the user chooses their own password.</Trans>
              </span>
            </label>
            <label className="flex min-h-6 w-fit cursor-pointer items-start gap-2 text-sm break-words">
              <input
                type="radio"
                name={`${id}-password-mode`}
                className={`${checkboxClass} mt-0.5`}
                checked={withPassword}
                onChange={() => setWithPassword(true)}
              />
              <span className="min-w-0">
                <Trans>Set a password now and tell it to the user yourself.</Trans>
              </span>
            </label>
          </fieldset>
          {withPassword && (
            <NewPasswordFields
              errors={{
                ...(errors.password !== undefined ? { password: errors.password } : {}),
                ...(errors.confirm !== undefined ? { confirm: errors.confirm } : {}),
              }}
              passwordRef={passwordRef}
              confirmRef={confirmRef}
            />
          )}
          <Disclosure
            label={t`Name and external ID (optional)`}
            open={moreOpen}
            onToggle={(event) => setMoreOpen(event.currentTarget.open)}
          >
            <div className="flex min-w-0 flex-col gap-4 pt-2 pb-3">
              <NameFields
                id={id}
                values={identity}
                errors={errors}
                onChange={(field, value) =>
                  setIdentity((current) => ({ ...current, [field]: value }))
                }
              />
              <ExternalIdField
                id={id}
                value={identity.external_id}
                error={errors.external_id}
                onChange={(value) => setIdentity((current) => ({ ...current, external_id: value }))}
              />
              <ManagedCheckbox id={id} checked={managed} onChange={setManaged} />
            </div>
          </Disclosure>
          <p className="text-sm break-words text-muted-foreground">
            <Trans>
              A new user is never a root admin. Make them root admin afterwards on their page.
            </Trans>
          </p>
        </SectionCard>
        <SectionCard title={t`Roles`}>
          <RoleChecklist
            id={`${id}-roles`}
            roles={roles}
            selected={roleIds}
            onChange={setRoleIds}
            error={errors.roles}
            errorId={`${id}-roles-error`}
          />
          {fieldError("roles")}
        </SectionCard>
        {formError !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <div className="flex flex-wrap gap-3">
          <Button type="submit" aria-busy={pending} aria-disabled={pending || undefined}>
            {pending ? t`Creating…` : t`Create user`}
          </Button>
          <Button
            type="button"
            variant="outline"
            onClick={() => void navigate({ to: "/admin/users" })}
          >
            <Trans>Cancel</Trans>
          </Button>
        </div>
      </form>
    </>
  );
}

/**
 * The creation page only for a holder of admin.users.manage (SPEC-0010 D53): a direct URL
 * or a grant revoked while the page is open shows no form (the panel still
 * refuses the write, S-01).
 */
export function NewUserPage() {
  const { t } = useLingui();
  const allowed = useAdminPermission("admin.users.manage");
  if (allowed === "pending") {
    return (
      <>
        <PageHeader title={t`New user`} />
        <p role="status" aria-busy="true" className="text-sm text-muted-foreground">
          {t`Checking your permissions…`}
        </p>
      </>
    );
  }
  if (!allowed) {
    return (
      <>
        <PageHeader title={t`New user`} />
        <NoAccess>
          <Trans>You do not have permission to create users.</Trans>
        </NoAccess>
      </>
    );
  }
  return <NewUserForm />;
}
