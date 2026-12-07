// `/setup`: the setup wizard (SPEC-0012 AC-08; P-BASE-03; D19, D20, D33,
// D35, D45, D49(3); TASK-0118). Without a setup session the page shows only
// the code form (D19: the state reveals nothing else); with one, the
// resumable steps, each completed or skipped once. A handover token from the
// ACME origin switch (D35) was taken from the fragment by the route and is
// posted before any other request. The setup code, the handover token and
// the admin password never enter storage, the query cache or a log (T-B07,
// S-13).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  CircleCheckIcon,
  CircleDashedIcon,
  CircleIcon,
  LockIcon,
  ShieldAlertIcon,
} from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { ContourBackdrop } from "@/components/illustrations/contour-backdrop";
import { Illustration } from "@/components/illustrations/illustration";
import { ReliefVignette } from "@/components/illustrations/relief-vignette";
import { BrandLockup } from "@/components/layout/brand-mark";
import { ThemeToggle } from "@/components/layout/theme-toggle";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import {
  clearHandoverToken,
  clearQueryTokenRefusal,
  pendingHandoverToken,
  queryTokenRefused,
} from "@/features/setup/setup-handover";
import {
  normalizeSetupCode,
  STEP_LABELS,
  setupCodeValid,
  setupKeys,
  setupStateQueryOptions,
  withoutHandoverUrl,
} from "@/features/setup/setup-model";
import {
  AdminStep,
  BackupTargetStep,
  EggsStep,
  InstanceStep,
  LanguageStep,
  MailStep,
  MasterKeyStep,
  NodeStep,
  RecoveryStep,
  type StepProps,
  TerminalOnlyNotice,
} from "@/features/setup/setup-steps";
import {
  api,
  isApiError,
  type SetupState,
  type SetupStep,
  type SetupStepState,
  unwrap,
} from "@/lib/api";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatDateTime, formatWait } from "@/lib/format";
import { cn } from "@/lib/utils";

/** Widths of the stepper placeholder while the setup loads (one per step row). */
// Unique widths: they are the keys, and duplicate keys left rows behind when
// the code view reused the loading grid (TASK-0298).
const SKELETON_STEPS = ["w-28", "w-20", "w-32", "w-24", "w-26", "w-36", "w-30"] as const;

function SetupFrame({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex min-h-svh flex-col">
      <ContourBackdrop seed="setup" />
      <header className="flex min-h-14 items-center justify-between gap-2 border-b bg-background/92 pr-4 pl-3.5">
        <p className="flex">
          <BrandLockup />
        </p>
        <ThemeToggle />
      </header>
      <main id="main" className="mx-auto flex w-full max-w-4xl min-w-0 flex-col gap-6 p-4 md:p-8">
        <title>{`${title} · ${BRAND_NAME}`}</title>
        <h1 tabIndex={-1} className={cn("text-title break-words", headingFocusClass)}>
          {title}
        </h1>
        {children}
      </main>
    </div>
  );
}

function SimpleCard({
  title,
  description,
  children,
}: {
  title: string;
  description?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <Card className="max-w-xl min-w-0">
      <CardHeader>
        <CardTitle>
          <h2 className="text-section break-words">{title}</h2>
        </CardTitle>
        {description !== undefined && (
          <CardDescription className="break-words">{description}</CardDescription>
        )}
      </CardHeader>
      {children !== undefined && (
        <CardContent className="flex flex-col gap-4">{children}</CardContent>
      )}
    </Card>
  );
}

