// The captcha of the login, password reset and account setup forms
// (SPEC-0009 D15, D48, D59; AC-15 TASK-0154): `useCaptcha(purpose)` owns one
// CaptchaSession, `<CaptchaCheck>` shows its state inside the form. The proof
// of work runs in a Web Worker while the visitor types; Turnstile only loads
// when the operator enabled it, with a visible notice that Cloudflare gets
// visitor data.
import { useLingui } from "@lingui/react/macro";
import {
  ClockIcon,
  LoaderCircleIcon,
  RotateCwIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
} from "lucide-react";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { Button } from "@/components/ui/button";
import {
  type CaptchaDeps,
  type CaptchaPurpose,
  CaptchaSession,
  type CaptchaTake,
  type CaptchaView,
} from "@/features/auth/captcha/captcha-session";
import { solvePow } from "@/features/auth/captcha/pow-solver";
import { loadTurnstile } from "@/features/auth/captcha/turnstile";
import { Progress } from "@/features/resources/resource-ui";
import { api, unwrap } from "@/lib/api";
import { formatWait } from "@/lib/format";
import { i18n } from "@/lib/i18n";
import { cn } from "@/lib/utils";

const defaultDeps: CaptchaDeps = {
  fetchChallenge: async (purpose, signal) => {
    const result = await api.GET("/api/client/auth/captcha", {
      params: { query: { purpose } },
      signal,
    });
    const challenge = await unwrap(Promise.resolve(result));
    const date = Date.parse(result.response.headers.get("Date") ?? "");
    return { challenge, serverNow: Number.isNaN(date) ? undefined : date };
  },
  solvePow,
  loadTurnstile,
  language: () => i18n.locale,
};

export interface Captcha {
  view: CaptchaView;
  /** The captcha for one send (see CaptchaSession.take). */
  take: () => Promise<CaptchaTake>;
  /** After every send: the solution is spent. */
  renew: () => void;
  retry: () => void;
  /** Moves the focus to the check: its Try again button after a failure, else the check itself. */
  focus: () => void;
  session: CaptchaSession;
  regionRef: RefObject<HTMLFieldSetElement | null>;
}

export function useCaptcha(purpose: CaptchaPurpose): Captcha {
  const [session] = useState(() => new CaptchaSession(purpose, defaultDeps));
  const regionRef = useRef<HTMLFieldSetElement>(null);
  useEffect(() => {
    session.start();
    return () => session.dispose();
  }, [session]);
  const view = useSyncExternalStore(session.subscribe, session.getView, session.getView);
  return {
    view,
    take: () => session.take(),
    renew: () => session.renew(),
    retry: () => session.retry(),
    focus: () => {
      const region = regionRef.current;
      const retry = region?.querySelector<HTMLButtonElement>("[data-captcha-retry]");
      (retry ?? region)?.focus();
    },
    session,
    regionRef,
  };
}

