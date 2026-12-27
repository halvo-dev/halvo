// The profile of `/account` (SPEC-0009 D25, D33, D46; P-AUTH-09): the username,
// the names and the email address. A change of the username or the address
// needs sudo (D9), one of the names does not; `sudo.run` asks once
// after a `sudo_required` answer. An email change only sends a confirmation
// link to the new address (`/account/email/confirm#token=…`, D80); the address
// changes when that link is opened.
import { Trans, useLingui } from "@lingui/react/macro";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { Badge, QueryFrame, SectionCard } from "@/features/account/account-ui";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { useFocusKeeper } from "@/lib/action-focus";
import { type Account, ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { formatWait } from "@/lib/format";
import { sessionQueryKey } from "@/lib/session";

/** `Account.username` and `AccountUpdate.username` (SPEC-0001 rules). */
export const USERNAME_PATTERN = /^[a-z0-9][a-z0-9_.-]{2,31}$/;
/** `EmailChangeRequest.email`: 3 to 254 characters. */
export const EMAIL_MAX_LENGTH = 254;
/** `AccountUpdate.first_name` and `last_name`, in characters (code points) as the panel counts. */
const NAME_MAX_LENGTH = 64;
const NAMES = ["first_name", "last_name"] as const;
type Name = (typeof NAMES)[number];
/** A rough shape check only; the panel validates the address. */
const EMAIL_SHAPE = /^[^\s@]+@[^\s@]+$/u;

/**
 * Puts what one form saved into the cached account. Only its own fields: the
 * answer may be older than what another form of the page saved meanwhile.
 */
async function storeSaved(queryClient: QueryClient, saved: Partial<Account>) {
  const query = { queryKey: accountQueryKey, exact: true };
  const reading = queryClient.isFetching(query) > 0;
  // An answer from before the save must not undo it here.
  await queryClient.cancelQueries(query);
  queryClient.setQueryData<Account>(accountQueryKey, (current) =>
    current === undefined ? current : { ...current, ...saved },
  );
  // The cancelled read may have carried another change: ask again.
  if (reading) void queryClient.invalidateQueries(query);
}

export function ProfileSection() {
  const { t } = useLingui();
  const account = useQuery(accountQueryOptions);
  const headingRef = useRef<HTMLHeadingElement>(null);
  // The forms go away with the focus when another system takes the account over.
  const keepFocus = useFocusKeeper(headingRef);
  const managed = account.data && account.data.is_managed_externally === true;
  const [managedBefore, setManagedBefore] = useState(managed);
  const [takenOver, setTakenOver] = useState(false);
  if (managed !== undefined && managed !== managedBefore) {
    setManagedBefore(managed);
    setTakenOver(managed && managedBefore === false);
  }
  return (
    <SectionCard
      title={t`Profile`}
      description={<Trans>Your username, your name and the email address of your account.</Trans>}
      headingRef={headingRef}
    >
      <div role="status" className="text-sm break-words empty:sr-only">
        {takenOver && (
          <Trans>
            Another system has taken over this account. Changes you had not saved were discarded.
          </Trans>
        )}
      </div>
      <QueryFrame
        query={account}
        loadingLabel={t`Loading your profile…`}
        errorTitle={t`Your profile could not be loaded`}
      >
        {(data) => (
          <div className="flex min-w-0 flex-col gap-6 [&>*+*]:border-t [&>*+*]:pt-6" {...keepFocus}>
            {data.is_managed_externally === true ? (
              <ManagedProfile account={data} />
            ) : (
              <>
                <UsernameForm account={data} />
                {data.first_name !== undefined && data.last_name !== undefined && (
                  <NamesForm account={data} />
                )}
                <EmailForm account={data} />
              </>
            )}
          </div>
        )}
      </QueryFrame>
    </SectionCard>
  );
}

/** Read-only values of the profile; an empty one says so. */
function Facts({ facts }: { facts: { label: string; value: string }[] }) {
  return (
    <dl className="grid min-w-0 gap-x-6 gap-y-3 text-sm sm:grid-cols-2">
      {facts.map(({ label, value }) => (
        <div key={label} className="flex min-w-0 flex-col gap-1">
          <dt className="text-muted-foreground">{label}</dt>
          {value === "" ? (
            <dd className="text-muted-foreground">
              <Trans>Not set</Trans>
            </dd>
          ) : (
            <dd translate="no" className="font-medium wrap-anywhere">
              {value}
            </dd>
          )}
        </div>
      ))}
    </dl>
  );
}

/**
 * An externally managed account (`is_managed_externally`): the panel refuses
 * every change of its username, email address and names, so there is no form.
 */
function ManagedProfile({ account }: { account: Account }) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm break-words text-muted-foreground">
        <Trans>
          Another system manages this account, for example the customer area of your host. Change
          your username, name and email address there.
        </Trans>
      </p>
      <Facts
        facts={[
          { label: t`Username`, value: account.username },
          { label: t`Email address`, value: account.email },
          { label: t`First name`, value: account.first_name ?? "" },
          { label: t`Last name`, value: account.last_name ?? "" },
        ]}
      />
    </div>
  );
}

