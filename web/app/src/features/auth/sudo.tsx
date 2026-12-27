// Sudo mode (SPEC-0009 D9, D64; AC-15 "sudo dialog"): sensitive account
// changes need a re-confirmation within the last 15 minutes. `ensure()` checks
// the session's sudo expiry and, if needed, asks once in a dialog before a
// flow opens its own dialog; `run(action)` retries an action once after a
// `sudo_required` answer. Every method the account has is offered: password,
// TOTP, recovery code, passkey, an emailed code or a linked identity provider.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FingerprintIcon, LogInIcon } from "lucide-react";
import {
  createContext,
  type FormEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { LoadError } from "@/components/load-error";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import {
  accountQueryOptions,
  identitiesQueryOptions,
  mfaStatusQueryOptions,
} from "@/features/account/account-queries";
import { authStateQueryKey, stepFailureText } from "@/features/auth/auth-state";
import { CodeForm, type FormFooter, StepButton } from "@/features/auth/factor-ui";
import { getPasskeyAssertion, passkeysSupported } from "@/features/auth/webauthn";
import { checkboxClass } from "@/features/eggs/form-fields";
import { api, type Identity, isApiError, type Schemas, unwrap } from "@/lib/api";

/** A sudo window that ends within this margin is renewed before a flow starts. */
const SUDO_MARGIN_MS = 60_000;

/** The user closed the sudo dialog: the action was not run. */
export class SudoCancelled extends Error {
  constructor() {
    super("Sudo confirmation was cancelled");
    this.name = "SudoCancelled";
  }
}

interface SudoApi {
  /**
   * True when the session is in sudo mode (asking for it if needed), false if
   * cancelled. The panel's `sudo_until` is compared with the panel's clock
   * (the probe's `Date` header), never with the browser's.
   */
  ensure: () => Promise<boolean>;
  /** Runs `action`; after a `sudo_required` answer asks for sudo and runs it once more. */
  run: <T>(action: () => Promise<T>) => Promise<T>;
  /**
   * For an action inside an open dialog: after a `sudo_required` answer (the
   * window ended meanwhile) the dialog is hidden while the sudo dialog asks,
   * shown again and the action runs once more. Cancelling closes the dialog
   * and resolves `undefined`.
   */
  retryInDialog: <T>(
    action: () => Promise<T>,
    dialog: { setHidden: (hidden: boolean) => void; close: () => void },
  ) => Promise<T | undefined>;
}

const SudoContext = createContext<SudoApi | undefined>(undefined);

export function useSudo(): SudoApi {
  const value = useContext(SudoContext);
  if (value === undefined) throw new Error("useSudo outside SudoProvider");
  return value;
}

export function SudoProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const waiting = useRef<((confirmed: boolean) => void)[]>([]);

  const ask = useCallback(
    () =>
      new Promise<boolean>((resolve) => {
        waiting.current.push(resolve);
        setOpen(true);
      }),
    [],
  );

  const finish = useCallback(
    (confirmed: boolean) => {
      setOpen(false);
      if (confirmed) void queryClient.invalidateQueries({ queryKey: authStateQueryKey });
      const resolvers = waiting.current;
      waiting.current = [];
      for (const resolve of resolvers) resolve(confirmed);
    },
    [queryClient],
  );

  const ensure = useCallback(async () => {
    try {
      const result = await api.GET("/api/client/auth/state");
      const probe = result.data;
      const serverNow = Date.parse(result.response.headers.get("Date") ?? "");
      if (
        probe !== undefined &&
        probe.state === "authenticated" &&
        probe.sudo_until !== null &&
        // Without the panel's clock the window is unknown: ask (F2, no client clock).
        !Number.isNaN(serverNow) &&
        Date.parse(probe.sudo_until) - serverNow > SUDO_MARGIN_MS
      ) {
        return true;
      }
    } catch {
      // Unknown state: ask; the panel decides anyway.
    }
    return ask();
  }, [ask]);

  const run = useCallback(
    async <T,>(action: () => Promise<T>): Promise<T> => {
      try {
        return await action();
      } catch (error) {
        if (!isApiError(error, "sudo_required")) throw error;
        if (!(await ask())) throw new SudoCancelled();
        return action();
      }
    },
    [ask],
  );

  const retryInDialog = useCallback(
    async <T,>(
      action: () => Promise<T>,
      dialog: { setHidden: (hidden: boolean) => void; close: () => void },
    ): Promise<T | undefined> => {
      try {
        return await action();
      } catch (error) {
        if (!isApiError(error, "sudo_required")) throw error;
        dialog.setHidden(true);
        const confirmed = await ask();
        dialog.setHidden(false);
        if (!confirmed) {
          dialog.close();
          return undefined;
        }
        return action();
      }
    },
    [ask],
  );

  const value = useMemo(() => ({ ensure, run, retryInDialog }), [ensure, run, retryInDialog]);
  return (
    <SudoContext value={value}>
      {children}
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) finish(false);
        }}
      >
        {open && <SudoDialogContent onConfirmed={() => finish(true)} />}
      </Dialog>
    </SudoContext>
  );
}

