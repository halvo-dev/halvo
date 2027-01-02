// The steps of the setup wizard (SPEC-0012 D20, D33, D45; TASK-0118): each
// step completes or skips through `PUT /api/setup/steps/{step}` and gets the
// new wizard state back. Language, instance and admin carry data; the
// recovery words and the master key stay on the terminal (D33: the browser
// only confirms that the commands ran); mail, backup target and eggs are done
// in the admin area with the admin's normal session (D45(8)) and only marked
// here; the node step creates the local node itself with that session and
// completes once it connected (D20(8), audit J-05).
import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CheckCircle2Icon, ExternalLinkIcon, KeyRoundIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { languageLabel } from "@/components/language-name";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { MailDeliveryStatusSection } from "@/features/admin-settings/mail-status";
import { currentValue, useInstanceSettings } from "@/features/admin-settings/settings-model";
import { authStateQueryOptions } from "@/features/auth/auth-state";
import {
  type NewPasswordErrors,
  NewPasswordFields,
  useValidateNewPassword,
} from "@/features/auth/new-password-fields";
import { IndexEggList } from "@/features/egg-index/egg-index";
import { checkboxClass, FieldErrorsContext, fieldId, TextField } from "@/features/eggs/form-fields";
import {
  type CreatedNode,
  CreateNodeForm,
  suggestedNodeUrl,
} from "@/features/nodes/create-node-form";
import { EnrollmentPanel } from "@/features/nodes/enrollment-panel";
import { nodeKeys, nodeListQueryOptions } from "@/features/nodes/node-queries";
import { panelUrlsFrom } from "@/features/nodes/same-host-warning";
import { BundledEggs } from "@/features/setup/setup-bundled-eggs";
import { handoverTarget, updateSetupStep, withoutHandoverUrl } from "@/features/setup/setup-model";
import {
  ApiError,
  api,
  isApiError,
  type Node,
  type SetupState,
  type SetupStep,
  type SetupStepUpdate,
  unwrap,
} from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { activateLocale, isLocale, LOCALES, type Locale } from "@/lib/i18n";

export interface StepProps {
  step: SetupStep;
  required: boolean;
  /** Called with the wizard state after a successful step. */
  onDone: (state: SetupState) => void;
  /**
   * Called after a refusal that means the shown state is stale (done
   * elsewhere, session gone), with its text; the wizard shows it above the
   * step it reads next.
   */
  onStale: (message: string) => void;
}

/** The text of a refused step; `conflictText` explains a 409 `conflict` of this step. */
function useStepFailure() {
  const { t, i18n } = useLingui();
  return (error: unknown, conflictText?: string): string => {
    if (isApiError(error, "setup_step_done")) {
      return t`This step was already completed, for example in another browser window. The setup continues with the next open step.`;
    }
    if (isApiError(error, "token_invalid")) {
      return t`The setup session ended. Enter the setup code again to continue.`;
    }
    if (isApiError(error, "conflict") && conflictText !== undefined) return conflictText;
    if (isApiError(error, "conflict")) {
      return t`The steps before this one must be done first. The setup shows the next open step.`;
    }
    return failureText(i18n, error, t`Check your connection and try again.`);
  };
}

/** Whether the refusal means the shown state is stale and must be read again. */
function staleRefusal(error: unknown): boolean {
  return (
    isApiError(error, "setup_step_done") ||
    isApiError(error, "token_invalid") ||
    isApiError(error, "setup_completed")
  );
}

/** Submits one step; keeps the pending and failure state of the step's form. */
function useStepAction(props: StepProps) {
  const failureFor = useStepFailure();
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  async function run(
    body: SetupStepUpdate,
    {
      conflictText,
      onError,
    }: { conflictText?: string; onError?: (error: unknown) => boolean } = {},
  ) {
    if (pending) return;
    setPending(true);
    setFailure(undefined);
    try {
      props.onDone(await updateSetupStep(props.step, body));
    } catch (error) {
      if (onError?.(error) === true) return;
      const text = failureFor(error, conflictText);
      if (staleRefusal(error)) props.onStale(text);
      else setFailure(text);
    } finally {
      setPending(false);
    }
  }
  return { pending, failure, run };
}

