// `/account/preferences` (SPEC-0009 D25, D77; P-AUTH-09; TASK-0288 P-11):
// language and time zone, the display preferences and the per-user security
// notice mails, in the settings shell. All of it is the `account_settings`
// class of contracts/access.yaml: a signed-in session, no sudo (only a
// username in the same PATCH would need it, and this page never sends one).
// One sticky save bar sends every changed field in one PATCH (`AccountUpdate`:
// absent fields stay unchanged). Saving the language switches the UI locale
// at once, without a reload, and remembers it in this browser.
// TASK-0599: the TASK-0508 preferences (navigation mode, content width, button
// style, server list, start page, own console font). A field the panel does not
// return is not offered; one that the app does not apply yet
// (`NOT_APPLIED_YET`) is saved and says so.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ChevronDownIcon, ClockIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import {
  type SaveBarStatus,
  SettingsRow,
  SettingsSaveBar,
  SettingsSection,
  SettingsToggle,
} from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { AccountNav } from "@/features/account/account-nav";
import { accountQueryKey, accountQueryOptions } from "@/features/account/account-queries";
import { AccountColumns, QueryFrame } from "@/features/account/account-ui";
import {
  announceAccountChange,
  NOT_APPLIED_YET,
  PREFERENCE_LIMITS,
  type UnappliedPreference,
} from "@/features/account/applied-preferences";
import { ConsoleFontRow } from "@/features/account/console-font-row";
import { TimezoneCombobox } from "@/features/account/timezone-combobox";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import { browserTimeZone } from "@/features/schedules/schedule-model";
import {
  SERVERS_PER_PAGE_LIMITS,
  type ServerListLayout,
  serverListLayoutOf,
  serversPerPageOf,
} from "@/features/servers/server-list-preferences";
import { type Account, api, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { activateLocale, LOCALES, type Locale } from "@/lib/i18n";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

type Preferences = Schemas["AccountPreferences"];
type PreferencesUpdate = Schemas["AccountPreferencesUpdate"];
type AccountUpdate = Schemas["AccountUpdate"];
type FontFamily = Preferences["console_font_family"];
type Navigation = Preferences["navigation"];
type UnitsChoice = "instance" | "binary" | "decimal";
type ContentWidth = NonNullable<Preferences["content_width"]>;
/** The contract has no value for "never chosen": the field is absent then. */
type ButtonStyle = NonNullable<Preferences["button_style"]> | "unset";

const NUMBER_LIMITS = { ...PREFERENCE_LIMITS, servers_per_page: SERVERS_PER_PAGE_LIMITS } as const;
type NumberKey = keyof typeof NUMBER_LIMITS;
const NUMBER_KEYS = Object.keys(NUMBER_LIMITS) as NumberKey[];

/** `AccountUpdate.timezone`. */
const TIMEZONE_PATTERN = /^[A-Za-z0-9_+/-]{1,64}$/;

/** The font names are product names and not translated. */
const FONT_NAMES: Record<Exclude<FontFamily, "system">, string> = {
  jetbrains_mono: "JetBrains Mono",
  fira_code: "Fira Code",
  source_code_pro: "Source Code Pro",
  ibm_plex_mono: "IBM Plex Mono",
};

function isLocale(value: string): value is Locale {
  return Object.hasOwn(LOCALES, value);
}

/** The DOM IDs of the sections (deep-link targets). */
const SECTION = {
  region: "preferences-region",
  display: "preferences-display",
  servers: "preferences-servers",
  console: "preferences-console",
  notices: "preferences-notices",
} as const;

export function AccountPreferencesPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const account = useQuery(accountQueryOptions);
  return (
    <>
      <PageHeader title={t`Account preferences`} meta={user?.username} tabs={<AccountNav />} />
      {/* One loading and one error state for the page: every section reads the same account. */}
      <QueryFrame
        query={account}
        loadingLabel={t`Loading your preferences…`}
        errorTitle={t`Your preferences could not be loaded`}
      >
        {(data) => <PreferencesForm account={data} />}
      </QueryFrame>
    </>
  );
}

