// Shared pieces of the second step, the first-factor setup, sudo and the
// account security page (SPEC-0009 AC-15). Codes, TOTP secrets and recovery
// codes live only in form elements and component state: never in the query
// cache, storage, a URL or a log (T-B07, S-13).
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, ShieldCheckIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { stepFailureText } from "@/features/auth/auth-state";
import type { RecoveryCodes, TotpSetup } from "@/lib/api";
import { selectContents } from "@/lib/copy";
import { headingFocusClass, useDeferredHeadingFocus } from "@/lib/focus";
import { formatDateTime } from "@/lib/format";
import { cn } from "@/lib/utils";

export type CodeKind = "totp" | "email" | "recovery";

const CODE_PATTERN: Record<CodeKind, RegExp> = {
  totp: /^[0-9]{6}$/,
  email: /^[0-9]{8}$/,
  recovery: /^[A-Za-z2-7]{5}-?[A-Za-z2-7]{5}$/,
};

/** The code as the contract wants it: digits without spaces, recovery codes in lower case. */
export function normalizeCode(kind: CodeKind, raw: string): string {
  const compact = raw.replaceAll(/\s/g, "");
  return kind === "recovery" ? compact.toLowerCase() : compact;
}

export function isValidCode(kind: CodeKind, raw: string): boolean {
  return CODE_PATTERN[kind].test(normalizeCode(kind, raw));
}

/**
 * Draws a dialog's action row around a form's own submit button. The button
 * names its form (`form`), so the row may also lie outside of it (a portal).
 */
export type FormFooter = (submit: ReactNode) => ReactNode;

/**
 * One code input with its own submit button. `onSubmit` throws to show an
 * error; the input is cleared and focused again after a failure.
 */