type Method =
  | { kind: "password" }
  | { kind: "totp" }
  | { kind: "recovery" }
  | { kind: "passkey" }
  | { kind: "email" }
  | { kind: "idp"; identity: Identity };

function methodKey(method: Method): string {
  return method.kind === "idp" ? `idp-${method.identity.id}` : method.kind;
}

/** The start of an IdP re-authentication (D64): a top-level navigation to the provider. */
export function sudoOAuthHref(identity: Pick<Identity, "idp_id">): string {
  return `/api/client/auth/sudo/oauth/${encodeURIComponent(identity.idp_id)}/start`;
}

function SudoDialogContent({ onConfirmed }: { onConfirmed: () => void }) {
  const { t } = useLingui();
  const id = useId();
  const account = useQuery(accountQueryOptions);
  const mfa = useQuery(mfaStatusQueryOptions);
  const identities = useQuery(identitiesQueryOptions);
  const [chosen, setChosen] = useState<string | undefined>(undefined);

  const loading = account.isPending || mfa.isPending || identities.isPending;
  const popupRef = useRef<HTMLDivElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const formRef = useRef<HTMLDivElement>(null);
  // The footer's place for the method's own button. Cancel beside it is one
  // element for the whole life of the dialog: a key press or a click that
  // starts on it while the methods load still cancels when it ends.
  const [submitSlot, setSubmitSlot] = useState<HTMLElement | null>(null);
  const failed = account.isError || mfa.isError;
  const methods: Method[] = [];
  if (account.data?.has_password) methods.push({ kind: "password" });
  if (mfa.data?.factors.includes("totp")) methods.push({ kind: "totp" });
  if ((mfa.data?.passkeys ?? 0) > 0 && passkeysSupported()) methods.push({ kind: "passkey" });
  if ((mfa.data?.recovery_codes_remaining ?? 0) > 0) methods.push({ kind: "recovery" });
  if (account.data?.email_verified) methods.push({ kind: "email" });
  for (const identity of identities.data?.data ?? []) methods.push({ kind: "idp", identity });
  const method = methods.find((candidate) => methodKey(candidate) === chosen) ?? methods[0];

  // The focus starts where the user answers: the field of the first method, or
  // its button when it has none (passkey, code by email, provider). It is never
  // the choice of methods, so a password can be typed at once on every page.
  const answer = useCallback(
    () =>
      formRef.current?.querySelector<HTMLElement>("input:not([type=radio])") ??
      submitSlot?.querySelector<HTMLElement>("button, a"),
    [submitSlot],
  );
  // While the methods load, that is Cancel. The answer takes the focus over,
  // but only while the user has not touched the dialog: a key press that began
  // on Cancel has to end there, and a focus moved elsewhere (a screen reader
  // presses no key) stays.
  const [openedLoading] = useState(loading);
  const touched = useRef(false);
  const ready = !loading && !failed && method !== undefined;
  useEffect(() => {
    const popup = popupRef.current;
    if (!ready || !openedLoading || popup === null) return;
    const takeOver = () => {
      if (!touched.current && document.activeElement === cancelRef.current) answer()?.focus();
    };
    if (popup.contains(document.activeElement)) {
      takeOver();
      return;
    }
    // The methods were faster than the dialog, which puts its first focus on
    // Cancel only in the next frame.
    popup.addEventListener("focusin", takeOver, { once: true });
    return () => popup.removeEventListener("focusin", takeOver);
  }, [ready, openedLoading, answer]);

  function label(candidate: Method): string {
    switch (candidate.kind) {
      case "password":
        return t`Password`;
      case "totp":
        return t`Code from your authenticator app`;
      case "recovery":
        return t`Recovery code`;
      case "passkey":
        return t`Passkey`;
      case "email":
        return t`Code by email`;
      case "idp":
        return t`Sign in again with ${candidate.identity.idp_name}`;
    }
  }

  async function enter(body: SudoBody) {
    await enterSudo(body);
    onConfirmed();
  }

  return (
    <DialogContent
      size="sm"
      ref={popupRef}
      initialFocus={() => answer() ?? true}
      onKeyDownCapture={() => {
        touched.current = true;
      }}
      onPointerDownCapture={() => {
        touched.current = true;
      }}
    >
      <DialogTitle>
        <Trans>Confirm it is you</Trans>
      </DialogTitle>
      <DialogDescription>
        <Trans>
          This step needs a fresh confirmation of your identity. It stays valid for 15 minutes.
        </Trans>
      </DialogDescription>
      {loading ? (
        <div aria-busy="true" className="flex flex-col gap-3">
          <p role="status" className="sr-only">
            {t`Loading your sign-in methods…`}
          </p>
          <Skeleton className="h-10 w-full" />
        </div>
      ) : failed ? (
        <LoadError
          compact
          title={t`Your sign-in methods could not be loaded.`}
          error={account.error ?? mfa.error}
          fallback={t`Your sign-in methods could not be loaded.`}
          onRetry={() => {
            void account.refetch();
            void mfa.refetch();
            void identities.refetch();
          }}
        />
      ) : method === undefined ? (
        <p role="alert" className="text-sm break-words">
          <Trans>
            Your account has no method to confirm it is you. Ask an administrator for help.
          </Trans>
        </p>
      ) : (
        <div ref={formRef} className="flex min-w-0 flex-col gap-4">
          {methods.length > 1 && (
            <fieldset className="flex min-w-0 flex-col gap-2">
              <legend className="mb-1 text-sm font-medium">
                <Trans>Confirm with</Trans>
              </legend>
              {methods.map((candidate) => (
                <label
                  key={methodKey(candidate)}
                  htmlFor={`${id}-${methodKey(candidate)}`}
                  className="flex min-h-6 w-fit cursor-pointer items-center gap-2 text-sm leading-snug break-words"
                >
                  <input
                    id={`${id}-${methodKey(candidate)}`}
                    type="radio"
                    name="sudo-method"
                    className={checkboxClass}
                    checked={methodKey(candidate) === methodKey(method)}
                    onChange={() => setChosen(methodKey(candidate))}
                  />
                  {label(candidate)}
                </label>
              ))}
            </fieldset>
          )}
          <SudoMethodForm
            key={methodKey(method)}
            method={method}
            alternatives={methods.length > 1}
            footer={(submit) => submitSlot !== null && createPortal(submit, submitSlot)}
            onEnter={enter}
            onConfirmed={onConfirmed}
          />
        </div>
      )}
      <DialogFooter>
        <DialogClose ref={cancelRef} render={<Button type="button" variant="outline" />}>
          <Trans>Cancel</Trans>
        </DialogClose>
        <div ref={setSubmitSlot} className="contents" />
      </DialogFooter>
    </DialogContent>
  );
}