export function SetupPage() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  // Captured once: the route took the token from the fragment before this render.
  const [handingOver] = useState(() => pendingHandoverToken() !== undefined);
  const [refusedLink, setRefusedLink] = useState(() => queryTokenRefused());
  const handover = useQuery({
    queryKey: setupKeys.handover,
    queryFn: async (): Promise<SetupState> => {
      const token = pendingHandoverToken();
      if (token === undefined) throw new Error("No handover token");
      try {
        return withoutHandoverUrl(
          await unwrap(api.POST("/api/setup/handover", { body: { token } })),
        );
      } finally {
        // Single use, success or not: it is forgotten right away.
        clearHandoverToken();
      }
    },
    enabled: handingOver,
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
    // One request only: the token is gone after it, a refetch would only
    // replace the real reason (token_invalid) with a generic failure.
    refetchOnMount: false,
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
  });
  useEffect(() => {
    if (handover.data !== undefined) queryClient.setQueryData(setupKeys.state, handover.data);
  }, [handover.data, queryClient]);
  useEffect(() => {
    if (refusedLink) clearQueryTokenRefusal();
  }, [refusedLink]);
  const handoverSettled = !handingOver || handover.isSuccess || handover.isError;
  const state = useQuery({ ...setupStateQueryOptions, enabled: handoverSettled });
  // Why the wizard went back to the code form (the setup session ended), kept
  // here because the wizard that received the refusal is gone by then.
  const [staleNotice, setStaleNotice] = useState<string | undefined>(undefined);
  // WCAG 2.4.3: swapping the code form and the wizard is no navigation, so the
  // page moves focus itself to what replaced the focused control.
  const view =
    state.data === undefined
      ? undefined
      : !state.data.initialized
        ? "init"
        : state.data.session
          ? "wizard"
          : "code";
  const lastView = useRef(view);
  const cameFrom = lastView.current;
  useEffect(() => {
    lastView.current = view;
  }, [view]);

  if (!handoverSettled) {
    return (
      <SetupFrame title={t`Set up Halvo`}>
        <p role="status" className="text-sm text-muted-foreground">
          {t`Continuing the setup at this address…`}
        </p>
      </SetupFrame>
    );
  }

  const notices = (
    <>
      <div aria-live="polite">
        {staleNotice !== undefined && (
          <Alert data-notice="setup-stale">
            <ShieldAlertIcon aria-hidden="true" />
            <AlertDescription className="break-words">{staleNotice}</AlertDescription>
          </Alert>
        )}
      </div>
      {refusedLink && (
        <Alert variant="destructive" data-notice="query-token">
          <ShieldAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>This link cannot be used</Trans>
          </AlertTitle>
          <AlertDescription className="flex flex-col items-start gap-2 break-words">
            <p>
              <Trans>
                The link carried its token in a form that could have been recorded on the way. Enter
                the setup code from the terminal instead.
              </Trans>
            </p>
            <Button variant="outline" onClick={() => setRefusedLink(false)}>
              <Trans>Dismiss</Trans>
            </Button>
          </AlertDescription>
        </Alert>
      )}
      {handover.isError && (
        <Alert variant="destructive" data-notice="handover-failed">
          <ShieldAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The setup could not be continued at this address</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">
            {isApiError(handover.error, "token_invalid") ? (
              <Trans>
                The link expired after 60 seconds or was already used. Enter the setup code from the
                terminal to continue.
              </Trans>
            ) : (
              failureText(
                i18n,
                handover.error,
                t`Check your connection and enter the setup code to continue.`,
              )
            )}
          </AlertDescription>
        </Alert>
      )}
    </>
  );

  if (state.isPending) {
    return (
      <SetupFrame title={t`Set up Halvo`}>
        {notices}
        <div
          aria-busy="true"
          className="grid min-w-0 gap-6 md:grid-cols-[minmax(0,14rem)_minmax(0,1fr)]"
        >
          <p role="status" className="sr-only">
            {t`Loading the setup…`}
          </p>
          <div className="hidden flex-col gap-3 px-2 py-1.5 md:flex">
            {SKELETON_STEPS.map((width) => (
              <div key={width} className="flex items-center gap-2.5">
                <Skeleton className="size-4 rounded-full" />
                <Skeleton className={cn("h-4", width)} />
              </div>
            ))}
          </div>
          <div className="flex flex-col gap-4 rounded-xl border bg-panel p-5">
            <Skeleton className="h-5 w-1/3" />
            <Skeleton className="h-4 w-full" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-10 w-32" />
          </div>
        </div>
      </SetupFrame>
    );
  }
  if (state.isError) {
    return (
      <SetupFrame title={t`Set up Halvo`}>
        <SetupError error={state.error} onRetry={() => void state.refetch()} />
      </SetupFrame>
    );
  }
  const data = state.data;
  return (
    <SetupFrame title={t`Set up Halvo`}>
      {notices}
      {!data.initialized ? (
        <NotInitialized onRetry={() => void state.refetch()} />
      ) : !data.session ? (
        // P-12 (TASK-0298): the first screen an operator sees shows the whole
        // way (the steps greyed, the code as the current one) and the hero.
        <div key="code" className="grid min-w-0 gap-6 md:grid-cols-[minmax(0,14rem)_minmax(0,1fr)]">
          <div className="hidden min-w-0 md:block">
            <StepList state={codeOverview(data)} codeCurrent />
          </div>
          <div className="flex min-w-0 flex-col gap-4">
            <Illustration
              name="hero-signin"
              fallback={<ReliefVignette kind="summit" className="w-24 sm:w-28" />}
              // A banner strip, not a 2:1 hero: the code form is the task and
              // stays on the first screen at 1280×800 (density rule 1).
              className="aspect-[4/1] w-full max-w-xl overflow-hidden rounded-xl border object-cover object-[50%_40%]"
            />
            <CodeStepCount total={codeOverview(data).steps.length + 2} />
            <CodeForm
              focusOnMount={cameFrom === "wizard"}
              onStarted={() => setStaleNotice(undefined)}
            />
          </div>
        </div>
      ) : (
        <Wizard state={data} focusOnMount={cameFrom === "code"} onNotice={setStaleNotice} />
      )}
    </SetupFrame>
  );
}

