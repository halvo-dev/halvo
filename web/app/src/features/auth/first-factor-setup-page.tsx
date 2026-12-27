// `/login/setup` (SPEC-0009 D8, D38; AC-15): a second factor is required but
// the user has none (`mfa_setup_required`). The one-time enrollment runs on the
// setup ticket of the pending session; completing it signs the user in and
// shows the recovery codes once.
import { Trans, useLingui } from "@lingui/react/macro";
import { FingerprintIcon, MailIcon, SmartphoneIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { AuthCardPage } from "@/features/auth/auth-card-page";
import { isExpiredStep, stepFailureText } from "@/features/auth/auth-state";
import {
  CodeForm,
  type FormFooter,
  PendingExpiry,
  RecoveryCodesPanel,
  StepButton,
  TotpEnrollment,
} from "@/features/auth/factor-ui";
import { useContinueSignIn } from "@/features/auth/login-page";
import { CancelSignIn, StepEnded, StepGate } from "@/features/auth/mfa-page";
import { createPasskey, passkeysSupported } from "@/features/auth/webauthn";
import { useFocusTarget } from "@/lib/action-focus";
import { api, type RecoveryCodes, type TotpSetup, unwrap } from "@/lib/api";
import { headingFocusClass, useDeferredHeadingFocus, useFocusReturn } from "@/lib/focus";
import { cn } from "@/lib/utils";

type Method = "totp" | "passkey" | "email";

export function FirstFactorSetupPage({ next }: { next: string | undefined }) {
  const { t } = useLingui();
  const title = t`Set up a second factor`;
  const [ended, setEnded] = useState(false);
  // The codes of the completed setup: only in this state, gone with "Continue".
  const [codes, setCodes] = useState<RecoveryCodes | undefined>(undefined);
  const continueSignIn = useContinueSignIn(next);

  if (ended) return <StepEnded title={title} />;
  if (codes !== undefined) {
    return (
      <AuthCardPage title={t`Second factor set up`} crop="fox">
        <RecoveryCodesPanel
          codes={codes}
          doneLabel={t`I have stored the codes, continue`}
          onDone={() => {
            setCodes(undefined);
            void continueSignIn("done");
          }}
        />
      </AuthCardPage>
    );
  }
  return (
    <StepGate
      title={title}
      expected="mfa_setup_required"
      next={next}
      render={(state) => (
        <AuthCardPage
          crop="fox"
          title={title}
          description={
            <Trans>
              This panel requires a second factor for your account. Set one up now to finish signing
              in.
            </Trans>
          }
        >
          <SetupChoice
            pendingExpiresAt={state.pending_expires_at}
            onEnded={() => setEnded(true)}
            onCompleted={setCodes}
          />
        </AuthCardPage>
      )}
    />
  );
}

function SetupChoice({
  pendingExpiresAt,
  onEnded,
  onCompleted,
}: {
  pendingExpiresAt: string | null;
  onEnded: () => void;
  onCompleted: (codes: RecoveryCodes) => void;
}) {
  const { t } = useLingui();
  const [method, setMethod] = useState<Method | undefined>(undefined);
  const [totp, setTotp] = useState<TotpSetup | undefined>(undefined);
  const [emailSent, setEmailSent] = useState(false);
  // WCAG 2.4.3: back from a method, the focus goes to the first choice.
  const choicesRef = useRef<HTMLUListElement>(null);
  const firstChoice = useFocusTarget(() => choicesRef.current?.querySelector("button") ?? null);
  const returnFocus = useFocusReturn();

  /** Runs one setup request; an ended pending session switches to the outcome. */
  async function guard<T>(request: () => Promise<T>): Promise<T | undefined> {
    try {
      return await request();
    } catch (error) {
      if (isExpiredStep(error)) {
        onEnded();
        return undefined;
      }
      throw error;
    }
  }

  async function complete(request: () => Promise<{ recovery_codes: RecoveryCodes }>) {
    const result = await guard(request);
    if (result !== undefined) onCompleted(result.recovery_codes);
  }

  const passkeys = passkeysSupported();
  const back = (
    <Button
      type="button"
      variant="outline"
      onClick={() => {
        setMethod(undefined);
        setTotp(undefined);
        setEmailSent(false);
        returnFocus(firstChoice);
      }}
    >
      <Trans>Choose another method</Trans>
    </Button>
  );

  return (
    <div className="flex min-w-0 flex-col gap-5">
      {method === undefined && (
        // P-12 (TASK-0298): one primary choice, the recommended method (a
        // passkey where the browser supports it, else the authenticator app);
        // the others are outline plates below it.
        <ul ref={choicesRef} aria-label={t`Second factors`} className="flex flex-col gap-3">
          {passkeys && (
            <li className="flex flex-col items-start gap-1.5">
              <Button
                size="wrap"
                type="button"
                className="max-w-full text-start"
                onClick={() => setMethod("passkey")}
              >
                <FingerprintIcon aria-hidden="true" />
                <Trans>Use a passkey</Trans>
              </Button>
              <p className="text-xs text-muted-foreground" data-recommended="passkey">
                <Trans>Recommended: sign in with your fingerprint, face or device PIN.</Trans>
              </p>
            </li>
          )}
          <li>
            <StepButton
              variant={passkeys ? "outline" : "default"}
              icon={<SmartphoneIcon aria-hidden="true" />}
              label={t`Use an authenticator app`}
              pendingLabel={t`Preparing…`}
              onRun={async () => {
                const setup = await guard(() => unwrap(api.POST("/api/client/auth/setup/totp")));
                if (setup === undefined) return;
                setTotp(setup);
                setMethod("totp");
              }}
            />
          </li>
          <li>
            <Button
              size="wrap"
              type="button"
              variant="outline"
              className="max-w-full text-start"
              onClick={() => setMethod("email")}
            >
              <MailIcon aria-hidden="true" />
              <Trans>Receive codes by email</Trans>
            </Button>
          </li>
        </ul>
      )}
      {method === "totp" && totp !== undefined && (
        <SetupStep title={t`Authenticator app`}>
          <TotpEnrollment
            setup={totp}
            onConfirm={(code) =>
              complete(() =>
                unwrap(api.POST("/api/client/auth/setup/totp/confirm", { body: { code } })),
              )
            }
          >
            {back}
          </TotpEnrollment>
        </SetupStep>
      )}
      {method === "passkey" && (
        <SetupStep title={t`Passkey`}>
          <PasskeyNameForm
            submitLabel={t`Create passkey`}
            onSubmit={(name) =>
              complete(async () => {
                const options = await unwrap(api.POST("/api/client/auth/setup/passkey/options"));
                const credential = await createPasskey(options.public_key);
                return unwrap(
                  api.POST("/api/client/auth/setup/passkey", {
                    body: { challenge_id: options.challenge_id, credential, name },
                  }),
                );
              })
            }
          />
          <div>{back}</div>
        </SetupStep>
      )}
      {method === "email" && (
        <SetupStep title={t`Codes by email`}>
          <p className="text-sm break-words">
            <Trans>
              At every sign-in you will receive a code at your email address. This needs a confirmed
              email address and working mail on the panel.
            </Trans>
          </p>
          <StepButton
            variant={emailSent ? "outline" : "default"}
            label={emailSent ? t`Send a new code` : t`Send code by email`}
            pendingLabel={t`Sending…`}
            onRun={async () => {
              const sent = await guard(async () => {
                await unwrap(api.POST("/api/client/auth/setup/email"));
                return true;
              });
              if (sent === true) setEmailSent(true);
            }}
          />
          {emailSent && (
            <CodeForm
              kind="email"
              label={t`8-digit code from the email`}
              submitLabel={t`Activate`}
              pendingLabel={t`Checking…`}
              autoFocus
              onSubmit={(code) =>
                complete(() =>
                  unwrap(api.POST("/api/client/auth/setup/email/confirm", { body: { code } })),
                )
              }
            />
          )}
          <div>{back}</div>
        </SetupStep>
      )}
      <PendingExpiry expiresAt={pendingExpiresAt} />
      <CancelSignIn />
    </div>
  );
}

/**
 * One method's setup, which replaces the list of methods. Its heading takes the
 * focus: the pressed button is gone, and screen readers announce the new step.
 */
function SetupStep({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  const panelRef = useRef<HTMLElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  useDeferredHeadingFocus(headingRef, panelRef);
  return (
    <section ref={panelRef} aria-labelledby={id} className="flex min-w-0 flex-col gap-4">
      <h2
        id={id}
        ref={headingRef}
        tabIndex={-1}
        className={cn("text-section break-words", headingFocusClass)}
      >
        {title}
      </h2>
      {children}
    </section>
  );
}

/** PasskeyRegistration.name: 1 to 64 characters, no U+0000. */
export const PASSKEY_NAME_MAX = 64;

/** The name of a new passkey, then the browser ceremony (`onSubmit` throws to show an error). */
export function PasskeyNameForm({
  submitLabel,
  onSubmit,
  defaultName,
  footer,
  children,
}: {
  submitLabel: string;
  onSubmit: (name: string) => Promise<void>;
  defaultName?: string;
  /** Places the submit button in the footer of a dialog; `children` is not used then. */
  footer?: FormFooter | undefined;
  children?: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const name = String(new FormData(event.currentTarget).get("name") ?? "").trim();
    if (name === "" || [...name].length > PASSKEY_NAME_MAX || name.includes("\u0000")) {
      setError(t`Enter a name of 1 to ${PASSKEY_NAME_MAX} characters.`);
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      await onSubmit(name);
    } catch (failure) {
      setError(stepFailureText(i18n, failure));
    } finally {
      setPending(false);
    }
  }

  const submit = (
    <Button type="submit" aria-disabled={pending} aria-busy={pending}>
      <FingerprintIcon aria-hidden="true" />
      {pending ? t`Waiting for your passkey…` : submitLabel}
    </Button>
  );
  return (
    <form noValidate onSubmit={(event) => void handleSubmit(event)} className="flex flex-col gap-3">
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-name`}>{t`Name of the passkey`}</Label>
        <Input
          ref={inputRef}
          id={`${id}-name`}
          name="name"
          defaultValue={defaultName ?? t`My passkey`}
          maxLength={PASSKEY_NAME_MAX}
          autoComplete="off"
          className="h-10"
          aria-invalid={error !== undefined}
          aria-describedby={`${id}-hint${error !== undefined ? ` ${id}-error` : ""}`}
        />
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          <Trans>For example the device or password manager, so you can tell passkeys apart.</Trans>
        </p>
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