function Failure({ text }: { text: string | undefined }) {
  if (text === undefined) return null;
  return (
    <p role="alert" className="text-sm break-words text-destructive" data-step-failure>
      {text}
    </p>
  );
}

/** "Skip for now" of an optional step, with what skipping means. */
function SkipButton({
  required,
  pending,
  onSkip,
}: {
  required: boolean;
  pending: boolean;
  onSkip: () => void;
}) {
  if (required) return null;
  return (
    <Button
      size="wrap"
      type="button"
      variant="outline"
      aria-busy={pending}
      aria-disabled={pending}
      onClick={onSkip}
    >
      <Trans>Skip for now</Trans>
    </Button>
  );
}

function Command({ children }: { children: string }) {
  return (
    <pre
      translate="no"
      className="max-w-full overflow-x-auto rounded-md border bg-muted px-3 py-2 font-mono text-sm wrap-anywhere whitespace-pre-wrap"
    >
      {children}
    </pre>
  );
}

/** A link into the admin area that opens next to the wizard (the wizard stays where it is). */
function AdminLink({ to, children }: { to: string; children: ReactNode }) {
  return (
    <a
      href={to}
      target="_blank"
      rel="noopener"
      className="inline-flex min-h-6 items-center gap-1.5 self-start text-sm font-medium text-primary underline-offset-3 hover:underline"
    >
      {children}
      <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">
        <Trans>(opens in a new tab)</Trans>
      </span>
    </a>
  );
}

export function LanguageStep(props: StepProps) {
  const { t, i18n } = useLingui();
  const id = useId();
  const action = useStepAction(props);
  const [language, setLanguage] = useState<Locale>(isLocale(i18n.locale) ? i18n.locale : "en");
  return (
    <form
      className="flex min-w-0 flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault();
        void action.run({ action: "complete", language });
      }}
    >
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={id}>{t`Default language for every user`}</Label>
        <select
          id={id}
          name="language"
          value={language}
          className={`${selectClass} max-w-sm`}
          onChange={(event) => {
            const next = event.currentTarget.value;
            if (!isLocale(next)) return;
            setLanguage(next);
            // The wizard itself follows the choice right away.
            void activateLocale(next).catch(() => undefined);
          }}
        >
          {Object.keys(LOCALES).map((code) => (
            <option key={code} value={code} lang={code}>
              {languageLabel(i18n, code)}
            </option>
          ))}
        </select>
      </div>
      <p className="text-sm text-muted-foreground">
        <Trans>Every user can choose their own language later.</Trans>
      </p>
      <Failure text={action.failure} />
      <Button
        type="submit"
        className="self-start"
        aria-busy={action.pending}
        aria-disabled={action.pending}
      >
        {action.pending ? t`Saving…` : t`Continue`}
      </Button>
    </form>
  );
}

const DOMAIN =
  /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$/;