/** A status line that is always in the accessibility tree (TASK-0154: `empty:sr-only`). */
function SuccessStatus({ children }: { children: ReactNode }) {
  return (
    <div role="status" className="text-sm empty:sr-only">
      {children !== undefined && children !== false && (
        <p className="flex items-start gap-2 break-words">
          <CircleCheckIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span className="min-w-0">{children}</span>
        </p>
      )}
    </div>
  );
}

function FailureMessage({ text }: { text: string | undefined }) {
  if (text === undefined) return null;
  return (
    <Alert variant="destructive">
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription className="break-words">{text}</AlertDescription>
    </Alert>
  );
}

function describedBy(...ids: (string | false | undefined)[]): string | undefined {
  const joined = ids.filter(Boolean).join(" ");
  return joined === "" ? undefined : joined;
}

function UsernameForm({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [changedTo, setChangedTo] = useState<string | undefined>(undefined);

  function fieldError(message: string) {
    setError(message);
    inputRef.current?.focus();
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const username = String(new FormData(event.currentTarget).get("username") ?? "")
      .trim()
      .toLowerCase();
    setError(undefined);
    setFailure(undefined);
    setChangedTo(undefined);
    if (username === account.username) return fieldError(t`This is already your username.`);
    if (!USERNAME_PATTERN.test(username)) {
      return fieldError(
        t`Use 3 to 32 characters: lowercase letters, digits, dots, underscores or hyphens, starting with a letter or digit.`,
      );
    }
    setPending(true);
    try {
      const updated = await sudo.run(() =>
        unwrap(api.PATCH("/api/client/account", { body: { username } })),
      );
      await storeSaved(queryClient, { username: updated.username });
      if (inputRef.current !== null) inputRef.current.value = updated.username;
      // The header and the user menu show the username of the session.
      await queryClient.invalidateQueries({ queryKey: sessionQueryKey });
      setChangedTo(updated.username);
    } catch (failed) {
      if (failed instanceof SudoCancelled) {
        // Closed the confirmation: nothing changed.
      } else if (failed instanceof ApiError && failed.code === "conflict") {
        fieldError(t`This username is already taken. Choose another one.`);
      } else if (
        failed instanceof ApiError &&
        failed.code === "validation_failed" &&
        failed.fieldErrors.some((field) => field.pointer === "/username")
      ) {
        fieldError(t`The panel does not accept this username. Choose another one.`);
      } else if (failed instanceof ApiError && failed.code === "username_change_limited") {
        const wait =
          failed.retryAfterSeconds !== undefined
            ? formatWait(failed.retryAfterSeconds, i18n.locale)
            : undefined;
        setFailure(
          wait !== undefined
            ? t`You can change your username at most 3 times in 30 days. Try again in ${wait}.`
            : t`You can change your username at most 3 times in 30 days. Try again later.`,
        );
      } else {
        setFailure(
          failureText(
            i18n,
            failed,
            t`The username could not be changed. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-w-0 flex-col gap-3"
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-username`}>
          <Trans>Username</Trans>
        </Label>
        <Input
          ref={inputRef}
          id={`${id}-username`}
          name="username"
          defaultValue={account.username}
          autoComplete="username"
          autoCapitalize="none"
          spellCheck={false}
          maxLength={32}
          className="h-10 max-w-sm"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy(`${id}-hint`, error !== undefined && `${id}-error`)}
        />
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          <Trans>
            You sign in and connect to SFTP with it. It can change at most 3 times in 30 days.
          </Trans>
        </p>
        {error !== undefined && (
          <p id={`${id}-error`} className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </div>
      <FailureMessage text={failure} />
      <SuccessStatus>
        {changedTo !== undefined && (
          <Trans>Your username is now {changedTo}. Use it for the next sign-in and for SFTP.</Trans>
        )}
      </SuccessStatus>
      <Button
        type="submit"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending}
      >
        {pending ? <Trans>Saving…</Trans> : <Trans>Change username</Trans>}
      </Button>
    </form>
  );
}

/** A name field: the stored name it started from and the text it shows. */
type NameField = { base: string; text: string };

function nameFields(account: Account): Record<Name, NameField> {
  const field = (name: Name) => ({ base: account[name] ?? "", text: account[name] ?? "" });
  return { first_name: field("first_name"), last_name: field("last_name") };
}

/**
 * First and last name (TASK-0639). An empty field clears its name. A field the
 * user has not edited follows the stored name and is never sent, so a save
 * leaves a name alone that changed elsewhere.
 */
function NamesForm({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const [names, setNames] = useState(() => nameFields(account));
  const [seen, setSeen] = useState(account);
  const [errors, setErrors] = useState<Partial<Record<Name, string>>>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [saved, setSaved] = useState(false);

  // While a save runs, only typing changes the fields: its end compares the texts.
  if (account !== seen && !pending) {
    const stored = nameFields(account);
    const next = (name: Name) =>
      names[name].text === names[name].base ? stored[name] : names[name];
    setSeen(account);
    setNames({ first_name: next("first_name"), last_name: next("last_name") });
  }

  function fieldErrors(messages: Partial<Record<Name, string>>) {
    setErrors(messages);
    const first = NAMES.find((name) => messages[name] !== undefined);
    if (first !== undefined) {
      formRef.current?.querySelector<HTMLInputElement>(`[name=${first}]`)?.focus();
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const body: Schemas["AccountUpdate"] = {};
    const tooLong: Partial<Record<Name, string>> = {};
    for (const name of NAMES) {
      const { base, text } = names[name];
      const value = text.trim();
      if (text === base || value === base) continue;
      body[name] = value;
      if ([...value].length > NAME_MAX_LENGTH) {
        tooLong[name] = t`The name may have at most 64 characters.`;
      }
    }
    setErrors({});
    setFailure(undefined);
    setSaved(false);
    if (Object.keys(body).length === 0) {
      return fieldErrors({ first_name: t`This is already your name.` });
    }
    if (Object.keys(tooLong).length > 0) return fieldErrors(tooLong);
    setPending(true);
    await attempt(
      async () => {
        const stored = nameFields(await unwrap(api.PATCH("/api/client/account", { body })));
        await storeSaved(queryClient, {
          first_name: stored.first_name.base,
          last_name: stored.last_name.base,
        });
        setNames((now) => {
          // What was typed since the request stays, as a change of the stored name.
          const next = (name: Name) =>
            now[name].text === names[name].text
              ? stored[name]
              : { base: stored[name].base, text: now[name].text };
          return { first_name: next("first_name"), last_name: next("last_name") };
        });
        setSaved(true);
      },
      { onError: refuse, onSettled: () => setPending(false) },
    );
  }

  async function refuse(failed: unknown) {
    const refused = failed instanceof ApiError && failed.code === "validation_failed";
    const pointers = refused ? failed.fieldErrors.map((field) => field.pointer) : [];
    const refusedNames = NAMES.filter((name) => pointers.includes(`/${name}`));
    if (refusedNames.length > 0) {
      const message = t`The panel does not accept this name. It may contain an invisible character. Type the name instead of pasting it.`;
      return fieldErrors(Object.fromEntries(refusedNames.map((name) => [name, message])));
    }
    // Another system may manage the account now: the section says so and shows
    // it read-only, without this form.
    if (failed instanceof ApiError && failed.code === "conflict") {
      await queryClient.invalidateQueries({ queryKey: accountQueryKey });
    }
    setFailure(
      failureText(
        i18n,
        failed,
        t`Your name could not be saved. Check your connection and try again.`,
      ),
    );
  }

  const fields = [
    { name: "first_name", label: t`First name`, autoComplete: "given-name" },
    { name: "last_name", label: t`Last name`, autoComplete: "family-name" },
  ] as const;
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-w-0 flex-col gap-3"
    >
      <div className="grid min-w-0 gap-x-6 gap-y-3 sm:grid-cols-2">
        {fields.map(({ name, label, autoComplete }) => (
          <div key={name} className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-${name}`}>{label}</Label>
            <Input
              id={`${id}-${name}`}
              name={name}
              value={names[name].text}
              onChange={(event) => {
                const text = event.currentTarget.value;
                setNames((now) => ({ ...now, [name]: { ...now[name], text } }));
              }}
              autoComplete={autoComplete}
              spellCheck={false}
              className="h-10 max-w-sm"
              aria-invalid={errors[name] !== undefined}
              aria-describedby={describedBy(
                `${id}-hint`,
                errors[name] !== undefined && `${id}-${name}-error`,
              )}
            />
            {errors[name] !== undefined && (
              <p id={`${id}-${name}-error`} className="text-sm break-words text-destructive">
                {errors[name]}
              </p>
            )}
          </div>
        ))}
      </div>
      <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
        <Trans>Both names are optional. Administrators of this panel can see them.</Trans>
      </p>
      <FailureMessage text={failure} />
      <SuccessStatus>{saved && <Trans>Your name was saved.</Trans>}</SuccessStatus>
      <Button
        type="submit"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending}
      >
        {pending ? <Trans>Saving…</Trans> : <Trans>Save name</Trans>}
      </Button>
    </form>
  );
}

function EmailForm({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const formRef = useRef<HTMLFormElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [sentTo, setSentTo] = useState<string | undefined>(undefined);

  function fieldError(message: string) {
    setError(message);
    inputRef.current?.focus();
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const email = String(new FormData(event.currentTarget).get("email") ?? "").trim();
    setError(undefined);
    setFailure(undefined);
    setSentTo(undefined);
    if (email === "") return fieldError(t`Enter the new email address.`);
    if (email.length < 3 || email.length > EMAIL_MAX_LENGTH || !EMAIL_SHAPE.test(email)) {
      return fieldError(t`Enter a valid email address, for example name@example.com.`);
    }
    if (email.toLowerCase() === account.email.toLowerCase()) {
      return fieldError(t`This is already the email address of your account.`);
    }
    setPending(true);
    try {
      await sudo.run(() => unwrap(api.POST("/api/client/account/email", { body: { email } })));
      formRef.current?.reset();
      setSentTo(email);
    } catch (failed) {
      if (failed instanceof SudoCancelled) {
        // Closed the confirmation: no link was sent.
      } else if (failed instanceof ApiError && failed.code === "conflict") {
        fieldError(t`This email address cannot be used. Choose another one.`);
      } else if (failed instanceof ApiError && failed.code === "validation_failed") {
        fieldError(t`The panel does not accept this email address. Check it and try again.`);
      } else if (failed instanceof ApiError && failed.code === "email_change_limited") {
        const wait =
          failed.retryAfterSeconds !== undefined
            ? formatWait(failed.retryAfterSeconds, i18n.locale)
            : undefined;
        setFailure(
          wait !== undefined
            ? t`You can request at most 3 email changes in 24 hours. Try again in ${wait}.`
            : t`You can request at most 3 email changes in 24 hours. Try again later.`,
        );
      } else {
        setFailure(
          failureText(
            i18n,
            failed,
            t`The confirmation link could not be sent. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-w-0 flex-col gap-3"
    >
      <div className="mb-1 flex min-w-0 flex-wrap items-center gap-2 text-sm">
        <span className="text-muted-foreground">
          <Trans>Current email address:</Trans>
        </span>
        <span className="min-w-0 font-medium break-all">{account.email}</span>
        {account.email_verified ? (
          <Badge tone="success">
            <Trans>Confirmed</Trans>
          </Badge>
        ) : (
          <Badge tone="warning">
            <Trans>Not confirmed</Trans>
          </Badge>
        )}
      </div>
      {!account.email_verified && (
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            Until the address is confirmed, codes by email are not offered. Opening a password reset
            link or the link of an email change confirms an address.
          </Trans>
        </p>
      )}
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-email`}>
          <Trans>New email address</Trans>
        </Label>
        <Input
          ref={inputRef}
          id={`${id}-email`}
          name="email"
          type="email"
          autoComplete="email"
          spellCheck={false}
          maxLength={EMAIL_MAX_LENGTH}
          className="h-10 max-w-sm"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy(`${id}-hint`, error !== undefined && `${id}-error`)}
        />
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          <Trans>
            We send a confirmation link to the new address and a notice to the current one. The
            address changes only when you open the link, and every session of your account is signed
            out then.
          </Trans>
        </p>
        {error !== undefined && (
          <p id={`${id}-error`} className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </div>
      <FailureMessage text={failure} />
      <SuccessStatus>
        {sentTo !== undefined && (
          <Trans>
            We sent a confirmation link to <span className="break-all">{sentTo}</span>. Open it
            within 24 hours to finish the change.
          </Trans>
        )}
      </SuccessStatus>
      <Button
        type="submit"
        variant="outline"
        className="self-start"
        aria-busy={pending}
        aria-disabled={pending}
      >
        {pending ? <Trans>Sending…</Trans> : <Trans>Send confirmation link</Trans>}
      </Button>
    </form>
  );
}