function SetupError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const { t } = useLingui();
  if (isApiError(error, "setup_completed")) {
    return (
      <SimpleCard
        title={t`The setup is complete`}
        description={<Trans>Sign in with the admin account to manage this panel.</Trans>}
      >
        {/* P-12 (TASK-0298): the summit of the finish step, not a bare card. */}
        <Illustration
          name="wizard-done"
          fallback={<ReliefVignette kind="summit" className="w-24 sm:w-28" />}
          className="w-full max-w-xs"
        />
        <Link
          to="/login"
          className={cn(buttonVariants(), "self-start px-4")}
          data-setup="completed"
        >
          <Trans>Sign in</Trans>
        </Link>
      </SimpleCard>
    );
  }
  if (isApiError(error, "forbidden")) {
    return (
      <SimpleCard
        title={t`Open the setup over HTTPS`}
        description={
          <Trans>
            The setup only works over an encrypted connection. Open the address that sudo halvo
            setup code printed; it starts with https://.
          </Trans>
        }
      >
        <span data-setup="https-required" />
      </SimpleCard>
    );
  }
  return (
    <LoadError
      className="max-w-xl"
      title={t`The setup could not be loaded`}
      error={error}
      onRetry={onRetry}
    />
  );
}

function NotInitialized({ onRetry }: { onRetry: () => void }) {
  const { t } = useLingui();
  return (
    <SimpleCard
      title={t`Create a setup code first`}
      description={
        <Trans>
          Run this command on the server. It prints the setup code in the terminal; then check
          again.
        </Trans>
      }
    >
      <pre
        translate="no"
        className="rounded-md border bg-subtle px-3 py-2 font-mono text-sm break-all whitespace-pre-wrap"
        data-setup="not-initialized"
      >
        sudo halvo setup code
      </pre>
      <Button variant="outline" className="self-start" onClick={onRetry}>
        <Trans>Check again</Trans>
      </Button>
    </SimpleCard>
  );
}