function StatusLine({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return (
    <span className="flex items-start gap-2">
      {icon}
      <span className="min-w-0 break-words">{children}</span>
    </span>
  );
}

/** Cloudflare's privacy policy, linked from the Turnstile notice (D59). */
export const CLOUDFLARE_PRIVACY_URL = "https://www.cloudflare.com/privacypolicy/";

/**
 * The captcha's place in the form. Nothing while the captcha is off. The
 * visible status line is not live; a separate polite live region, present
 * from the start, announces only what needs attention: expired, failed, and
 * "passed" when a send had to wait for it (never the progress, and not the
 * routine check on every page view).
 */
export function CaptchaCheck({ captcha }: { captcha: Captcha }) {
  const { t, i18n: lingui } = useLingui();
  const { view, session, regionRef } = captcha;
  if (view.status === "off") return null;

  const turnstile =
    (view.status !== "loading" && view.status !== "failed" && view.kind === "turnstile") ||
    (view.status === "failed" && view.kind === "turnstile");
  const iconClass = "mt-0.5 size-4 shrink-0";

  let status: ReactNode = null;
  switch (view.status) {
    case "loading":
      break;
    case "solving":
      status =
        view.kind === "pow" ? (
          <StatusLine
            icon={
              <LoaderCircleIcon
                aria-hidden="true"
                className={cn(iconClass, "motion-safe:animate-spin")}
              />
            }
          >
            {view.slow
              ? t`Checking your browser. This takes longer on slower devices; you can keep typing.`
              : t`Checking your browser. This takes a moment and runs in the background.`}
          </StatusLine>
        ) : (
          <StatusLine icon={<ShieldAlertIcon aria-hidden="true" className={iconClass} />}>
            {t`Complete the security check to continue.`}
          </StatusLine>
        );
      break;
    case "solved":
      status = (
        <StatusLine
          icon={<ShieldCheckIcon aria-hidden="true" className={cn(iconClass, "text-success")} />}
        >
          {t`Security check passed.`}
        </StatusLine>
      );
      break;
    case "expired":
      status = (
        <StatusLine icon={<ClockIcon aria-hidden="true" className={iconClass} />}>
          {view.kind === "pow"
            ? t`The security check has expired. It runs again when you continue.`
            : t`The security check has expired. Cloudflare repeats it; complete it again if asked.`}
        </StatusLine>
      );
      break;
    case "failed": {
      const text =
        view.reason === "rate_limited"
          ? view.retryAfterSeconds !== undefined
            ? t`Too many security checks were requested. Try again in ${formatWait(view.retryAfterSeconds, lingui.locale)}.`
            : t`Too many security checks were requested. Try again later.`
          : view.reason === "unsupported"
            ? t`This browser could not run the security check. Try again, or use a current browser.`
            : view.kind === "turnstile"
              ? t`The Cloudflare security check could not be loaded. Your browser, an extension or the network may block challenges.cloudflare.com. Try again; if it keeps failing, contact an administrator of this panel.`
              : t`The security check could not be prepared. Check your connection and try again.`;
      status = (
        <StatusLine
          icon={
            <ShieldAlertIcon aria-hidden="true" className={cn(iconClass, "text-destructive")} />
          }
        >
          {text}
        </StatusLine>
      );
      break;
    }
  }

  const announcement =
    view.status === "expired" || view.status === "failed"
      ? status
      : view.status === "solved" && view.waited
        ? t`Security check passed.`
        : null;

  return (
    <fieldset
      ref={regionRef}
      tabIndex={-1}
      data-captcha-state={view.status}
      data-captcha-kind={view.status === "loading" ? undefined : (view.kind ?? undefined)}
      // While the panel has not answered, the check takes no space (no layout
      // shift for "off"), but its live region is already present (announced later).
      className={cn("min-w-0 rounded-md", view.status === "loading" && "sr-only")}
    >
      <legend className="sr-only">{t`Security check`}</legend>
      <div className="flex min-w-0 flex-col gap-2">
        {turnstile && (
          <p className="text-sm break-words text-muted-foreground" data-notice="turnstile">
            {t`This security check is provided by Cloudflare Turnstile. Cloudflare receives data about your browser and connection to tell people from bots.`}{" "}
            <a
              href={CLOUDFLARE_PRIVACY_URL}
              rel="noopener noreferrer"
              className="underline underline-offset-3 hover:text-foreground"
            >
              {t`Cloudflare's privacy policy`}
            </a>
          </p>
        )}
        {turnstile && (
          <div ref={session.attachTurnstile} className="min-h-[65px] max-w-full overflow-hidden" />
        )}
        <p className="text-sm empty:hidden" data-captcha-status>
          {status}
        </p>
        <p role="status" className="sr-only">
          {announcement}
        </p>
        {view.status === "solving" && view.kind === "pow" && (
          <Progress
            label={t`Security check progress (estimate)`}
            permille={Math.round(view.progress * 1000)}
          />
        )}
        {view.status === "failed" && (
          <Button
            size="wrap"
            type="button"
            variant="outline"
            className="self-start"
            data-captcha-retry
            // Until the panel's Retry-After has passed, a new request would only be refused.
            aria-disabled={view.retryBlocked === true || undefined}
            onClick={() => captcha.retry()}
          >
            <RotateCwIcon aria-hidden="true" />
            {t`Try the security check again`}
          </Button>
        )}
      </div>
    </fieldset>
  );
}