type SudoBody = Schemas["SudoRequest"];

async function enterSudo(body: SudoBody): Promise<void> {
  await unwrap(api.POST("/api/client/auth/sudo", { body }));
}

function SudoMethodForm({
  method,
  alternatives,
  footer,
  onEnter,
  onConfirmed,
}: {
  method: Method;
  /** The account has other sudo methods than this one (D92 hint). */
  alternatives: boolean;
  /** Puts the method's own button into the dialog's one footer, next to Cancel. */
  footer: FormFooter;
  onEnter: (body: SudoBody) => Promise<void>;
  onConfirmed: () => void;
}) {
  const { t } = useLingui();
  const [emailSent, setEmailSent] = useState(false);
  switch (method.kind) {
    case "password":
      return <SudoPasswordForm onEnter={onEnter} alternatives={alternatives} footer={footer} />;
    case "totp":
      return (
        <CodeForm
          kind="totp"
          label={t`6-digit code`}
          submitLabel={t`Confirm`}
          pendingLabel={t`Checking…`}
          footer={footer}
          onSubmit={(code) => onEnter({ method: "totp", code })}
        />
      );
    case "recovery":
      return (
        <CodeForm
          kind="recovery"
          label={t`Recovery code`}
          hint={<Trans>The code is used up afterwards.</Trans>}
          submitLabel={t`Confirm`}
          pendingLabel={t`Checking…`}
          footer={footer}
          onSubmit={(code) => onEnter({ method: "recovery_code", code })}
        />
      );
    case "passkey":
      return (
        <StepButton
          icon={<FingerprintIcon aria-hidden="true" />}
          label={t`Use passkey`}
          pendingLabel={t`Waiting for your passkey…`}
          footer={footer}
          onRun={async () => {
            const options = await unwrap(api.POST("/api/client/auth/sudo/passkey/options"));
            const credential = await getPasskeyAssertion(options.public_key);
            await onEnter({ method: "passkey", challenge_id: options.challenge_id, credential });
          }}
        />
      );
    case "email":
      return (
        <div className="flex min-w-0 flex-col gap-3">
          <StepButton
            variant={emailSent ? "outline" : "default"}
            label={emailSent ? t`Send a new code` : t`Send code by email`}
            pendingLabel={t`Sending…`}
            footer={emailSent ? undefined : footer}
            onRun={async () => {
              await unwrap(api.POST("/api/client/auth/sudo/email/request"));
              setEmailSent(true);
            }}
          />
          {emailSent && (
            <CodeForm
              kind="email"
              label={t`8-digit code from the email`}
              submitLabel={t`Confirm`}
              pendingLabel={t`Checking…`}
              autoFocus
              footer={footer}
              onSubmit={async (code) => {
                await unwrap(api.POST("/api/client/auth/sudo/email/verify", { body: { code } }));
                onConfirmed();
              }}
            />
          )}
        </div>
      );
    case "idp": {
      const name = method.identity.idp_name;
      return (
        <div className="flex min-w-0 flex-col gap-3">
          <p className="text-sm break-words">
            <Trans>
              You leave this page to sign in at {name}; afterwards Halvo opens your security
              settings. Go back to the page where you started and start the change again. The
              confirmation stays valid for 15 minutes.
            </Trans>
          </p>
          {footer(
            <a
              href={sudoOAuthHref(method.identity)}
              className={buttonVariants({ size: "wrap", className: "max-w-full" })}
            >
              <LogInIcon aria-hidden="true" />
              <span className="min-w-0 break-words">{t`Continue with ${name}`}</span>
            </a>,
          )}
        </div>
      );
    }
  }
}

