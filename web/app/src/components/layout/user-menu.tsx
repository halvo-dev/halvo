import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { CircleAlertIcon, UserIcon } from "lucide-react";
import { useSyncExternalStore } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { accountQueryKey } from "@/features/account/account-queries";
import { announceAccountChange } from "@/features/account/applied-preferences";
import { api, unwrap } from "@/lib/api";
import { activateLocale, i18n, isLocale, LOCALES, type Locale } from "@/lib/i18n";
import { useCurrentUser } from "@/lib/session";

// A failed save is shown in the shell (the menu has closed by then).
let languageSaveFailed = false;
const failureListeners = new Set<() => void>();
function setLanguageSaveFailed(value: boolean): void {
  languageSaveFailed = value;
  for (const listener of failureListeners) listener();
}
const subscribeFailure = (listener: () => void) => {
  failureListeners.add(listener);
  return () => failureListeners.delete(listener);
};
const getFailure = () => languageSaveFailed;

/**
 * SPEC-0013 D16 (TASK-0125): signed in, the account's language is the one
 * that applies at every load, so a switch here is saved to the account. The
 * UI switches at once; if the save fails, it goes back to the account's
 * language (the one shown before while the account is not loaded yet, and the
 * account's once it is) and the shell says so.
 */
function useSwitchLanguage(): (locale: Locale) => void {
  const queryClient = useQueryClient();
  return (locale) => {
    const shown = i18n.locale;
    setLanguageSaveFailed(false);
    // TASK-0187: the menu keeps the shown language until the new catalog is
    // loaded; one that cannot be loaded is retried by the next switch or load.
    void activateLocale(locale, { persist: true }).catch(() => undefined);
    void unwrap(api.PATCH("/api/client/account", { body: { language: locale } })).then(
      (updated) => {
        queryClient.setQueryData(accountQueryKey, updated);
        announceAccountChange();
      },
      () => {
        const stored = queryClient.getQueryData<{ language: string }>(accountQueryKey)?.language;
        const back = isLocale(stored) ? stored : isLocale(shown) ? shown : undefined;
        if (back !== undefined && back !== locale) {
          void activateLocale(back, { persist: true }).catch(() => undefined);
        }
        if (!isLocale(stored)) {
          // Not loaded yet: the shell applies the account's language once it is.
          void queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
        }
        setLanguageSaveFailed(true);
      },
    );
  };
}

/** The notice of a language switch that could not be saved (shown in the main area). */
export function LanguageSaveNotice() {
  const failed = useSyncExternalStore(subscribeFailure, getFailure, getFailure);
  if (!failed) return null;
  return (
    <Alert variant="destructive" className="mb-6" data-notice="language-save-failed">
      <CircleAlertIcon aria-hidden="true" />
      <AlertDescription className="flex flex-wrap items-center justify-between gap-3">
        {/* The Alert itself is the live region (role="alert"); no nested alert (rv0125 N2). */}
        <p className="min-w-0 break-words">
          <Trans>
            The language could not be saved to your account, so the previous language is shown
            again. Try again later.
          </Trans>
        </p>
        <Button size="wrap" variant="outline" onClick={() => setLanguageSaveFailed(false)}>
          <Trans>Dismiss</Trans>
        </Button>
      </AlertDescription>
    </Alert>
  );
}

export function UserMenu({ onSignOut }: { onSignOut: () => void }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const switchLanguage = useSwitchLanguage();

  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        className={buttonVariants({ variant: "ghost", size: "icon-lg" })}
        aria-label={t`User menu`}
      >
        <UserIcon aria-hidden="true" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48">
        {user !== undefined && (
          <>
            <DropdownMenuGroup>
              <DropdownMenuLabel className="break-all">{user.username}</DropdownMenuLabel>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
          </>
        )}
        <DropdownMenuGroup>
          <DropdownMenuLabel>{t`Language`}</DropdownMenuLabel>
          <DropdownMenuRadioGroup
            value={i18n.locale}
            onValueChange={(value: unknown) => {
              if (typeof value === "string" && isLocale(value) && value !== i18n.locale) {
                switchLanguage(value);
              }
            }}
          >
            {Object.entries(LOCALES).map(([code, name]) => (
              <DropdownMenuRadioItem key={code} value={code} lang={code}>
                {name}
              </DropdownMenuRadioItem>
            ))}
          </DropdownMenuRadioGroup>
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuItem onClick={() => void navigate({ to: "/account" })}>
          {t`Account and password`}
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => void navigate({ to: "/account/security" })}>
          {t`Security and sign-in`}
        </DropdownMenuItem>
        <DropdownMenuItem onClick={onSignOut}>{t`Sign out`}</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
