import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { ChevronsUpDownIcon, CircleAlertIcon } from "lucide-react";
import { type ComponentProps, startTransition, useState, useSyncExternalStore } from "react";
import { Avatar } from "@/components/avatar";
import { LanguageMenuGroup } from "@/components/language-picker";
import { SIDEBAR_QUERY, useMediaChange } from "@/components/layout/main-nav";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { announceAccountChange } from "@/features/account/applied-preferences";
import { api, unwrap } from "@/lib/api";
import { activateLocale, chosenLocale, i18n, isLocale, type Locale } from "@/lib/i18n";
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

/** The save of the latest switch; the next one waits for it, so the last choice is stored last. */
let latestSave: Promise<void> = Promise.resolve();

/**
 * SPEC-0013 D16 (TASK-0125): signed in, the account's language is the one
 * that applies at every load, so a switch here is saved to the account. The
 * UI switches at once; if the save fails, it goes back to the account's
 * language (the one shown before while the account is not loaded yet, and the
 * account's once it is) and the shell says so. Of several switches in quick
 * succession only the last decides what is shown.
 */
function useSwitchLanguage(): (locale: Locale) => void {
  const queryClient = useQueryClient();
  return (locale) => {
    const shown = i18n.locale;
    setLanguageSaveFailed(false);
    // TASK-0187: the menu keeps the shown language until the new catalog is
    // loaded; one that cannot be loaded is retried by the next switch or load.
    void activateLocale(locale, { persist: true }).catch(() => undefined);
    const save = latestSave
      .then(() => unwrap(api.PATCH("/api/client/account", { body: { language: locale } })))
      .then(
        (updated) => {
          if (save !== latestSave) return;
          queryClient.setQueryData(accountQueryKey, updated);
          announceAccountChange();
        },
        () => {
          if (save !== latestSave) return;
          const stored = queryClient.getQueryData<{ language: string }>(accountQueryKey)?.language;
          const back = isLocale(stored) ? stored : isLocale(shown) ? shown : undefined;
          if (back !== undefined && back !== locale) {
            void activateLocale(back, { persist: true }).catch(() => undefined);
          }
          // Not loaded yet, or an earlier switch was saved: the shell applies
          // the language the account answers with.
          void queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
          setLanguageSaveFailed(true);
        },
      );
    latestSave = save;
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
      <LanguageMenuGroup
        value={i18n.locale}
        onChange={(code) => {
          // The menu still shows the previous language while the chosen one loads.
          if (isLocale(code) && code !== chosenLocale()) {
            switchLanguage(code);
            onLanguageSwitch?.();
          }
        }}
      />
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

/** The own picture of the shell; the session's user has none, the account read does. */
function OwnAvatar({ size }: { size: "sm" | "md" }) {
  const user = useCurrentUser();
  const account = useQuery(accountQueryOptions);
  return <Avatar own size={size} name={user?.username} src={account.data?.avatar_url} />;
}

/** The account menu as the own picture in the header (the navigation layout `top`). */
export function UserMenu({ onSignOut }: { onSignOut: () => void }) {
  const { t } = useLingui();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger className={buttonVariants({ variant: "ghost", size: "icon-lg" })}>
        {/* Named by its content like the account block: the initials are decoration. */}
        <span className="sr-only">{t`User menu`}</span>
        <OwnAvatar size="sm" />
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
        className="flex min-h-12.5 w-full cursor-pointer items-center gap-2.5 rounded-md px-2 py-1 text-start transition-colors hover:bg-sidebar-accent aria-expanded:bg-sidebar-accent motion-reduce:transition-none"
      >
        {/* The name is "User menu" plus what is shown (WCAG 2.5.3). */}
        <span className="sr-only">{t`User menu`}</span> <OwnAvatar size="md" />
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
