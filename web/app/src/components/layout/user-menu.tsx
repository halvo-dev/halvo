import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronsUpDownIcon, CircleAlertIcon, UserIcon } from "lucide-react";
import { type ComponentProps, startTransition, useState, useSyncExternalStore } from "react";
import { SIDEBAR_QUERY, useMediaChange } from "@/components/layout/main-nav";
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
import { accountInitials } from "@/features/account/account-identity";
import { accountQueryKey } from "@/features/account/account-queries";
import { announceAccountChange } from "@/features/account/applied-preferences";
import { api, unwrap } from "@/lib/api";
import { activateLocale, i18n, isLocale, LOCALES, type Locale } from "@/lib/i18n";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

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

/** The entries of the account menu; both triggers open the same ones. */
function UserMenuContent({
  onSignOut,
  onLanguageSwitch,
  ...props
}: {
  onSignOut: () => void;
  onLanguageSwitch?: (() => void) | undefined;
} & ComponentProps<typeof DropdownMenuContent>) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const switchLanguage = useSwitchLanguage();
  return (
    <DropdownMenuContent {...props}>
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
              onLanguageSwitch?.();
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
  );
}

/** The account menu as an icon in the header (the navigation layout `top`). */
export function UserMenu({ onSignOut }: { onSignOut: () => void }) {
  const { t } = useLingui();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        className={cn(
          buttonVariants({ variant: "ghost", size: "icon-lg" }),
          "text-muted-foreground",
        )}
        aria-label={t`User menu`}
      >
        <UserIcon aria-hidden="true" className="size-4.5" />
      </DropdownMenuTrigger>
      <UserMenuContent onSignOut={onSignOut} align="end" className="min-w-56" />
    </DropdownMenu>
  );
}

/** What the account is, in one word; nothing while a role holder's grants still load. */
function useRoleLabel(): string | undefined {
  const { t } = useLingui();
  const user = useCurrentUser();
  if (user === undefined) return undefined;
  if (user.root_admin) return t`Administrator`;
  if (user.adminGrants === undefined) return undefined;
  return user.adminGrants.grants.length > 0 ? t`Admin through a role` : t`User`;
}

/**
 * The account block at the foot of the sidebar; it opens the account menu.
 * The menu closes when the window crosses the drawer's width: with its sidebar
 * hidden it would stay open unseen and keep the page from scrolling.
 */
export function AccountBlock({
  onSignOut,
  onLanguageSwitch,
}: {
  onSignOut: () => void;
  onLanguageSwitch?: () => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const role = useRoleLabel();
  const [open, setOpen] = useState(false);
  // As a transition it closes after the drawer's button took over the focus;
  // at once, the focused menu item would be gone before that.
  useMediaChange(SIDEBAR_QUERY, () => startTransition(() => setOpen(false)));
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger
        data-account-block=""
        className="flex min-h-12.5 w-full cursor-pointer items-center gap-2.5 rounded-md px-2 py-1 text-left transition-colors hover:bg-sidebar-accent aria-expanded:bg-sidebar-accent motion-reduce:transition-none"
      >
        {/* The name is "User menu" plus what is shown (WCAG 2.5.3). */}
        <span className="sr-only">{t`User menu`}</span>{" "}
        <span
          aria-hidden="true"
          className="grid size-8.75 shrink-0 place-items-center rounded-full bg-linear-135 from-cta-hover to-cta text-[0.8125rem] font-bold text-cta-foreground forced-colors:border forced-colors:text-[CanvasText]"
        >
          {user === undefined ? "" : accountInitials(user.username)}
        </span>
        <span className="flex min-w-0 flex-1 flex-col">
          <span
            translate="no"
            className="text-sm leading-snug font-semibold [overflow-wrap:anywhere] text-foreground"
          >
            {user?.username}
          </span>{" "}
          {role !== undefined && <span className="text-xs text-sidebar-foreground">{role}</span>}
        </span>
        <ChevronsUpDownIcon aria-hidden="true" className="size-4 shrink-0 text-foreground" />
      </DropdownMenuTrigger>
      <UserMenuContent
        onSignOut={onSignOut}
        onLanguageSwitch={onLanguageSwitch}
        side="top"
        align="start"
        className="min-w-56"
      />
    </DropdownMenu>
  );
}