export function InstanceStep({
  onHandover,
  ...props
}: StepProps & { onHandover: (url: URL) => void }) {
  const { t } = useLingui();
  const formId = useId();
  const [name, setName] = useState("Halvo");
  const [domain, setDomain] = useState("");
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const submittedHost = useRef("");
  const action = useStepAction({
    ...props,
    onDone: (state) => {
      const target = handoverTarget(state.handover_url, submittedHost.current);
      // The URL with its token goes only to the browser's address; the cached
      // state never holds it (T-B07), also when the URL is not followed.
      if (target !== undefined) onHandover(target);
      else props.onDone(withoutHandoverUrl(state));
    },
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (action.pending) return;
    const local = new Map<string, string>();
    const trimmed = name.trim();
    const host = domain.trim().toLowerCase();
    if (trimmed === "" || [...trimmed].length > 64) {
      local.set("/name", t`Enter a name of 1 to 64 characters.`);
    }
    if (host !== "" && !DOMAIN.test(host)) {
      local.set(
        "/domain",
        t`Enter a domain such as panel.example.com, without https:// or a path.`,
      );
    }
    setErrors(local);
    if (local.size > 0) {
      const first = [...local.keys()][0] ?? "/name";
      document.getElementById(fieldId(formId, first))?.focus();
      return;
    }
    submittedHost.current = host;
    void action.run(
      { action: "complete", name: trimmed, domain: host === "" ? null : host },
      {
        onError: (error) => {
          const mapped = pointerErrors(error, (pointer) =>
            pointer === "/name"
              ? t`The name is not valid.`
              : pointer === "/domain"
                ? t`No certificate could be obtained for this domain. Check that it points to this server and that ports 80 and 443 are reachable, or leave it empty.`
                : undefined,
          );
          if (mapped.errors.size === 0) return false;
          setErrors(mapped.errors);
          return !mapped.unmapped;
        },
      },
    );
  }

  return (
    <FieldErrorsContext value={{ formId, errors }}>
      <form noValidate className="flex min-w-0 flex-col gap-4" onSubmit={submit}>
        <TextField
          pointer="/name"
          label={t`Name of this panel`}
          hint={t`Shown in the browser tab and in mails.`}
          value={name}
          onChange={setName}
          maxLength={64}
        />
        <TextField
          pointer="/domain"
          label={t`Domain (optional)`}
          hint={t`With a domain, Halvo gets a certificate from Let's Encrypt and the setup continues at that address. Without one, the self-signed certificate stays.`}
          value={domain}
          onChange={setDomain}
          inputMode="url"
          mono
          maxLength={253}
          placeholder="panel.example.com"
        />
        <Failure text={action.failure} />
        <Button
          type="submit"
          className="self-start"
          aria-busy={action.pending}
          aria-disabled={action.pending}
        >
          {action.pending ? t`Saving…` : t`Continue`}
        </Button>
      </form>
    </FieldErrorsContext>
  );
}

const USERNAME = /^[a-z0-9][a-z0-9_.-]{2,31}$/;

export function AdminStep(props: StepProps) {
  const { t } = useLingui();
  const id = useId();
  const validatePassword = useValidateNewPassword();
  const [username, setUsername] = useState("");
  const [email, setEmail] = useState("");
  const [errors, setErrors] = useState<{ username?: string; email?: string } & NewPasswordErrors>(
    {},
  );
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmRef = useRef<HTMLInputElement>(null);
  const action = useStepAction(props);

  function submit(event: FormEvent) {
    event.preventDefault();
    if (action.pending) return;
    // S-13: the password is read from the input once and never kept in state.
    const password = passwordRef.current?.value ?? "";
    const confirm = confirmRef.current?.value ?? "";
    const next: typeof errors = { ...validatePassword(password, confirm) };
    if (!USERNAME.test(username.trim())) {
      next.username = t`Use 3 to 32 lowercase letters, digits, dots, hyphens or underscores, starting with a letter or digit.`;
    }
    if (!/^[^\s@]+@[^\s@]+$/.test(email.trim())) next.email = t`Enter a valid email address.`;
    setErrors(next);
    if (next.username !== undefined) {
      document.getElementById(`${id}-username`)?.focus();
      return;
    }
    if (next.email !== undefined) {
      document.getElementById(`${id}-email`)?.focus();
      return;
    }
    if (next.password !== undefined) {
      passwordRef.current?.focus();
      return;
    }
    if (next.confirm !== undefined) {
      confirmRef.current?.focus();
      return;
    }
    void action.run(
      { action: "complete", username: username.trim(), email: email.trim(), password },
      {
        onError: (error) => {
          if (!(error instanceof ApiError) || error.fieldErrors.length === 0) return false;
          const mapped: typeof errors = {};
          for (const field of error.fieldErrors) {
            if (field.pointer === "/username") {
              mapped.username =
                field.code === "taken" ? t`This username is taken.` : t`The username is not valid.`;
            }
            if (field.pointer === "/email") mapped.email = t`The email address is not valid.`;
            if (field.pointer === "/password") {
              mapped.password = t`The panel did not accept this password. Choose a longer one.`;
            }
          }
          setErrors(mapped);
          return Object.keys(mapped).length > 0;
        },
      },
    );
  }

  const field = (
    key: "username" | "email",
    label: string,
    value: string,
    onChange: (value: string) => void,
    extra: { type?: string; autoComplete: string },
  ) => {
    const error = errors[key];
    return (
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-${key}`}>{label}</Label>
        <Input
          id={`${id}-${key}`}
          type={extra.type ?? "text"}
          autoComplete={extra.autoComplete}
          spellCheck={false}
          className="h-10"
          value={value}
          onChange={(event) => onChange(event.currentTarget.value)}
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? `${id}-${key}-error` : undefined}
        />
        {error !== undefined && (
          <p id={`${id}-${key}-error`} className="text-sm text-destructive">
            {error}
          </p>
        )}
      </div>
    );
  };

  return (
    <form noValidate className="flex min-w-0 flex-col gap-4" onSubmit={submit}>
      <p className="text-sm text-muted-foreground">
        <Trans>
          This account becomes the root admin. After this step you sign in with it; if sign-in needs
          a second factor, you set it up right then.
        </Trans>
      </p>
      {field("username", t`Username`, username, setUsername, { autoComplete: "username" })}
      {field("email", t`Email address`, email, setEmail, { type: "email", autoComplete: "email" })}
      <NewPasswordFields errors={errors} passwordRef={passwordRef} confirmRef={confirmRef} />
      <Failure text={action.failure} />
      <Button
        type="submit"
        className="self-start"
        aria-busy={action.pending}
        aria-disabled={action.pending}
      >
        {action.pending ? t`Creating the account…` : t`Create the admin account`}
      </Button>
    </form>
  );
}

/**
 * Steps that need the admin's normal session (D45(8)): without one the
 * operator signs in through the normal login (and its first-factor setup)
 * and comes back here.
 */
function SignInGate({ children }: { children: ReactNode }) {
  const { t } = useLingui();
  const auth = useQuery(authStateQueryOptions);
  if (auth.isPending) {
    return (
      <p role="status" className="text-sm text-muted-foreground">
        {t`Checking the sign-in…`}
      </p>
    );
  }
  const state = auth.data?.state;
  if (state === "authenticated") return <>{children}</>;
  const to =
    state === "mfa_setup_required"
      ? "/login/setup"
      : state === "mfa_pending"
        ? "/login/mfa"
        : "/login";
  return (
    <div className="flex min-w-0 flex-col gap-3" data-gate="sign-in">
      <p className="text-sm">
        {state === "mfa_setup_required" ? (
          <Trans>
            Set up a second factor for the admin account first. The setup continues here afterwards.
          </Trans>
        ) : state === "mfa_pending" ? (
          <Trans>
            Finish signing in with your second factor. The setup continues here afterwards.
          </Trans>
        ) : (
          <Trans>
            Sign in with the admin account you just created. The setup continues here afterwards.
          </Trans>
        )}
      </p>
      <Link
        to={to}
        search={{ next: "/setup" }}
        className="inline-flex h-10 items-center self-start rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground hover:bg-primary/90"
      >
        {state === "mfa_setup_required"
          ? t`Set up the second factor`
          : state === "mfa_pending"
            ? t`Continue signing in`
            : t`Sign in`}
      </Link>
    </div>
  );
}

/** Mark a step done in the admin area as complete, or skip it. */
function MarkStep({
  props,
  doneLabel,
  skipWarning,
}: {
  props: StepProps;
  doneLabel: string;
  skipWarning?: ReactNode;
}) {
  const { t } = useLingui();
  const action = useStepAction(props);
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {skipWarning !== undefined && !props.required && (
        <p className="text-sm break-words text-muted-foreground">{skipWarning}</p>
      )}
      <Failure text={action.failure} />
      <div className="flex flex-wrap gap-2">
        <Button
          size="wrap"
          aria-busy={action.pending}
          aria-disabled={action.pending}
          onClick={() => void action.run({ action: "complete" })}
        >
          {action.pending ? t`Saving…` : doneLabel}
        </Button>
        <SkipButton
          required={props.required}
          pending={action.pending}
          onSkip={() => void action.run({ action: "skip" })}
        />
      </div>
    </div>
  );
}

export function MailStep(props: StepProps) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm">
        <Trans>
          Halvo sends password resets, account invitations and notifications by mail. Enter your
          mail server in the mail settings and send a test mail there.
        </Trans>
      </p>
      <SignInGate>
        <AdminLink to="/admin/settings/mail">
          <Trans>Open the mail settings</Trans>
        </AdminLink>
        <div className="flex min-w-0 flex-col gap-2">
          <h3 className="text-sm font-medium">
            <Trans>Delivery status</Trans>
          </h3>
          <MailDeliveryStatusSection bare />
        </div>
        <MarkStep
          props={props}
          doneLabel={t`The mail server is set up`}
          skipWarning={
            <Trans>Without a mail server nobody can reset a forgotten password by mail.</Trans>
          }
        />
      </SignInGate>
    </div>
  );
}

/** D33: a terminal command, then the operator's confirmation; nothing secret crosses HTTP. */
function TerminalStep({
  props,
  command,
  explanation,
  confirmation,
  notYet,
  skipWarning,
}: {
  props: StepProps;
  command: string;
  explanation: ReactNode;
  confirmation: string;
  notYet: string;
  skipWarning: ReactNode;
}) {
  const { t } = useLingui();
  const id = useId();
  const [confirmed, setConfirmed] = useState(false);
  const [missing, setMissing] = useState(false);
  const action = useStepAction(props);
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm">{explanation}</p>
      <div className="flex min-w-0 flex-col gap-2">
        <p className="text-sm font-medium">
          <Trans>Run on the server, in a terminal:</Trans>
        </p>
        <Command>{command}</Command>
      </div>
      <Alert>
        <KeyRoundIcon aria-hidden="true" />
        <AlertDescription className="break-words">
          <Trans>
            The secret is shown or written only on the server. It never passes through this browser,
            so this page cannot show it again.
          </Trans>
        </AlertDescription>
      </Alert>
      <div className="flex min-w-0 flex-col gap-1">
        <div className="flex items-start gap-2">
          <input
            id={id}
            type="checkbox"
            className={`${checkboxClass} mt-0.5`}
            checked={confirmed}
            onChange={(event) => {
              setConfirmed(event.currentTarget.checked);
              setMissing(false);
            }}
            aria-invalid={missing}
            aria-describedby={missing ? `${id}-error` : undefined}
          />
          <Label htmlFor={id} className="leading-snug">
            {confirmation}
          </Label>
        </div>
        {missing && (
          <p id={`${id}-error`} className="text-sm text-destructive">
            <Trans>Confirm this first.</Trans>
          </p>
        )}
      </div>
      {!props.required && (
        <p className="flex items-start gap-2 text-sm break-words text-muted-foreground">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>{skipWarning}</span>
        </p>
      )}
      <Failure text={action.failure} />
      <div className="flex flex-wrap gap-2">
        <Button
          size="wrap"
          aria-busy={action.pending}
          aria-disabled={action.pending}
          onClick={() => {
            if (action.pending) return;
            if (!confirmed) {
              setMissing(true);
              document.getElementById(id)?.focus();
              return;
            }
            void action.run({ action: "complete" }, { conflictText: notYet });
          }}
        >
          {action.pending ? t`Checking…` : t`Confirm and continue`}
        </Button>
        <SkipButton
          required={props.required}
          pending={action.pending}
          onSkip={() => void action.run({ action: "skip" })}
        />
      </div>
    </div>
  );
}

export function RecoveryStep(props: StepProps) {
  const { t } = useLingui();
  return (
    <TerminalStep
      props={props}
      command="sudo halvo recovery init"
      explanation={
        <Trans>
          The recovery words restore encrypted backups if the master key is ever lost. The command
          shows them once; write them down and keep them offline. It then asks for three of the
          words to check them.
        </Trans>
      }
      confirmation={t`I have written down the recovery words and stored them safely.`}
      notYet={t`Halvo has no recovery key yet. Run the command on the server first, then confirm again.`}
      skipWarning={
        <Trans>
          Without recovery words, encrypted backups cannot be restored if the master key is lost.
          The dashboard keeps reminding you until they are set up.
        </Trans>
      }
    />
  );
}

export function MasterKeyStep(props: StepProps) {
  const { t } = useLingui();
  return (
    <TerminalStep
      props={props}
      command="sudo halvo master-key export --out /root/halvo-master.key"
      explanation={
        <Trans>
          The master key encrypts the secrets Halvo stores. Export it into a file only root can
          read, copy that file to a safe place outside this server and delete it from the server
          afterwards.
        </Trans>
      }
      confirmation={t`I have copied the exported master key to a safe place outside this server.`}
      notYet={t`The master key was not exported yet. Run the command on the server first, then confirm again.`}
      skipWarning={
        <Trans>
          Without a copy of the master key, the stored secrets are lost if this server's disk is
          lost.
        </Trans>
      }
    />
  );
}

export function BackupTargetStep(props: StepProps) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm">
        <Trans>
          Choose where server backups are stored: on the node itself or in S3-compatible storage.
        </Trans>
      </p>
      <SignInGate>
        <AdminLink to="/admin/backups/targets">
          <Trans>Open the backup targets</Trans>
        </AdminLink>
        <MarkStep
          props={props}
          doneLabel={t`A backup target is set up`}
          skipWarning={<Trans>Without a backup target, servers cannot be backed up.</Trans>}
        />
      </SignInGate>
    </div>
  );
}

export function NodeStep(props: StepProps) {
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm break-words">
        <Trans>
          Game servers run on nodes. Here Halvo creates a node for this server and shows the command
          that installs it. The command runs only in a terminal on this server; the browser cannot
          install anything on the server.
        </Trans>
      </p>
      <SignInGate>
        <LocalNode props={props} />
      </SignInGate>
    </div>
  );
}

/**
 * D20(8), audit J-05: creates the node for the panel's own server (name and
 * public URL prefilled from the instance settings), shows its command with
 * --local and completes only once a node has connected.
 */
function LocalNode({ props }: { props: StepProps }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const action = useStepAction(props);
  const nodes = useInfiniteQuery(nodeListQueryOptions);
  const settings = useInstanceSettings(true);
  // The only place the enrollment token is held (never in the query cache).
  const [shown, setShown] = useState<CreatedNode | undefined>(undefined);
  const [connected, setConnected] = useState(false);
  const [issuing, setIssuing] = useState<string | undefined>(undefined);
  const [issueError, setIssueError] = useState<string | undefined>(undefined);

  const list = nodes.data?.pages.flatMap((page) => page.data) ?? [];
  const enrolled = list.filter((node) => node.enrolled_at !== null);
  const online = enrolled.filter((node) => node.status === "online");
  const waiting = list.filter((node) => node.enrolled_at === null);
  const ready = shown !== undefined ? connected : enrolled.length > 0;

  function show(value: CreatedNode) {
    setConnected(false);
    setShown(value);
    void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
  }

  async function issueToken(node: Node) {
    if (issuing !== undefined) return;
    setIssuing(node.id);
    setIssueError(undefined);
    try {
      const enrollment = await unwrap(
        api.POST("/api/application/nodes/{node_id}/enrollment-token", {
          params: { path: { node_id: node.id } },
        }),
      );
      show({ node, enrollment });
    } catch (error) {
      setIssueError(failureText(i18n, error, t`No new command could be issued. Try again.`));
    } finally {
      setIssuing(undefined);
    }
  }

  let body: ReactNode;
  if (shown !== undefined) {
    body = (
      <EnrollmentPanel
        key={`${shown.node.id}:${shown.enrollment.expires_at}`}
        node={shown.node}
        enrollment={shown.enrollment}
        local
        onConnected={() => {
          setConnected(true);
          void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
        }}
      />
    );
  } else if (nodes.isPending || settings.isPending) {
    body = (
      <p role="status" className="text-sm text-muted-foreground">
        {t`Loading the nodes…`}
      </p>
    );
  } else if (nodes.isError) {
    body = (
      <LoadError
        title={<Trans>The nodes could not be loaded</Trans>}
        error={nodes.error}
        onRetry={() => nodes.refetch()}
      />
    );
  } else if (enrolled.length > 0) {
    const names = (online.length > 0 ? online : enrolled).map((node) => node.name).join(", ");
    body = (
      <p className="flex items-start gap-2 text-sm break-words" data-node-state="connected">
        <CheckCircle2Icon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-success" />
        <span>
          {online.length > 0 ? (
            <Trans>A node is connected: {names}.</Trans>
          ) : (
            <Trans>
              A node is set up but not online right now: {names}. You can continue and check it on
              the nodes page later.
            </Trans>
          )}
        </span>
      </p>
    );
  } else if (waiting.length > 0) {
    body = (
      <div className="flex min-w-0 flex-col gap-3" data-node-state="waiting">
        {waiting.map((node) => {
          const name = node.name;
          return (
            <div key={node.id} className="flex min-w-0 flex-col items-start gap-2">
              <p className="text-sm break-words">
                <Trans>
                  The node {name} has not connected yet. Show a new command and run it in a terminal
                  on this server; the old command no longer works.
                </Trans>
              </p>
              <Button
                size="wrap"
                variant="outline"
                aria-busy={issuing === node.id}
                aria-disabled={issuing !== undefined}
                onClick={() => void issueToken(node)}
              >
                <KeyRoundIcon aria-hidden="true" />
                {issuing === node.id ? t`Issuing…` : t`Show the command for ${name}`}
              </Button>
            </div>
          );
        })}
        <Failure text={issueError} />
      </div>
    );
  } else {
    const instanceName = settings.data?.data.find((setting) => setting.key === "app.name");
    const publicUrl = settings.data?.data.find((setting) => setting.key === "app.public_url");
    const nameValue = currentValue(instanceName);
    const urlValue = currentValue(publicUrl);
    const defaultName =
      typeof nameValue === "string" && nameValue.trim() !== "" ? nameValue.trim() : t`Local node`;
    const defaultUrl =
      (typeof urlValue === "string" ? suggestedNodeUrl(urlValue) : "") ||
      suggestedNodeUrl(window.location.origin);
    body = (
      <div className="flex min-w-0 flex-col gap-4" data-node-state="create">
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            The name and the public URL are suggested from this panel's settings. Change them if
            browsers reach this server under another address.
          </Trans>
        </p>
        <CreateNodeForm
          defaultName={defaultName}
          defaultUrl={defaultUrl}
          submitLabel={t`Create the node`}
          local
          panelUrls={panelUrlsFrom(settings.data)}
          onCreated={show}
        />
      </div>
    );
  }

  return (
    <div className="flex min-w-0 flex-col gap-4">
      {body}
      {!props.required && (
        <p className="flex items-start gap-2 text-sm break-words text-muted-foreground">
          <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>
            <Trans>
              Without a node the panel cannot run any game server. If you skip this step, you can
              add a node later in the admin area under Nodes.
            </Trans>
          </span>
        </p>
      )}
      {!ready && (
        <p id={`${id}-wait`} className="text-sm break-words text-muted-foreground">
          <Trans>The setup waits until the node has connected; then you can continue.</Trans>
        </p>
      )}
      <Failure text={action.failure} />
      <div className="flex flex-wrap gap-2">
        <Button
          size="wrap"
          aria-busy={action.pending}
          disabled={!ready}
          aria-disabled={action.pending}
          aria-describedby={ready ? undefined : `${id}-wait`}
          onClick={() =>
            void action.run(
              { action: "complete" },
              {
                conflictText: t`Halvo does not see a connected node yet. Run the command on this server first, then continue.`,
              },
            )
          }
        >
          {action.pending ? t`Saving…` : t`Continue`}
        </Button>
        <SkipButton
          required={props.required}
          pending={action.pending}
          onSkip={() => void action.run({ action: "skip" })}
        />
      </div>
    </div>
  );
}

export function EggsStep(props: StepProps) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <p className="text-sm">
        <Trans>
          Eggs are the templates servers are created from. Import at least the eggs for the servers
          you want to run first; you can import more at any time in the admin area.
        </Trans>
      </p>
      <SignInGate>
        <BundledEggs />
        <IndexEggList canManage previewInNewTab />
        <MarkStep
          props={props}
          doneLabel={t`Continue`}
          skipWarning={<Trans>You can import eggs at any time later.</Trans>}
        />
      </SignInGate>
    </div>
  );
}

export function TerminalOnlyNotice() {
  return (
    <Alert>
      <TriangleAlertIcon aria-hidden="true" />
      <AlertTitle>
        <Trans>Some steps happen on the server</Trans>
      </AlertTitle>
      <AlertDescription>
        <Trans>Keep a terminal on the server open during the setup.</Trans>
      </AlertDescription>
    </Alert>
  );
}