interface Draft {
  language: Locale;
  timezone: string;
  navigation: Navigation;
  content_width: ContentWidth;
  button_style: ButtonStyle;
  dashboard_layout: ServerListLayout;
  servers_per_page: string;
  redirect_to_admin: boolean;
  console_font_family: FontFamily;
  use_custom_console_font: boolean;
  console_font_size: string;
  console_scrollback: string;
  graph_period_minutes: string;
  units: UnitsChoice;
  security_notices: boolean;
}

function draftOf(account: Account): Draft {
  const preferences = account.preferences;
  return {
    language: account.language,
    timezone: account.timezone,
    navigation: preferences.navigation,
    content_width: preferences.content_width ?? "default",
    button_style: preferences.button_style ?? "unset",
    dashboard_layout: serverListLayoutOf(preferences),
    servers_per_page: String(serversPerPageOf(preferences)),
    redirect_to_admin: preferences.redirect_to_admin ?? false,
    use_custom_console_font: preferences.use_custom_console_font ?? false,
    console_font_family: preferences.console_font_family,
    console_font_size: String(preferences.console_font_size),
    console_scrollback: String(preferences.console_scrollback),
    graph_period_minutes: String(preferences.graph_period_minutes),
    units: preferences.units ?? "instance",
    security_notices: account.security_notices,
  };
}

/** The fields of `draft` that differ from `saved` (the save bar's count). */
function changedFields(draft: Draft, saved: Draft): (keyof Draft)[] {
  return (Object.keys(draft) as (keyof Draft)[]).filter((key) => draft[key] !== saved[key]);
}

type FieldError = "choose_zone" | "unknown_zone" | "language" | "range" | "option" | "font";

/** Whether `body` changes something the app does not apply yet. */
function changesUnapplied(body: PreferencesUpdate): boolean {
  return [...NOT_APPLIED_YET].some((key) => body[key] !== undefined);
}

/** The digit group separator of `locale` ("." in German, "," in English). */
function groupSeparator(locale: string): string {
  return (
    new Intl.NumberFormat(locale).formatToParts(10_000).find((part) => part.type === "group")
      ?.value ?? ""
  );
}

