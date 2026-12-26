// Second factors on the account security page (SPEC-0009 D2, D3, D5, D7, D8,
// D90): TOTP and email codes on and off, the recovery codes (count, shown once
// after a regeneration). Removing the last factor under enforcement answers
// 409 `mfa_last_factor`, shown here as its own message; 403 `mfa_required`
// (an unfinished session) leaves the page for the second step instead.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, MailIcon, ShieldCheckIcon, SmartphoneIcon } from "lucide-react";
import { type ReactNode, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  accountQueryKey,
  accountQueryOptions,
  mfaStatusQueryOptions,
} from "@/features/account/account-queries";
import {
  Badge,
  changeFailureText,
  QueryFrame,
  SectionCard,
  SectionRow,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { RecoveryCodesPanel, TotpEnrollment } from "@/features/auth/factor-ui";
import { useSudo } from "@/features/auth/sudo";
import {
  api,
  isApiError,
  type MfaStatus,
  type RecoveryCodes,
  type TotpSetup,
  unwrap,
} from "@/lib/api";
import { useFocusReturn } from "@/lib/focus";

type Removal = "totp" | "email" | undefined;

export function FactorsSection() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const mfa = useQuery(mfaStatusQueryOptions);
  const account = useQuery(accountQueryOptions);
  const [totp, setTotp] = useState<TotpSetup | undefined>(undefined);
  // Codes shown once (after TOTP enrollment or a regeneration), never cached.
  const [codes, setCodes] = useState<{ codes: RecoveryCodes; replaced: boolean } | undefined>();
  const [removal, setRemoval] = useState<Removal>(undefined);
  const [regenerate, setRegenerate] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [lastFactor, setLastFactor] = useState(false);
  const [totpHidden, setTotpHidden] = useState(false);
  const [activating, setActivating] = useState(false);
  // WCAG 2.4.3: after the codes, the focus goes to "Create new codes" when that asked for
  // them; a new factor's button changed its meaning, so then the heading takes it.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const createCodesRef = useRef<HTMLButtonElement>(null);
  const returnFocus = useFocusReturn();

  const refresh = () => queryClient.invalidateQueries({ queryKey: accountQueryKey });

  async function guarded(action: () => Promise<void>) {
    setFailure(undefined);
    setLastFactor(false);
    try {
      await action();
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  async function startTotp() {
    await guarded(async () => {
      if (!(await sudo.ensure())) return;
      setTotp(await sudo.run(() => unwrap(api.POST("/api/client/account/mfa/totp/setup"))));
    });
  }

  async function enableEmail() {
    await guarded(async () => {
      const result = await sudo.run(() => unwrap(api.POST("/api/client/account/mfa/email")));
      if (result.recovery_codes !== null)
        setCodes({ codes: result.recovery_codes, replaced: false });
      await refresh();
    });
  }

  async function askRemoval(kind: Exclude<Removal, undefined>) {
    await guarded(async () => {
      if (await sudo.ensure()) setRemoval(kind);
    });
  }

  async function askRegenerate() {
    await guarded(async () => {
      if (await sudo.ensure()) setRegenerate(true);
    });
  }

  async function remove(kind: Exclude<Removal, undefined>) {
    try {
      if (kind === "totp") await unwrap(api.DELETE("/api/client/account/mfa/totp"));
      else await unwrap(api.DELETE("/api/client/account/mfa/email"));
    } catch (error) {
      // D90: the last factor under enforcement; explained next to the factors.
      if (isApiError(error, "mfa_last_factor")) {
        setRemoval(undefined);
        setLastFactor(true);
        return;
      }
      throw error;
    }
    await refresh();
  }

  return (
    <SectionCard
      title={t`Second factor`}
      headingRef={headingRef}
      description={
        <Trans>A second factor protects your account even if someone learns your password.</Trans>
      }
    >
      <QueryFrame
        query={mfa}
        loadingLabel={t`Loading your second factors…`}
        errorTitle={t`Your second factors could not be loaded`}
      >
        {(status) => (
          <div className="flex min-w-0 flex-col gap-4">
            <FactorNotices status={status} rootAdmin={account.data?.root_admin ?? false} />
            {lastFactor && (
              <Alert variant="destructive" data-problem="mfa_last_factor">
                <CircleAlertIcon aria-hidden="true" />
                <AlertDescription className="break-words">
                  <Trans>
                    This is your last second factor, and this panel requires one. Set up another
                    second factor first, then remove this one.
                  </Trans>
                </AlertDescription>
              </Alert>
            )}
            {failure !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {failure}
              </p>
            )}
            {codes !== undefined && (
              <RecoveryCodesPanel
                codes={codes.codes}
                replaced={codes.replaced}
                doneLabel={t`I have stored the codes`}
                onDone={() => {
                  setCodes(undefined);
                  if (codes.replaced) returnFocus(createCodesRef, headingRef);
                  else returnFocus(headingRef);
                }}
              />
            )}
            <ul className="flex min-w-0 flex-col divide-y">
              <FactorRow
                icon={<SmartphoneIcon aria-hidden="true" />}
                name={t`Authenticator app`}
                detail={<Trans>A 6-digit code from an app on your phone.</Trans>}
                enabled={status.factors.includes("totp")}
                onEnable={() => void startTotp()}
                onDisable={() => void askRemoval("totp")}
                primary={status.factors.length === 0}
                enableText={t`Set up`}
                enableLabel={t`Set up authenticator app`}
                disableText={t`Remove`}
                disableLabel={t`Remove authenticator app`}
              />
              <FactorRow
                icon={<MailIcon aria-hidden="true" />}
                name={t`Codes by email`}
                detail={
                  status.email_verified ? (
                    <Trans>An 8-digit code to your email address at each sign-in.</Trans>
                  ) : (
                    <Trans>
                      Needs a confirmed email address. Ask an administrator to confirm it.
                    </Trans>
                  )
                }
                enabled={status.factors.includes("email")}
                canEnable={status.email_verified}
                onEnable={() => void enableEmail()}
                onDisable={() => void askRemoval("email")}
                enableText={t`Turn on`}
                enableLabel={t`Turn on codes by email`}
                disableText={t`Turn off`}
                disableLabel={t`Turn off codes by email`}
              />
              <SectionRow
                icon={<ShieldCheckIcon aria-hidden="true" />}
                actions={
                  status.factors.length > 0 && (
                    <Button
                      ref={createCodesRef}
                      size="wrap"
                      variant="outline"
                      onClick={() => void askRegenerate()}
                    >
                      <Trans>Create new codes</Trans>
                    </Button>
                  )
                }
              >
                <p className="font-medium">
                  <Trans>Recovery codes</Trans>
                </p>
                <p className="text-sm break-words text-muted-foreground">
                  {status.factors.length === 0 ? (
                    <Trans>You receive recovery codes when you set up a second factor.</Trans>
                  ) : (
                    <Trans>
                      {status.recovery_codes_remaining} of 10 codes left. Each code works once.
                    </Trans>
                  )}
                </p>
              </SectionRow>
            </ul>
          </div>
        )}
      </QueryFrame>
      <Dialog
        open={totp !== undefined && !totpHidden}
        onOpenChange={(open) => {
          // Like ConfirmDialog: open while the request runs, so its error stays visible.
          if (!open && !activating) setTotp(undefined);
        }}
      >
        {totp !== undefined && (
          <DialogContent size="md" keepMounted>
            <DialogTitle>
              <Trans>Set up an authenticator app</Trans>
            </DialogTitle>
            <DialogDescription>
              <Trans>The app is active as soon as you enter one correct code.</Trans>
            </DialogDescription>
            <TotpEnrollment
              setup={totp}
              footer={(submit) => (
                <DialogFooter>
                  <DialogClose render={<Button type="button" variant="outline" />}>
                    <Trans>Cancel</Trans>
                  </DialogClose>
                  {submit}
                </DialogFooter>
              )}
              onConfirm={async (code) => {
                setActivating(true);
                const result = await sudo
                  .retryInDialog(
                    () =>
                      unwrap(api.POST("/api/client/account/mfa/totp/confirm", { body: { code } })),
                    { setHidden: setTotpHidden, close: () => setTotp(undefined) },
                  )
                  .finally(() => setActivating(false));
                if (result === undefined) return;
                setTotp(undefined);
                if (result.recovery_codes !== null) {
                  setCodes({ codes: result.recovery_codes, replaced: false });
                }
                await refresh();
              }}
            />
          </DialogContent>
        )}
      </Dialog>
      <SudoConfirmDialog
        open={removal !== undefined}
        onOpenChange={(open) => {
          if (!open) setRemoval(undefined);
        }}
        title={removal === "totp" ? t`Remove the authenticator app?` : t`Turn off codes by email?`}
        description={
          <Trans>
            You can no longer sign in with this factor. If it is your only one, your recovery codes
            stop working too.
          </Trans>
        }
        confirmLabel={removal === "totp" ? t`Remove` : t`Turn off`}
        pendingLabel={t`Saving…`}
        onConfirm={() => (removal === undefined ? Promise.resolve() : remove(removal))}
      />
      <SudoConfirmDialog
        open={regenerate}
        onOpenChange={setRegenerate}
        title={t`Create new recovery codes?`}
        description={<Trans>Your current recovery codes stop working at once.</Trans>}
        confirmLabel={t`Create new codes`}
        pendingLabel={t`Creating…`}
        destructive={false}
        onConfirm={async () => {
          const result = await unwrap(api.POST("/api/client/account/mfa/recovery-codes"));
          setCodes({ codes: result, replaced: true });
          await refresh();
        }}
      />
    </SectionCard>
  );
}

function FactorNotices({ status, rootAdmin }: { status: MfaStatus; rootAdmin: boolean }) {
  if (status.factors.length > 0) return null;
  if (status.required) {
    return (
      <Alert variant="destructive">
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription className="break-words">
          <Trans>This panel requires a second factor for your account. Set one up now.</Trans>
        </AlertDescription>
      </Alert>
    );
  }
  if (!rootAdmin) return null;
  // ADR-0029: admins without a second factor always see this notice.
  return (
    <Alert>
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription className="break-words">
        <Trans>
          You are an administrator without a second factor. Anyone who learns your password controls
          the whole panel. Set up a second factor.
        </Trans>
      </AlertDescription>
    </Alert>
  );
}

function FactorRow({
  icon,
  name,
  detail,
  enabled,
  canEnable = true,
  onEnable,
  onDisable,
  primary = false,
  enableText,
  enableLabel,
  disableText,
  disableLabel,
}: {
  icon: ReactNode;
  name: string;
  detail: ReactNode;
  enabled: boolean;
  canEnable?: boolean;
  onEnable: () => void;
  onDisable: () => void;
  /** The one filled action: set up the first factor of an unprotected account. */
  primary?: boolean;
  /** The short words on the button; the label also names the factor. */
  enableText: string;
  enableLabel: string;
  disableText: string;
  disableLabel: string;
}) {
  const { t } = useLingui();
  return (
    <SectionRow
      icon={icon}
      actions={
        enabled ? (
          <Button size="wrap" variant="outline" aria-label={disableLabel} onClick={onDisable}>
            {disableText}
          </Button>
        ) : (
          canEnable && (
            <Button
              size="wrap"
              variant={primary ? "default" : "outline"}
              aria-label={enableLabel}
              onClick={onEnable}
            >
              {enableText}
            </Button>
          )
        )
      }
    >
      <p className="flex flex-wrap items-center gap-x-2 gap-y-1 font-medium">
        {name}
        {enabled ? <Badge tone="success">{t`On`}</Badge> : <Badge state>{t`Off`}</Badge>}
      </p>
      <p className="text-sm break-words text-muted-foreground">{detail}</p>
    </SectionRow>
  );
}