export function CodeForm({
  kind,
  label,
  hint,
  submitLabel,
  pendingLabel,
  onSubmit,
  autoFocus = false,
  fullWidth = false,
  footer,
  children,
}: {
  kind: CodeKind;
  label: string;
  hint?: ReactNode;
  submitLabel: string;
  pendingLabel: string;
  onSubmit: (code: string) => Promise<void>;
  autoFocus?: boolean;
  /** Input and button span the column, like the password step of the login card. */
  fullWidth?: boolean;
  /** Places the submit button in the footer of a dialog; `children` is not used then. */
  footer?: FormFooter | undefined;
  children?: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  useEffect(() => {
    if (autoFocus) inputRef.current?.focus();
  }, [autoFocus]);

  function invalidText(): string {
    switch (kind) {
      case "totp":
        return t`Enter the 6 digits from your authenticator app.`;
      case "email":
        return t`Enter the 8 digits from the email.`;
      case "recovery":
        return t`Enter a recovery code like abcde-fgh23.`;
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const raw = String(new FormData(event.currentTarget).get("code") ?? "");
    if (!isValidCode(kind, raw)) {
      setError(invalidText());
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      await onSubmit(normalizeCode(kind, raw));
    } catch (failure) {
      setError(stepFailureText(i18n, failure));
      if (inputRef.current !== null) inputRef.current.value = "";
      inputRef.current?.focus();
    } finally {
      setPending(false);
    }
  }

  const describedBy = [hint !== undefined ? `${id}-hint` : "", error ? `${id}-error` : ""]
    .filter(Boolean)
    .join(" ");
  const submit = (
    <Button
      type="submit"
      form={`${id}-form`}
      className={cn(fullWidth && "w-full")}
      aria-disabled={pending}
      aria-busy={pending}
    >
      {pending ? pendingLabel : submitLabel}
    </Button>
  );
  return (
    <form
      id={`${id}-form`}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-w-0 flex-col gap-3"
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-code`}>{label}</Label>
        <Input
          ref={inputRef}
          id={`${id}-code`}
          name="code"
          type="text"
          inputMode={kind === "recovery" ? "text" : "numeric"}
          autoComplete={kind === "recovery" ? "off" : "one-time-code"}
          autoCapitalize="none"
          spellCheck={false}
          maxLength={kind === "recovery" ? 13 : kind === "email" ? 10 : 8}
          className={cn("h-10 font-mono tracking-widest", !fullWidth && "max-w-60")}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy === "" ? undefined : describedBy}
        />
        {hint !== undefined && (
          <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
            {hint}
          </p>
        )}
        {error !== undefined && (
          <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </div>
      {footer !== undefined ? (
        footer(submit)
      ) : (
        <div className="flex flex-wrap gap-2">
          {submit}
          {children}
        </div>
      )}
    </form>
  );
}

/** A button that runs one async step and shows its failure below it. */
export function StepButton({
  label,
  pendingLabel,
  onRun,
  variant = "default",
  icon,
  fullWidth = false,
  footer,
}: {
  label: string;
  pendingLabel: string;
  onRun: () => Promise<void>;
  variant?: "default" | "outline";
  icon?: ReactNode;
  /** Spans the column (the login card's alternative sign-ins). */
  fullWidth?: boolean;
  /** Places the button in the footer of a dialog; the failure then stands above it. */
  footer?: FormFooter | undefined;
}) {
  const { i18n } = useLingui();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  async function run() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    try {
      await onRun();
    } catch (failure) {
      setError(stepFailureText(i18n, failure));
    } finally {
      setPending(false);
    }
  }
  const button = (
    <Button
      size="wrap"
      type="button"
      variant={variant}
      className={cn("max-w-full", footer === undefined && "text-start", fullWidth && "w-full")}
      aria-disabled={pending}
      aria-busy={pending}
      onClick={() => void run()}
    >
      {icon}
      {pending ? pendingLabel : label}
    </Button>
  );
  const failure = error !== undefined && (
    <p role="alert" className="text-sm break-words text-destructive">
      {error}
    </p>
  );
  if (footer !== undefined) {
    return (
      <div className="flex min-w-0 flex-col gap-3">
        {failure}
        {footer(button)}
      </div>
    );
  }
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", fullWidth ? "items-stretch" : "items-start")}>
      {button}
      {failure}
    </div>
  );
}

/**
 * The ten recovery codes, shown once (D3). The heading takes focus so screen
 * readers announce them; "Done" drops them from memory.
 */
export function RecoveryCodesPanel({
  codes,
  onDone,
  doneLabel,
  replaced = false,
}: {
  codes: RecoveryCodes;
  onDone: () => void;
  doneLabel: string;
  /** After a regeneration: the old codes stopped working. */
  replaced?: boolean;
}) {
  const { t } = useLingui();
  const id = useId();
  const panelRef = useRef<HTMLElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const listRef = useRef<HTMLOListElement>(null);
  useDeferredHeadingFocus(headingRef, panelRef);

  return (
    <section
      ref={panelRef}
      aria-labelledby={`${id}-heading`}
      className="flex min-w-0 flex-col gap-4 rounded-xl border border-warning-solid/50 bg-warning-soft p-4"
      data-recovery-codes=""
    >
      <h2
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("flex items-center gap-2 text-lg font-semibold", headingFocusClass)}
      >
        <ShieldCheckIcon aria-hidden="true" className="size-5 shrink-0" />
        {t`Your recovery codes`}
      </h2>
      <p className="text-sm break-words">
        {replaced ? (
          <Trans>
            Your old recovery codes no longer work. Store these new codes in a safe place now; they
            are shown only this once. Each code works one time if you cannot use your second factor.
          </Trans>
        ) : (
          <Trans>
            Store these codes in a safe place now; they are shown only this once. Each code works
            one time if you cannot use your second factor.
          </Trans>
        )}
      </p>
      <ol
        ref={listRef}
        aria-label={t`Recovery codes`}
        translate="no"
        className="grid grid-cols-1 gap-x-6 gap-y-1 font-mono text-base min-[360px]:grid-cols-2"
      >
        {codes.codes.map((code) => (
          <li key={code} className="tabular-nums">
            {code}
          </li>
        ))}
      </ol>
      <div className="flex flex-wrap items-center gap-2">
        <CopyButton value={codes.codes.join("\n")} onFailed={() => selectContents(listRef.current)}>
          <Trans>Copy codes</Trans>
        </CopyButton>
      </div>
      <Button
        size="wrap"
        type="button"
        className="max-w-full self-start text-start"
        onClick={onDone}
      >
        {doneLabel}
      </Button>
    </section>
  );
}

/** The secret in groups of four characters, easier to type by hand. */
export function groupSecret(secret: string): string {
  return secret.replaceAll(/(.{4})(?=.)/g, "$1 ");
}

/**
 * TOTP enrollment (D2, D36): the panel-rendered QR code, the secret for manual
 * entry and the code that activates the factor.
 */
export function TotpEnrollment({
  setup,
  onConfirm,
  footer,
  children,
}: {
  setup: TotpSetup;
  onConfirm: (code: string) => Promise<void>;
  footer?: FormFooter | undefined;
  children?: ReactNode;
}) {
  const { t } = useLingui();
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <ol className="flex list-decimal flex-col gap-1 ps-5 text-sm break-words">
        <li>
          <Trans>Open an authenticator app on your phone, for example a password manager.</Trans>
        </li>
        <li>
          <Trans>Scan the QR code or enter the key by hand.</Trans>
        </li>
        <li>
          <Trans>Enter the 6-digit code the app shows.</Trans>
        </li>
      </ol>
      <img
        src={`data:image/png;base64,${setup.qr_png}`}
        alt={t`QR code for your authenticator app`}
        width={192}
        height={192}
        className="size-48 rounded-md bg-white p-2 [image-rendering:pixelated]"
      />
      <div className="flex min-w-0 flex-col gap-1">
        <p className="text-sm font-medium">
          <Trans>Key for manual entry</Trans>
        </p>
        <p translate="no" className="font-mono text-sm break-all select-all">
          {groupSecret(setup.secret)}
        </p>
        {/* Only an otpauth: URI becomes a link (defence in depth; the panel sends it). */}
        {setup.otpauth_uri.startsWith("otpauth://") && (
          <a
            href={setup.otpauth_uri}
            className="inline-flex min-h-6 items-center self-start text-sm font-medium text-primary underline-offset-3 hover:underline"
          >
            <Trans>Open in an authenticator app on this device</Trans>
          </a>
        )}
      </div>
      <CodeForm
        kind="totp"
        label={t`Code from the app`}
        submitLabel={t`Activate`}
        pendingLabel={t`Checking…`}
        onSubmit={onConfirm}
        footer={footer}
      >
        {children}
      </CodeForm>
    </div>
  );
}

/** "This step expires at …" for a pending session (D38). */
export function PendingExpiry({ expiresAt }: { expiresAt: string | null }) {
  const { i18n } = useLingui();
  if (expiresAt === null) return null;
  const time = formatDateTime(expiresAt, i18n.locale);
  return (
    <p className="text-sm break-words text-muted-foreground">
      <Trans>For your security this step ends at {time}. After that, sign in again.</Trans>
    </p>
  );
}

/** A failure alert with an optional action. */
export function FailureAlert({ title, children }: { title?: string; children: ReactNode }) {
  return (
    <Alert variant="destructive">
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription className="flex flex-col items-start gap-2 break-words">
        {title !== undefined && <p className="font-medium">{title}</p>}
        {children}
      </AlertDescription>
    </Alert>
  );
}