/** A whole number in a range, or undefined; the locale's group separator is allowed ("5.000"). */
export function wholeNumber(
  text: string,
  min: number,
  max: number,
  locale: string,
): number | undefined {
  const separator = groupSeparator(locale);
  let trimmed = text.trim().replaceAll(/[\s\u00a0\u202f]/g, "");
  if (separator !== "") trimmed = trimmed.replaceAll(separator, "");
  if (!/^\d{1,7}$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value >= min && value <= max ? value : undefined;
}

/** The pointer of a draft field in `AccountUpdate`. */
function pointerOf(key: keyof Draft): string {
  if (key === "language" || key === "timezone" || key === "security_notices") return `/${key}`;
  return `/preferences/${key}`;
}

const FONT_POINTER = pointerOf("use_custom_console_font");

/** The order on the page: the first wrong field takes the focus. */
const FIELD_ORDER: readonly (keyof Draft)[] = [
  "navigation",
  "content_width",
  "button_style",
  "units",
  "graph_period_minutes",
  "dashboard_layout",
  "servers_per_page",
  "redirect_to_admin",
  "language",
  "timezone",
  "console_font_family",
  "use_custom_console_font",
  "console_font_size",
  "console_scrollback",
  "security_notices",
];

function PreferencesForm({ account }: { account: Account }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const user = useCurrentUser();
  const [saved, setSaved] = useState<Draft>(() => draftOf(account));
  const [draft, setDraft] = useState<Draft>(saved);
  const [errors, setErrors] = useState<Map<string, FieldError>>(new Map());
  const [status, setStatus] = useState<SaveBarStatus>({ kind: "idle" });
  const hasFont = account.preferences.has_custom_console_font === true;
  const [hadFont, setHadFont] = useState(hasFont);
  // Without a font the panel turns its use off, whoever removed it (this page,
  // another tab, or the panel's answer to a save): a later upload starts there.
  if (!hasFont && (saved.use_custom_console_font || draft.use_custom_console_font)) {
    setSaved({ ...saved, use_custom_console_font: false });
    setDraft({ ...draft, use_custom_console_font: false });
  }
  if (hasFont !== hadFont) {
    setHadFont(hasFont);
    // A font is there again: what the panel refused for the missing one is answered.
    if (hasFont && errors.has(FONT_POINTER)) {
      const others = new Map(errors);
      others.delete(FONT_POINTER);
      setErrors(others);
      if (others.size === 0) setStatus({ kind: "idle" });
    }
  }
  const [pending, setPending] = useState(false);
  const pendingRef = useRef(false);
  const focusAfter = useRef<keyof Draft | undefined>(undefined);
  /** Counts the changes of the font, so that a save knows one happened meanwhile. */
  const fontChanges = useRef(0);
  const device = browserTimeZone();
  const changed = changedFields(draft, saved);
  useUnsavedChangesGuard(changed.length > 0);

  const controlId = (key: keyof Draft) => `${id}-${key}`;
  const fontUploadId = `${controlId("use_custom_console_font")}-upload`;
  const focusField = (key: keyof Draft) => {
    if (key === "language" || key === "navigation" || key === "dashboard_layout") {
      document.querySelector<HTMLInputElement>(`[name="${controlId(key)}"]:checked`)?.focus();
    } else {
      document.getElementById(controlId(key))?.focus();
    }
  };

  // The bar hides after a save or a discard: focus goes back to the first
  // field that was changed instead of falling to <body> (WCAG 2.4.3).
  useEffect(() => {
    if (changed.length > 0 || focusAfter.current === undefined) return;
    const key = focusAfter.current;
    focusAfter.current = undefined;
    focusField(key);
  });

  function change<K extends keyof Draft>(key: K, value: Draft[K]) {
    setStatus({ kind: "idle" });
    setDraft((current) => ({ ...current, [key]: value }));
    const pointer = pointerOf(key);
    if (errors.has(pointer)) {
      setErrors((current) => {
        const next = new Map(current);
        next.delete(pointer);
        return next;
      });
    }
  }

  const limitsOf = (key: NumberKey) => ({
    min: i18n.number(NUMBER_LIMITS[key].min),
    max: i18n.number(NUMBER_LIMITS[key].max),
  });

  // Field texts are made at render time, so they follow a language switch (F6).
  const errorText = (key: keyof Draft): string | undefined => {
    const reason = errors.get(pointerOf(key));
    switch (reason) {
      case undefined:
        return undefined;
      case "choose_zone":
        return t`Choose a time zone from the list.`;
      case "unknown_zone":
        return t`The panel does not know this time zone. Choose another one from the list.`;
      case "language":
        return t`Choose one of the listed languages.`;
      case "option":
        return t`Choose one of the listed options.`;
      case "font":
        return t`Your uploaded font is no longer there. Upload it again to use it.`;
      case "range": {
        if (key === "console_font_size") {
          const { min, max } = limitsOf(key);
          return t`Enter a whole number of pixels from ${min} to ${max}.`;
        }
        if (key === "console_scrollback") {
          const { min, max } = limitsOf(key);
          return t`Enter a whole number of lines from ${min} to ${max}.`;
        }
        if (key === "graph_period_minutes") {
          const { min, max } = limitsOf(key);
          return t`Enter a whole number of minutes from ${min} to ${max}.`;
        }
        if (key === "servers_per_page") {
          const { min, max } = limitsOf(key);
          return t`Enter a whole number of servers from ${min} to ${max}.`;
        }
        return t`Choose one of the listed options.`;
      }
    }
  };

  function fail(found: Map<string, FieldError>) {
    setErrors(found);
    const first = FIELD_ORDER.find((key) => found.has(pointerOf(key)));
    if (first === undefined) return;
    // The switch goes with the font; the way out is a new upload.
    if (found.get(pointerOf(first)) === "font") document.getElementById(fontUploadId)?.focus();
    else focusField(first);
  }

  function discard() {
    if (pendingRef.current) return;
    focusAfter.current = changed[0];
    setDraft(saved);
    setErrors(new Map());
    setStatus({ kind: "saved", text: t`Changes discarded.` });
  }

  function readAccountAgain() {
    void queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
  }

  /** Notes in the account of this tab whether the panel has a font. */
  async function storeFont(uploaded: boolean) {
    // A change in another tab may have started a read of the account: an
    // answer from before the font changed must not undo it here.
    await queryClient.cancelQueries({ queryKey: accountQueryKey, exact: true });
    queryClient.setQueryData<Account>(accountQueryKey, (current) =>
      current === undefined
        ? current
        : {
            ...current,
            preferences: {
              ...current.preferences,
              has_custom_console_font: uploaded,
              ...(uploaded ? {} : { use_custom_console_font: false }),
            },
          },
    );
    // The cancelled read may have carried that other change: ask again.
    readAccountAgain();
  }

  async function save() {
    if (pendingRef.current || changed.length === 0) return;
    setStatus({ kind: "idle" });
    const found = new Map<string, FieldError>();
    if (!TIMEZONE_PATTERN.test(draft.timezone)) found.set("/timezone", "choose_zone");
    const numbers: Partial<Record<NumberKey, number>> = {};
    for (const key of NUMBER_KEYS) {
      const { min, max } = NUMBER_LIMITS[key];
      const value = wholeNumber(draft[key], min, max, i18n.locale);
      if (value === undefined) found.set(`/preferences/${key}`, "range");
      else numbers[key] = value;
    }
    if (found.size > 0) {
      fail(found);
      setStatus({ kind: "failed", text: t`Check the marked fields.` });
      return;
    }
    setErrors(new Map());

    const body: AccountUpdate = {};
    if (draft.language !== saved.language) body.language = draft.language;
    if (draft.timezone !== saved.timezone) body.timezone = draft.timezone;
    if (draft.security_notices !== saved.security_notices) {
      body.security_notices = draft.security_notices;
    }
    const preferences: PreferencesUpdate = {};
    if (draft.navigation !== saved.navigation) preferences.navigation = draft.navigation;
    if (draft.content_width !== saved.content_width) {
      preferences.content_width = draft.content_width;
    }
    if (draft.button_style !== saved.button_style && draft.button_style !== "unset") {
      preferences.button_style = draft.button_style;
    }
    if (draft.dashboard_layout !== saved.dashboard_layout) {
      preferences.dashboard_layout = draft.dashboard_layout;
    }
    if (draft.redirect_to_admin !== saved.redirect_to_admin) {
      preferences.redirect_to_admin = draft.redirect_to_admin;
    }
    if (draft.use_custom_console_font !== saved.use_custom_console_font) {
      preferences.use_custom_console_font = draft.use_custom_console_font;
    }
    if (draft.console_font_family !== saved.console_font_family) {
      preferences.console_font_family = draft.console_font_family;
    }
    for (const key of NUMBER_KEYS) {
      const value = numbers[key];
      if (value !== undefined && value !== Number(saved[key])) preferences[key] = value;
    }
    if (draft.units !== saved.units) {
      preferences.units = draft.units === "instance" ? null : draft.units;
    }
    if (Object.keys(preferences).length > 0) body.preferences = preferences;
    if (Object.keys(body).length === 0) {
      // A reformatted number ("014") is still the same value.
      setDraft(saved);
      return;
    }

    pendingRef.current = true;
    setPending(true);
    const fontBefore = fontChanges.current;
    await attempt(
      async () => {
        const updated = await unwrap(api.PATCH("/api/client/account", { body }));
        // The shell and an open console of this tab read this query; other tabs hear about it.
        queryClient.setQueryData(accountQueryKey, updated);
        // The answer may be older than a font change that ended before it.
        if (fontChanges.current !== fontBefore) readAccountAgain();
        announceAccountChange();
        // Only a language change switches the UI (at once) and is kept in this
        // browser; a save without it leaves the user-menu choice alone (F1).
        // TASK-0187: the status appears in the new language once its catalog is
        // loaded; a catalog that cannot be loaded applies on reload.
        if (body.language !== undefined && isLocale(updated.language)) {
          await activateLocale(updated.language, { persist: true }).catch(() => undefined);
        }
        const next = draftOf(updated);
        focusAfter.current = changed[0];
        setSaved(next);
        setDraft(next);
        const done =
          body.security_notices === false
            ? t`Your preferences were saved. Security notices are off; critical notices are still sent.`
            : t`Your preferences were saved.`;
        setStatus({
          kind: "saved",
          text: changesUnapplied(preferences)
            ? `${done} ${t`Settings marked “Not used yet” take effect with a later version of the panel.`}`
            : done,
        });
      },
      {
        onError: async (error) => {
          const { errors: mapped, unmapped } = pointerErrors(
            error,
            (pointer): FieldError | undefined => {
              if (pointer === "/timezone") return "unknown_zone";
              if (pointer === "/language") return "language";
              if (NUMBER_KEYS.some((k) => pointer === `/preferences/${k}`)) return "range";
              if (pointer === "/preferences/use_custom_console_font") return "font";
              if (pointer.startsWith("/preferences/")) return "option";
              return undefined;
            },
          );
          fail(mapped as Map<string, FieldError>);
          setStatus({
            kind: "failed",
            text:
              mapped.size > 0 && !unmapped
                ? t`The panel did not accept the marked fields.`
                : failureText(
                    i18n,
                    error,
                    t`The preferences could not be saved. Check your connection and try again.`,
                  ),
          });
          // Another tab removed the font: this page says so, and keeps the error.
          if (mapped.has(FONT_POINTER)) await storeFont(false);
        },
        onSettled: () => {
          pendingRef.current = false;
          setPending(false);
        },
      },
    );
  }

  const submit = (event: FormEvent) => {
    event.preventDefault();
    void save();
  };

  /** The font acts at once, outside the save bar; a removal also turns its use off. */
  async function fontChanged(uploaded: boolean) {
    fontChanges.current += 1;
    await storeFont(uploaded);
    announceAccountChange();
  }

  const stored = account.preferences;
  /** The panel knows the TASK-0508 preferences: it always returns the content width then. */
  const extended = stored.content_width !== undefined;
  const isAdmin =
    account.root_admin ||
    user?.adminGrants?.root === true ||
    (user?.adminGrants?.grants.length ?? 0) > 0;
  // Without admin rights the choice has no effect; one that is on stays visible, so it can go off.
  // The row then stays until the page is left: it holds the focus after the save.
  const [adminStartShown, setAdminStartShown] = useState(false);
  const offersAdminStart =
    stored.redirect_to_admin !== undefined &&
    (isAdmin || saved.redirect_to_admin || adminStartShown);
  if (offersAdminStart && !adminStartShown) setAdminStartShown(true);

  const navigationOptions: { value: Navigation; label: string }[] = [
    { value: "sidebar", label: t`Sidebar on the left` },
    { value: "top", label: t`Bar at the top` },
    ...(extended || saved.navigation === "mixed"
      ? [{ value: "mixed" as const, label: t`Top bar and sidebar` }]
      : []),
  ];
  const widthOptions: { value: ContentWidth; label: string }[] = [
    { value: "default", label: t`Default` },
    { value: "narrow", label: t`Narrow` },
    { value: "wide", label: t`Wide` },
    { value: "full", label: t`Full window width` },
  ];
  const buttonOptions: { value: ButtonStyle; label: string }[] = [
    // The contract cannot go back to "never chosen", so it is gone after the first choice.
    ...(saved.button_style === "unset"
      ? [{ value: "unset" as const, label: t`As designed for each page` }]
      : []),
    { value: "icon", label: t`Icon with its label` },
    { value: "icon_button", label: t`Icon only` },
  ];
  const layoutOptions: { value: ServerListLayout; label: string }[] = [
    { value: "table", label: t`Table` },
    { value: "grid", label: t`Cards` },
  ];
  const fontOptions: { value: FontFamily; label: string }[] = [
    { value: "system", label: t`System monospace font` },
    ...(Object.entries(FONT_NAMES) as [Exclude<FontFamily, "system">, string][]).map(
      ([value, label]) => ({ value, label }),
    ),
  ];
  const unitOptions: { value: UnitsChoice; label: string }[] = [
    { value: "instance", label: t`As set for this panel` },
    { value: "binary", label: t`Binary (KiB, MiB, GiB)` },
    { value: "decimal", label: t`Decimal (kB, MB, GB)` },
  ];

  const dirty = (key: keyof Draft) => draft[key] !== saved[key] || undefined;
  const fieldError = (key: keyof Draft) => {
    const text = errorText(key);
    return text === undefined ? null : (
      <p id={`${controlId(key)}-error`} className="text-sm break-words text-destructive">
        {text}
      </p>
    );
  };
  const describedBy = (key: keyof Draft, ...extra: (string | false)[]) =>
    [...extra, errors.has(pointerOf(key)) && `${controlId(key)}-error`]
      .filter((value): value is string => typeof value === "string")
      .join(" ") || undefined;

  const hintId = (key: keyof Draft) => `${controlId(key)}-hint`;
  /** The effect of a setting, and that the app does not apply it yet. */
  const effect = (key: keyof Draft, text: ReactNode, unapplied?: UnappliedPreference) => (
    <div id={hintId(key)} className="flex min-w-0 flex-col gap-1.5">
      <p>{text}</p>
      {unapplied !== undefined && NOT_APPLIED_YET.has(unapplied) && (
        <NotUsedYet>
          {t`Not used yet: your choice is saved, and a later version of the panel applies it.`}
        </NotUsedYet>
      )}
    </div>
  );

  const radioRow = <K extends "language" | "navigation" | "dashboard_layout">(
    key: K,
    label: string,
    options: { value: Draft[K]; label: string; lang?: string }[],
    description?: ReactNode,
  ) => {
    const labelId = `${controlId(key)}-label`;
    const error = errorText(key);
    return (
      <SettingsRow
        data-dirty={dirty(key)}
        label={
          <span id={labelId} className="text-sm leading-snug font-medium">
            {label}
          </span>
        }
        description={description}
      >
        <div
          role="radiogroup"
          aria-labelledby={labelId}
          aria-describedby={describedBy(key, description !== undefined && hintId(key))}
          className="flex flex-wrap gap-x-6 gap-y-1"
        >
          {options.map((option) => (
            <label
              key={option.value}
              className="flex min-h-6 items-center gap-2 text-sm pointer-coarse:min-h-11"
              lang={option.lang}
            >
              <input
                type="radio"
                name={controlId(key)}
                value={option.value}
                checked={draft[key] === option.value}
                onChange={() => change(key, option.value)}
                className={checkboxClass}
                aria-invalid={error !== undefined}
              />
              <span className="min-w-0 break-words">{option.label}</span>
            </label>
          ))}
        </div>
        {fieldError(key)}
      </SettingsRow>
    );
  };

  const selectRow = <K extends "console_font_family" | "units" | "content_width" | "button_style">(
    key: K,
    label: string,
    options: { value: Draft[K]; label: string }[],
    description?: ReactNode,
  ) => (
    <SettingsRow
      data-dirty={dirty(key)}
      label={
        <Label htmlFor={controlId(key)} className="leading-snug">
          {label}
        </Label>
      }
      description={description}
    >
      {/* TASK-0438: the same trigger as the time zone combobox next to it
          (h-10, edge, a 40 px chevron box on the right); the surface stays
          the app's one control surface (selectClass). */}
      <div className="relative w-full max-w-sm min-w-0">
        <select
          id={controlId(key)}
          className={cn(selectClass, "appearance-none pr-10")}
          value={draft[key]}
          onChange={(event) => change(key, event.currentTarget.value as Draft[K])}
          aria-invalid={errors.has(pointerOf(key))}
          aria-describedby={describedBy(key, description !== undefined && hintId(key))}
        >
          {options.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        <ChevronDownIcon
          aria-hidden="true"
          className="pointer-events-none absolute top-3 right-3 size-4 text-muted-foreground"
        />
      </div>
      {fieldError(key)}
    </SettingsRow>
  );

  const numberRow = (key: NumberKey, label: string, hint: string) => (
    <SettingsRow
      data-dirty={dirty(key)}
      label={
        <Label htmlFor={controlId(key)} className="leading-snug">
          {label}
        </Label>
      }
      description={<p id={`${controlId(key)}-hint`}>{hint}</p>}
    >
      <Input
        id={controlId(key)}
        name={key}
        type="text"
        inputMode="numeric"
        autoComplete="off"
        className="h-10 max-w-40 tabular-nums"
        value={draft[key]}
        onChange={(event) => change(key, event.currentTarget.value)}
        aria-invalid={errors.has(pointerOf(key))}
        aria-describedby={describedBy(key, `${controlId(key)}-hint`)}
      />
      {fieldError(key)}
    </SettingsRow>
  );

  const toggleRow = (
    key: "redirect_to_admin" | "use_custom_console_font",
    label: string,
    description: ReactNode,
  ) => (
    <SettingsRow
      data-dirty={dirty(key)}
      label={
        <Label htmlFor={controlId(key)} className="leading-snug break-words">
          {label}
        </Label>
      }
      description={description}
      toggle={
        <SettingsToggle
          id={controlId(key)}
          checked={draft[key]}
          onChange={(event) => change(key, event.currentTarget.checked)}
          aria-invalid={errors.has(pointerOf(key))}
          aria-describedby={describedBy(key, hintId(key))}
        />
      }
    >
      {fieldError(key)}
    </SettingsRow>
  );

  const timezoneError = errorText("timezone");
  return (
    <div className="flex min-w-0 flex-col gap-5">
      <form noValidate onSubmit={submit} className="min-w-0">
        <AccountColumns
          first={
            <>
              <SettingsSection
                id={SECTION.display}
                title={t`Display`}
                description={<Trans>The layout of the panel and the graphs.</Trans>}
              >
                {radioRow(
                  "navigation",
                  t`Navigation`,
                  navigationOptions,
                  effect(
                    "navigation",
                    !extended
                      ? t`Where the main navigation sits on wide screens.`
                      : isAdmin
                        ? t`Where the main navigation sits on wide screens. “Top bar and sidebar” keeps the everyday pages at the top and the admin pages at the side.`
                        : t`Where the main navigation sits on wide screens. “Top bar and sidebar” shows you only the bar, because your account has no admin pages.`,
                  ),
                )}
                {extended &&
                  selectRow(
                    "content_width",
                    t`Content width`,
                    widthOptions,
                    effect(
                      "content_width",
                      t`How much of a wide screen the pages fill. The wider choices differ from the default only on very large screens.`,
                    ),
                  )}
                {extended &&
                  selectRow(
                    "button_style",
                    t`Button style`,
                    buttonOptions,
                    effect(
                      "button_style",
                      t`Whether buttons with an icon also show their label. With “Icon only” it appears when you point at the button or reach it with the keyboard. Dangerous actions, dialogs and touch screens always show it.`,
                    ),
                  )}
                {selectRow(
                  "units",
                  t`Units for memory and disk sizes`,
                  unitOptions,
                  effect(
                    "units",
                    t`Binary sizes count in steps of 1,024, decimal ones in steps of 1,000.`,
                  ),
                )}
                {numberRow(
                  "graph_period_minutes",
                  t`Period of the resource graphs in minutes`,
                  t`From ${limitsOf("graph_period_minutes").min} to ${limitsOf("graph_period_minutes").max}.`,
                )}
              </SettingsSection>
              {extended && (
                <SettingsSection
                  id={SECTION.servers}
                  title={t`Server list`}
                  description={
                    offersAdminStart ? (
                      <Trans>How your servers are listed and where you start.</Trans>
                    ) : (
                      <Trans>How your servers are listed.</Trans>
                    )
                  }
                >
                  {radioRow(
                    "dashboard_layout",
                    t`Layout`,
                    layoutOptions,
                    effect(
                      "dashboard_layout",
                      t`Shows your servers as rows or as cards. The switch above the server list changes the same setting.`,
                    ),
                  )}
                  {numberRow(
                    "servers_per_page",
                    t`Servers per page`,
                    t`How many servers the list loads at once, from ${limitsOf("servers_per_page").min} to ${limitsOf("servers_per_page").max}.`,
                  )}
                  {offersAdminStart &&
                    toggleRow(
                      "redirect_to_admin",
                      t`Start in the admin area`,
                      effect(
                        "redirect_to_admin",
                        isAdmin
                          ? t`After you sign in, the panel opens the admin area instead of your servers. A link you came from still opens its page.`
                          : t`It has no effect for you, because your account has no admin rights any more.`,
                      ),
                    )}
                </SettingsSection>
              )}
            </>
          }
          second={
            <>
              <SettingsSection
                id={SECTION.region}
                title={t`Language and time zone`}
                description={
                  <Trans>
                    The language of the panel and of the emails it sends you, and the time zone for
                    times shown to you.
                  </Trans>
                }
              >
                {radioRow(
                  "language",
                  t`Language`,
                  (Object.entries(LOCALES) as [Locale, string][]).map(([code, name]) => ({
                    value: code,
                    label: name,
                    lang: code,
                  })),
                )}
                <SettingsRow
                  data-dirty={dirty("timezone")}
                  label={
                    <Label htmlFor={controlId("timezone")}>
                      <Trans>Time zone</Trans>
                    </Label>
                  }
                  description={
                    <p id={`${controlId("timezone")}-hint`}>
                      <Trans>
                        Search by city, region or UTC offset, for example Vienna, Europe or GMT+1.
                        German city names such as Wien work too.
                      </Trans>
                    </p>
                  }
                >
                  <TimezoneCombobox
                    id={controlId("timezone")}
                    value={draft.timezone}
                    onChange={(zone) => change("timezone", zone)}
                    invalid={timezoneError !== undefined}
                    describedBy={describedBy("timezone", `${controlId("timezone")}-hint`)}
                  />
                  {fieldError("timezone")}
                  {device !== draft.timezone && (
                    <Button
                      size="wrap"
                      type="button"
                      variant="ghost"
                      className="-ml-2.5 self-start break-words text-muted-foreground hover:text-foreground"
                      onClick={() => change("timezone", device)}
                    >
                      <Trans>
                        Use the time zone of this device (<span translate="no">{device}</span>)
                      </Trans>
                    </Button>
                  )}
                </SettingsRow>
              </SettingsSection>
              <SettingsSection
                id={SECTION.console}
                title={t`Server console`}
                description={<Trans>How the console of your servers shows its output.</Trans>}
              >
                {selectRow("console_font_family", t`Font`, fontOptions)}
                {stored.has_custom_console_font !== undefined && (
                  <ConsoleFontRow
                    uploaded={stored.has_custom_console_font}
                    uploadId={fontUploadId}
                    problem={hasFont ? undefined : errorText("use_custom_console_font")}
                    onChanged={fontChanged}
                    {...(NOT_APPLIED_YET.has("use_custom_console_font") && {
                      note: (
                        <NotUsedYet>
                          {t`Not used yet: the console shows the font from the list until a later version applies yours.`}
                        </NotUsedYet>
                      ),
                    })}
                  />
                )}
                {hasFont &&
                  toggleRow(
                    "use_custom_console_font",
                    t`Use your own font`,
                    effect(
                      "use_custom_console_font",
                      t`The console shows your uploaded font. If it cannot be loaded, the font from the list takes its place.`,
                      "use_custom_console_font",
                    ),
                  )}
                {numberRow(
                  "console_font_size",
                  t`Font size in pixels`,
                  t`From ${limitsOf("console_font_size").min} to ${limitsOf("console_font_size").max}.`,
                )}
                {numberRow(
                  "console_scrollback",
                  t`Lines kept for scrolling back`,
                  t`From ${limitsOf("console_scrollback").min} to ${limitsOf("console_scrollback").max}. More lines use more memory in the browser.`,
                )}
              </SettingsSection>
              <SettingsSection
                id={SECTION.notices}
                title={t`Security notices`}
                description={<Trans>Emails about changes to how you sign in.</Trans>}
              >
                <SettingsRow
                  data-dirty={dirty("security_notices")}
                  label={
                    <Label
                      htmlFor={controlId("security_notices")}
                      className="leading-snug break-words"
                    >
                      <Trans>Email me when my sign-in changes</Trans>
                    </Label>
                  }
                  description={
                    <p id={`${controlId("security_notices")}-hint`}>
                      <Trans>
                        For example when a second factor is added or removed, or when the email
                        address of the account changes. Notices about a suspicious passkey or a used
                        recovery code are always sent.
                      </Trans>
                    </p>
                  }
                  toggle={
                    <SettingsToggle
                      id={controlId("security_notices")}
                      checked={draft.security_notices}
                      onChange={(event) => change("security_notices", event.currentTarget.checked)}
                      aria-describedby={`${controlId("security_notices")}-hint`}
                    />
                  }
                />
              </SettingsSection>
            </>
          }
        />
        {/* Enter in a field saves; the visible action is the save bar. */}
        <button type="submit" hidden />
      </form>
      <SettingsSaveBar
        changes={changed.length}
        pending={pending}
        status={status}
        onSave={() => void save()}
        onDiscard={discard}
      />
    </div>
  );
}

/** Marks a setting that the account keeps but the app does not apply yet. */
function NotUsedYet({ children }: { children: ReactNode }) {
  return (
    <p className="flex min-w-0 items-start gap-1.5 text-foreground">
      <ClockIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <span className="min-w-0 break-words">{children}</span>
    </p>
  );
}