/** The password lives only in the input and the one request (S-13). */
function SudoPasswordForm({
  onEnter,
  alternatives,
  footer,
}: {
  onEnter: (body: SudoBody) => Promise<void>;
  alternatives: boolean;
  footer: FormFooter;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const password = String(new FormData(event.currentTarget).get("password") ?? "");
    if (password === "") {
      setError(t`Enter your password.`);
      inputRef.current?.focus();
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      await onEnter({ method: "password", password });
    } catch (failure) {
      // D92: with password login off the panel refuses the password as a sudo
      // method (403 mfa_required); the dialog stays open and names the way out.
      setError(
        isApiError(failure, "invalid_credentials")
          ? t`The password is not correct.`
          : isApiError(failure, "mfa_required")
            ? alternatives
              ? t`Confirming with the password is turned off on this panel. Choose another method above.`
              : t`Confirming with the password is turned off on this panel. Set up a second factor or a passkey, or link a sign-in provider, under Account → Security, or ask an administrator for help.`
            : stepFailureText(i18n, failure),
      );
      inputRef.current?.select();
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      id={`${id}-form`}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex flex-col gap-3"
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-password`}>{t`Password`}</Label>
        <Input
          ref={inputRef}
          id={`${id}-password`}
          name="password"
          type="password"
          required
          autoComplete="current-password"
          className="h-10"
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? `${id}-error` : undefined}
        />
        {error !== undefined && (
          <p id={`${id}-error`} role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </div>
      {footer(
        <Button type="submit" form={`${id}-form`} aria-disabled={pending} aria-busy={pending}>
          {pending ? t`Checking…` : t`Confirm`}
        </Button>,
      )}
    </form>
  );
}