/** Step 1 (D19, D20(1), D35): the code from the terminal, traded for a setup session. */
function CodeForm({ focusOnMount, onStarted }: { focusOnMount: boolean; onStarted: () => void }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const focusFirst = useRef(focusOnMount);
  useEffect(() => {
    if (focusFirst.current) inputRef.current?.focus();
  }, []);
  const [error, setError] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    // The code stays in the input element only (S-13); it is read once here.
    const raw = inputRef.current?.value ?? "";
    setFailure(undefined);
    if (!setupCodeValid(raw)) {
      setError(t`Enter the 12 characters of the setup code: letters A to Z and digits 2 to 7.`);
      inputRef.current?.focus();
      return;
    }
    setError(undefined);
    setPending(true);
    try {
      const state = await unwrap(
        api.POST("/api/setup/session", { body: { code: normalizeSetupCode(raw) } }),
      );
      if (inputRef.current !== null) inputRef.current.value = "";
      onStarted();
      queryClient.setQueryData(setupKeys.state, withoutHandoverUrl(state));
    } catch (caught) {
      if (isApiError(caught, "setup_code_invalid")) {
        setError(t`The setup code is not correct. Check it in the terminal and try again.`);
        inputRef.current?.focus();
      } else if (isApiError(caught, "rate_limited")) {
        const wait =
          caught.retryAfterSeconds === undefined
            ? undefined
            : formatWait(caught.retryAfterSeconds, i18n.locale);
        setFailure(
          wait === undefined
            ? t`Too many wrong codes from this address. Wait 15 minutes and try again.`
            : t`Too many wrong codes from this address. Try again in ${wait}.`,
        );
      } else if (
        isApiError(caught, "setup_not_initialized") ||
        isApiError(caught, "setup_completed")
      ) {
        await queryClient.invalidateQueries({ queryKey: setupKeys.state });
      } else {
        setFailure(failureText(i18n, caught, t`Check your connection and try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex max-w-xl min-w-0 flex-col gap-6">
      {/* TASK-0309 (density rule 10): the check itself stays visible; why the
          browser warns sits behind "Why". wrap-anywhere: long German words. */}
      <Callout
        className="wrap-anywhere"
        data-warning="self-signed"
        icon={<LockIcon aria-hidden="true" />}
        title={<Trans>Did your browser warn about the certificate?</Trans>}
        description={
          <Trans>
            Continue only if the fingerprint your browser shows matches the one sudo halvo setup
            code printed in the terminal.
          </Trans>
        }
        detailsLabel={<Trans>Why</Trans>}
        details={
          <p>
            <Trans>
              Without a domain, Halvo starts with a self-signed certificate, so the browser warns
              once. Continue only if the certificate fingerprint your browser shows matches the one
              sudo halvo setup code printed in the terminal. Otherwise someone may be in between: do
              not enter the code.
            </Trans>
          </p>
        }
      />
      <SimpleCard
        title={t`Enter the setup code`}
        description={
          <Trans>
            sudo halvo setup code shows it in the server's terminal. It is valid for 24 hours.
          </Trans>
        }
      >
        <form noValidate className="flex flex-col gap-4" onSubmit={(event) => void submit(event)}>
          <div className="flex flex-col gap-2">
            <Label htmlFor={`${id}-code`}>{t`Setup code`}</Label>
            <Input
              ref={inputRef}
              id={`${id}-code`}
              name="setup-code"
              autoComplete="off"
              autoCapitalize="characters"
              spellCheck={false}
              maxLength={32}
              className="h-10 font-mono tracking-wider uppercase"
              aria-invalid={error !== undefined}
              aria-describedby={`${id}-hint${error !== undefined ? ` ${id}-error` : ""}`}
            />
            <p id={`${id}-hint`} className="text-sm text-muted-foreground">
              {t`12 characters; spaces and hyphens are ignored.`}
            </p>
            {error !== undefined && (
              <p id={`${id}-error`} className="text-sm text-destructive">
                {error}
              </p>
            )}
          </div>
          {failure !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {failure}
            </p>
          )}
          <Button type="submit" className="self-start" aria-busy={pending} disabled={pending}>
            {pending ? t`Checking…` : t`Start the setup`}
          </Button>
        </form>
      </SimpleCard>
    </div>
  );
}

/**
 * Without a session the panel reveals no progress (steps is empty), so the
 * code view shows the fixed order of the steps, all open (TASK-0298).
 */
function codeOverview(state: SetupState): SetupState {
  if (state.steps.length > 0) return state;
  const steps = (Object.keys(STEP_LABELS) as SetupStep[]).map(
    (step): SetupStepState => ({
      step,
      state: "pending",
      required: step === "language" || step === "instance" || step === "admin",
    }),
  );
  return { ...state, steps };
}

/** "Step 1 of n" above the code form (the same message as the wizard's steps). */
function CodeStepCount({ total }: { total: number }) {
  const stepNumber = 1;
  const stepTotal = total;
  return (
    <p className="text-xs font-medium text-muted-foreground tabular-nums">
      <Trans>
        Step {stepNumber} of {stepTotal}
      </Trans>
    </p>
  );
}

function StepStateIcon({ state, current }: { state: SetupStepState["state"]; current: boolean }) {
  if (state === "done") {
    return <CircleCheckIcon aria-hidden="true" className="size-4 shrink-0 text-success" />;
  }
  if (state === "skipped") {
    return (
      <CircleDashedIcon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
    );
  }
  return (
    <CircleIcon
      aria-hidden="true"
      className={cn(
        "size-4 shrink-0",
        current ? "fill-primary text-primary" : "text-muted-foreground",
      )}
    />
  );
}

const stepClass =
  "relative flex min-h-9 items-center gap-2.5 rounded-md px-2 py-1.5 text-sm before:absolute before:top-[calc(50%+0.625rem)] before:bottom-[calc(-50%+0.625rem)] before:left-[0.9375rem] before:w-px before:bg-border";

function StepList({
  state,
  codeCurrent: codeCurrentProp,
}: {
  state: SetupState;
  codeCurrent?: boolean;
}) {
  const codeCurrent = codeCurrentProp ?? false;
  const { t, i18n } = useLingui();
  const stateText = (step: SetupStepState, current: boolean) =>
    current
      ? t`current step`
      : step.state === "done"
        ? t`done`
        : step.state === "skipped"
          ? t`skipped`
          : t`open`;
  const finished = !codeCurrent && state.current_step === null;
  return (
    <nav aria-label={t`Setup steps`} className="min-w-0">
      {/* A vertical stepper: a hairline joins the step markers, the current
          step is a raised plate with a hairline, like the current page in the
          sidebar (direction C; reference: Stripe onboarding). */}
      <ol className="flex min-w-0 flex-col" data-setup-steps>
        <li
          className={cn(
            stepClass,
            codeCurrent &&
              "bg-sidebar-accent font-medium shadow-[inset_0_0_0_1px_var(--border-strong)]",
          )}
          aria-current={codeCurrent ? "step" : undefined}
          data-setup-step="code"
        >
          <StepStateIcon state={codeCurrent ? "pending" : "done"} current={codeCurrent} />
          <span className="min-w-0 break-words">
            {t`Setup code`}
            <span className="sr-only">{`: ${codeCurrent ? t`current step` : t`done`}`}</span>
          </span>
        </li>
        {state.steps.map((step) => {
          const current = !codeCurrent && step.step === state.current_step;
          return (
            <li
              key={step.step}
              className={cn(
                stepClass,
                current &&
                  "bg-sidebar-accent font-medium shadow-[inset_0_0_0_1px_var(--border-strong)]",
                step.state === "pending" && !current && "text-muted-foreground",
              )}
              aria-current={current ? "step" : undefined}
              data-setup-step={step.step}
              data-setup-step-state={step.state}
            >
              <StepStateIcon state={step.state} current={current} />
              <span className="min-w-0 break-words">
                {i18n._(STEP_LABELS[step.step])}
                <span className="sr-only">{`: ${stateText(step, current)}`}</span>
                {step.state === "skipped" && (
                  <span aria-hidden="true" className="text-muted-foreground">
                    {` · ${t`skipped`}`}
                  </span>
                )}
              </span>
            </li>
          );
        })}
        <li
          className={cn(
            stepClass,
            "before:hidden",
            finished
              ? "bg-sidebar-accent font-medium shadow-[inset_0_0_0_1px_var(--border-strong)]"
              : "text-muted-foreground",
          )}
          aria-current={finished ? "step" : undefined}
        >
          <StepStateIcon state="pending" current={finished} />
          <span className="min-w-0 break-words">
            {t`Finish`}
            <span className="sr-only">{`: ${finished ? t`current step` : t`open`}`}</span>
          </span>
        </li>
      </ol>
    </nav>
  );
}

function Wizard({
  state,
  focusOnMount,
  onNotice,
}: {
  state: SetupState;
  /** The wizard replaced the code form: its step heading takes the focus. */
  focusOnMount: boolean;
  /** Shows (or with undefined, clears) the page's notice of a stale state. */
  onNotice: (notice: string | undefined) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [handover, setHandover] = useState<URL | undefined>(undefined);
  const current = state.current_step;
  const previous = useRef(focusOnMount ? undefined : current);
  // Focus follows the step (WCAG 2.4.3): a new step's heading is focused.
  useEffect(() => {
    if (previous.current !== current) headingRef.current?.focus();
    previous.current = current;
  }, [current]);
  useEffect(() => {
    // D35: the browser moves to the domain origin; the token stays in the fragment.
    if (handover !== undefined) window.location.assign(handover.href);
  }, [handover]);

  const stepState = state.steps.find((step) => step.step === current);
  const props: StepProps | undefined =
    current === null || stepState === undefined
      ? undefined
      : {
          step: current,
          required: stepState.required,
          onDone: (next) => {
            onNotice(undefined);
            queryClient.setQueryData(setupKeys.state, withoutHandoverUrl(next));
          },
          onStale: (message) => {
            onNotice(message);
            void queryClient.invalidateQueries({ queryKey: setupKeys.state });
          },
        };
  const title = current === null ? t`Finish the setup` : i18n._(STEP_LABELS[current]);
  // The setup code counts as the first step and the finish as the last.
  const stepTotal = state.steps.length + 2;
  const stepNumber =
    current === null ? stepTotal : state.steps.findIndex((step) => step.step === current) + 2;
  const expires =
    state.session_expires_at === null
      ? undefined
      : formatDateTime(state.session_expires_at, i18n.locale);

  if (handover !== undefined) {
    const origin = handover.origin;
    return (
      <SimpleCard
        title={t`Moving to your domain`}
        description={<Trans>The setup continues at {origin}. This takes a moment.</Trans>}
      >
        <p role="status" className="text-sm" data-setup="handover">
          {t`Continuing at ${origin}…`}
        </p>
      </SimpleCard>
    );
  }

  return (
    <div className="grid min-w-0 gap-6 md:grid-cols-[minmax(0,14rem)_minmax(0,1fr)]">
      <div className="flex min-w-0 flex-col gap-4">
        <StepList state={state} />
        {expires !== undefined && (
          <p className="text-xs break-words text-muted-foreground">
            <Trans>This setup session ends at {expires}.</Trans>
          </p>
        )}
      </div>
      <section aria-labelledby="setup-step-title" className="flex min-w-0 flex-col gap-4">
        <Card className="min-w-0">
          <CardHeader>
            <p className="text-xs font-medium text-muted-foreground tabular-nums">
              <Trans>
                Step {stepNumber} of {stepTotal}
              </Trans>
            </p>
            <CardTitle>
              <h2
                id="setup-step-title"
                ref={headingRef}
                tabIndex={-1}
                className={cn("text-section break-words", headingFocusClass)}
                data-current-step={current ?? "finish"}
              >
                {title}
              </h2>
            </CardTitle>
          </CardHeader>
          <CardContent className="flex min-w-0 flex-col gap-4">
            {props === undefined ? (
              <FinishStep state={state} />
            ) : current === "language" ? (
              <LanguageStep {...props} />
            ) : current === "instance" ? (
              <InstanceStep {...props} onHandover={setHandover} />
            ) : current === "admin" ? (
              <AdminStep {...props} />
            ) : current === "mail" ? (
              <MailStep {...props} />
            ) : current === "recovery" ? (
              <RecoveryStep {...props} />
            ) : current === "master_key" ? (
              <MasterKeyStep {...props} />
            ) : current === "backup_target" ? (
              <BackupTargetStep {...props} />
            ) : current === "node" ? (
              <NodeStep {...props} />
            ) : (
              <EggsStep {...props} />
            )}
          </CardContent>
        </Card>
        {(current === "recovery" || current === "master_key" || current === "node") && (
          <TerminalOnlyNotice />
        )}
      </section>
    </div>
  );
}

/** Step 10 (D20(10), D49(3)): completing closes every setup route and its session. */
function FinishStep({ state }: { state: SetupState }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const skipped = state.steps.filter((step) => step.state === "skipped");

  async function finish() {
    if (pending) return;
    setPending(true);
    setFailure(undefined);
    try {
      await unwrap(api.POST("/api/setup/complete"));
      queryClient.removeQueries({ queryKey: ["setup"] });
      await navigate({ to: "/admin" });
    } catch (error) {
      if (isApiError(error, "conflict")) {
        setFailure(t`A required step is not done yet. The setup shows it again.`);
        await queryClient.invalidateQueries({ queryKey: setupKeys.state });
      } else if (isApiError(error, "token_invalid") || isApiError(error, "setup_completed")) {
        await queryClient.invalidateQueries({ queryKey: setupKeys.state });
      } else {
        setFailure(failureText(i18n, error, t`Check your connection and try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-4" data-setup="finish">
      <Illustration
        name="wizard-done"
        fallback={<ReliefVignette kind="summit" className="w-24 sm:w-28" />}
        className="w-full max-w-xs"
      />
      <p className="text-sm">
        <Trans>
          Every step is done. Finishing closes the setup for good: the setup code and this setup
          session stop working, and Halvo opens the dashboard.
        </Trans>
      </p>
      {skipped.length > 0 && (
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-sm font-medium">
            <Trans>Skipped, to do later in the admin area:</Trans>
          </p>
          <ul className="list-inside list-disc text-sm text-muted-foreground">
            {skipped.map((step) => (
              <li key={step.step}>{i18n._(STEP_LABELS[step.step])}</li>
            ))}
          </ul>
        </div>
      )}
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <Button
        className="self-start"
        aria-busy={pending}
        disabled={pending}
        onClick={() => void finish()}
      >
        {pending ? t`Finishing…` : t`Finish the setup`}
      </Button>
    </div>
  );
}
