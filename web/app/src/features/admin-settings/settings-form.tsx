// One form of catalog keys (SPEC-0008 D20, P-BASE-04): every control is built
// from the key's catalog entry (type, bounds, enum values, secret flag); the
// current value, its source and the lock come from the panel. Locked keys
// (set through the environment) are shown read-only with their variable;
// secrets are write-only (only `has_value` is shown, an empty field keeps
// the stored value). Saving sends only the changed keys; `null` resets a key
// to its default (or removes a stored secret).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { EyeIcon, LockIcon, RotateCcwIcon, ShieldAlertIcon, Undo2Icon } from "lucide-react";
import {
  createContext,
  type FormEvent,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import {
  type SaveBarStatus,
  SettingsRow,
  SettingsSaveBar,
  SettingsSection,
  SettingsToggle,
} from "@/components/layout/settings-layout";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { DisclosureSummary } from "@/features/admin/admin-ui";
import { useDirtyForms } from "@/features/admin-settings/settings-frame";
import { offeredValues } from "@/features/admin-settings/settings-groups";
import {
  type CatalogEntry,
  catalogEntry,
  checkDraft,
  type Draft,
  findSetting,
  isChange,
  pointerKey,
  type Setting,
  type SettingKey,
  type SettingsList,
  type SettingsUpdate,
  settingsKeys,
  shownValue,
  wireValue,
} from "@/features/admin-settings/settings-model";
import { useSettingText } from "@/features/admin-settings/settings-text";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { selectClass } from "@/features/eggs/form-fields";
import { Pill } from "@/features/resources/resource-ui";
import { ApiError, api, unwrap } from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** Keys the panel shows but never writes (SPEC-0012 D49(2)). */
const DISPLAY_ONLY_KEYS: ReadonlySet<string> = new Set(["update.base_url"]);

/** The DOM ID of a key's control in the form `formId`. */
export function controlId(formId: string, key: SettingKey): string {
  return `${formId}-${key.replaceAll(".", "-")}`;
}

/** Focuses a control; a closed disclosure around it opens first (its fields take no focus). */
function focusControl(id: string) {
  const control = document.getElementById(id);
  const closed = control?.closest<HTMLDetailsElement>("details:not([open])");
  if (closed !== null && closed !== undefined) closed.open = true;
  control?.focus();
}

/** The page-wide drafts of every settings section (one save bar per page). */
interface SettingsDrafts {
  /** The prefix of every control ID on the page. */
  formId: string;
  drafts: ReadonlyMap<SettingKey, Draft>;
  errors: ReadonlyMap<SettingKey, string>;
  canManage: boolean;
  setDraft: (key: SettingKey, draft: Draft | undefined) => void;
  submit: () => void;
}

const SettingsDraftsContext = createContext<SettingsDrafts | undefined>(undefined);

function useSettingsDrafts(): SettingsDrafts {
  const value = useContext(SettingsDraftsContext);
  if (value === undefined) throw new Error("SettingsForm needs a SettingsDraftScope");
  return value;
}

/** What the control of a non-secret key shows right now, unsaved changes included. */
export function useShownSetting(settings: SettingsList, key: SettingKey): string | boolean {
  const { drafts } = useSettingsDrafts();
  return shownValue(catalogEntry(key), findSetting(settings, key), drafts.get(key));
}

/**
 * The drafts of every catalog key on a page and its one save bar (P-11): a
 * change anywhere shows "n unsaved changes · Discard · Save"; Save sends all
 * changed keys in one PATCH (sudo once if a root-only key is among them).
 */
export function SettingsDraftScope({
  keys,
  settings,
  children,
}: {
  /** Every catalog key the page shows, in page order (focus order of errors). */
  keys: readonly SettingKey[];
  settings: SettingsList;
  children: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const { setDirty } = useDirtyForms();
  const settingText = useSettingText();
  const sudo = useSudo();
  // SPEC-0010 D53: without admin.settings.manage the page is read-only; the
  // panel still refuses every write it was not granted (S-01).
  const canManage = canPerform(useCurrentUser(), "admin.settings.manage");
  const [drafts, setDrafts] = useState<ReadonlyMap<SettingKey, Draft>>(new Map());
  const [errors, setErrors] = useState<ReadonlyMap<SettingKey, string>>(new Map());
  const [status, setStatus] = useState<SaveBarStatus>({ kind: "idle" });
  const [pending, setPending] = useState(false);
  const pendingRef = useRef(false);
  const focusAfterErrors = useRef(false);
  const focusAfterSave = useRef<SettingKey | undefined>(undefined);

  const changed = keys.filter((key) =>
    isChange(catalogEntry(key), findSetting(settings, key), drafts.get(key)),
  );
  const dirty = changed.length > 0;
  useEffect(() => {
    setDirty("settings", dirty && !pending);
  }, [setDirty, dirty, pending]);
  useEffect(() => () => setDirty("settings", false), [setDirty]);

  // A key that is locked now (for example after a 409 setting_locked and the
  // refetch) loses its draft: the field shows the environment's value and no
  // later save sends the stale draft again.
  useEffect(() => {
    const stale = [...drafts.keys()].filter((key) => findSetting(settings, key)?.locked === true);
    if (stale.length === 0) return;
    setDrafts((current) => {
      const next = new Map(current);
      for (const key of stale) next.delete(key);
      return next;
    });
  }, [drafts, settings]);

  useEffect(() => {
    if (!focusAfterErrors.current || errors.size === 0) return;
    focusAfterErrors.current = false;
    const first = keys.find((key) => errors.has(key));
    if (first !== undefined) focusControl(controlId(formId, first));
  }, [errors, keys, formId]);

  // The bar hides after a save or a discard; focus goes back to the first
  // field that was changed instead of falling to <body> (WCAG 2.4.3).
  useEffect(() => {
    if (dirty || focusAfterSave.current === undefined) return;
    const key = focusAfterSave.current;
    focusAfterSave.current = undefined;
    focusControl(controlId(formId, key));
  }, [dirty, formId]);

  function setDraft(key: SettingKey, draft: Draft | undefined) {
    setStatus({ kind: "idle" });
    setDrafts((current) => {
      const next = new Map(current);
      if (draft === undefined) next.delete(key);
      else next.set(key, draft);
      return next;
    });
    if (errors.has(key)) {
      setErrors((current) => {
        const next = new Map(current);
        next.delete(key);
        return next;
      });
    }
  }

  function showErrors(found: ReadonlyMap<SettingKey, string>) {
    focusAfterErrors.current = true;
    setErrors(found);
  }

  function discard() {
    if (pendingRef.current) return;
    focusAfterSave.current = changed[0];
    setDrafts(new Map());
    setErrors(new Map());
    setStatus({ kind: "saved", text: t`Changes discarded.` });
  }

  async function save() {
    if (pendingRef.current || !dirty) return;
    setStatus({ kind: "idle" });
    const local = new Map<SettingKey, string>();
    const values: Record<string, string | number | boolean | null> = {};
    for (const key of changed) {
      const entry = catalogEntry(key);
      const draft = drafts.get(key);
      if (draft === undefined) continue;
      const problem = checkDraft(entry, draft);
      if (problem !== undefined) local.set(key, settingText.problem(entry, problem));
      else values[key] = wireValue(entry, draft);
    }
    if (local.size > 0) {
      showErrors(local);
      setStatus({ kind: "failed", text: t`Check the marked fields.` });
      return;
    }
    setErrors(new Map());
    pendingRef.current = true;
    setPending(true);
    try {
      // Root-only keys (SPEC-0009 D49, e.g. the captcha) need sudo mode: after
      // a sudo_required answer the sudo dialog asks and the save runs once more.
      const result = await sudo.run(() =>
        unwrap(
          api.PATCH("/api/application/settings", {
            // Built from catalog keys and checked per entry type above; the
            // generated type lists each key with its own value type.
            body: { values: values as SettingsUpdate },
          }),
        ),
      );
      queryClient.setQueryData(settingsKeys.all, result);
      focusAfterSave.current = changed[0];
      setDrafts(new Map());
      setStatus({ kind: "saved", text: t`Settings saved.` });
    } catch (error) {
      if (error instanceof SudoCancelled) {
        setStatus({ kind: "failed", text: t`Not saved: your identity was not confirmed.` });
        return;
      }
      // The panel's own reason per field pointer (its error code), never a
      // reason guessed from the field type.
      const fields = pointerErrors(error, (pointer, code) =>
        pointerKey(pointer, keys) === undefined ? undefined : problemMessage(i18n, code),
      );
      const mapped = new Map<SettingKey, string>();
      for (const [pointer, text] of fields.errors) {
        const key = pointerKey(pointer, keys);
        if (key !== undefined) mapped.set(key, text);
      }
      if (error instanceof ApiError && error.code === "setting_locked") {
        // Locked keys drop their drafts once the refetch shows the lock.
        setErrors(mapped);
        setStatus({
          kind: "failed",
          text: t`A setting was locked by an environment variable in the meantime. The page now shows the current values; your other changes are still here.`,
        });
        await queryClient.invalidateQueries({ queryKey: settingsKeys.all });
      } else if (mapped.size > 0) {
        showErrors(mapped);
        setStatus({
          kind: "failed",
          text: fields.unmapped
            ? failureText(i18n, error, t`The settings could not be saved. Try again.`)
            : t`The panel did not accept the marked fields.`,
        });
      } else {
        setStatus({
          kind: "failed",
          text: failureText(
            i18n,
            error,
            t`The settings could not be saved. Check your connection and try again.`,
          ),
        });
      }
    } finally {
      pendingRef.current = false;
      setPending(false);
    }
  }

  const value: SettingsDrafts = {
    formId,
    drafts,
    errors,
    canManage,
    setDraft,
    submit: () => void save(),
  };
  return (
    <SettingsDraftsContext value={value}>
      {!canManage && (
        <Alert data-settings="read-only">
          <EyeIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You can view these settings but not change them.</Trans>
          </AlertDescription>
        </Alert>
      )}
      {children}
      {canManage && (
        <SettingsSaveBar
          changes={changed.length}
          pending={pending}
          status={status}
          onSave={() => void save()}
          onDiscard={discard}
        />
      )}
    </SettingsDraftsContext>
  );
}

/**
 * One section of catalog keys: a heading, its description and one row per
 * key. It is a `<form>`, so Enter in a field saves the page's changes.
 */
export function SettingsForm({
  form,
  title,
  description,
  keys,
  settings,
  columns,
  more,
}: {
  /** The section's name; its DOM ID is `settings-<form>` (the nav target). */
  form: string;
  title: string;
  description?: ReactNode;
  keys: readonly SettingKey[];
  settings: SettingsList;
  /** Two columns in a wide panel: for short rows such as a list of switches. */
  columns?: boolean;
  /** Keys that do not count right now, behind a disclosure after the others. */
  more?: { label: ReactNode; keys: readonly SettingKey[] };
}) {
  const scope = useSettingsDrafts();
  const field = (key: SettingKey) => (
    <SettingField
      key={key}
      formId={scope.formId}
      entry={catalogEntry(key)}
      setting={findSetting(settings, key)}
      draft={scope.drafts.get(key)}
      error={scope.errors.get(key)}
      onDraft={(draft) => scope.setDraft(key, draft)}
      readOnly={!scope.canManage}
    />
  );
  return (
    <SettingsSection id={`settings-${form}`} title={title} description={description}>
      <form
        className="flex min-w-0 flex-col divide-y"
        onSubmit={(event: FormEvent) => {
          event.preventDefault();
          scope.submit();
        }}
        noValidate
        aria-label={title}
      >
        {/* Enter in a text field submits; the visible action is the save bar.
            First, so that the last row is the last child and draws no hairline. */}
        <button type="submit" hidden />
        {columns === true ? (
          <div className="grid min-w-0 @4xl/settings:grid-cols-2">
            {keys.map((key, index) => (
              // Each cell is its own panel for the row's container query.
              <div
                key={key}
                className={cn(
                  "@container/settings min-w-0",
                  index > 0 && "border-t",
                  index === 1 && "@4xl/settings:border-t-0",
                  index % 2 === 0 && "@4xl/settings:border-r",
                )}
              >
                {field(key)}
              </div>
            ))}
          </div>
        ) : (
          keys.map(field)
        )}
        {more !== undefined && more.keys.length > 0 && (
          <MoreSettings label={more.label} keys={more.keys} settings={settings}>
            {more.keys.map(field)}
          </MoreSettings>
        )}
      </form>
    </SettingsSection>
  );
}

/**
 * Fields that do not count right now, closed so that the form shows what
 * matters. It opens by itself, and only then, when one of them has a stored
 * value, an unsaved change or a new error, so nothing hides in it unseen.
 */
function MoreSettings({
  label,
  keys,
  settings,
  children,
}: {
  label: ReactNode;
  keys: readonly SettingKey[];
  settings: SettingsList;
  children: ReactNode;
}) {
  const { drafts, errors } = useSettingsDrafts();
  const notable = keys.filter((key) => {
    const setting = findSetting(settings, key);
    return (setting !== undefined && setting.source !== "default") || drafts.has(key);
  });
  const [open, setOpen] = useState(notable.length > 0);
  const [seen, setSeen] = useState({ notable, errors });
  // Compared while rendering, so the fields are there before an error takes the focus.
  const changed = notable.join(" ") !== seen.notable.join(" ") || errors !== seen.errors;
  if (changed) {
    setSeen({ notable, errors });
    const added = notable.some((key) => !seen.notable.includes(key));
    const failed = errors !== seen.errors && keys.some((key) => errors.has(key));
    if (added || failed) setOpen(true);
  }
  return (
    <details
      className="group/disclosure min-w-0"
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
      data-more-settings=""
    >
      <DisclosureSummary className="mx-4 my-1.5 sm:mx-[1.4375rem]">{label}</DisclosureSummary>
      <div className="flex min-w-0 flex-col divide-y border-t">{children}</div>
    </details>
  );
}

const lockedFieldClass =
  "bg-muted text-muted-foreground hover:border-input dark:bg-muted cursor-default";

function describedBy(...ids: (string | false | undefined)[]): string | undefined {
  const list = ids.filter((value): value is string => typeof value === "string");
  return list.length > 0 ? list.join(" ") : undefined;
}

function SettingField({
  formId,
  entry,
  setting,
  draft,
  error,
  onDraft,
  readOnly,
}: {
  formId: string;
  entry: CatalogEntry;
  setting: Setting | undefined;
  draft: Draft | undefined;
  error: string | undefined;
  onDraft: (draft: Draft | undefined) => void;
  readOnly: boolean;
}) {
  const { t, i18n } = useLingui();
  const settingText = useSettingText();
  const currentUser = useCurrentUser();
  const { label, hint } = settingText.text(entry.key);
  const id = controlId(formId, entry.key);
  const hintId = `${id}-hint`;
  const lockId = `${id}-lock`;
  const resetId = `${id}-reset`;
  const errorId = `${id}-error`;
  const envLocked = setting?.locked === true;
  // SPEC-0009 D49, D84: an auth-trust key only a root admin may change; others see it read-only.
  // SPEC-0012 D49(2) (TASK-0118): the release source is root-side (update.env);
  // the panel shows its value read-only, even to root admins.
  const displayOnly = !envLocked && DISPLAY_ONLY_KEYS.has(entry.key);
  const rootOnly = !displayOnly && setting?.root_only === true && currentUser?.root_admin !== true;
  const rootOnlyId = `${id}-root-only`;
  const displayOnlyId = `${id}-display-only`;
  const locked = envLocked || rootOnly || displayOnly || readOnly;
  const custom = setting?.source === "database";
  const resettable = custom && entry.key !== "app.public_url";
  const resetting = draft === null;
  const canReset =
    !locked && !resetting && resettable && (!entry.secret || setting?.has_value === true);
  const shown = shownValue(entry, setting, draft);
  // WCAG 2.4.3: Reset and Remove swap with Undo, so the focus follows to the
  // button that replaces the one just pressed instead of falling to <body>.
  const undoRef = useRef<HTMLButtonElement>(null);
  const resetRef = useRef<HTMLButtonElement>(null);
  const focusAfter = useRef<"undo" | "reset" | undefined>(undefined);
  useEffect(() => {
    const target = focusAfter.current;
    focusAfter.current = undefined;
    if (target === "undo" && resetting) undoRef.current?.focus();
    if (target === "reset" && !resetting) {
      (resetRef.current ?? document.getElementById(id))?.focus();
    }
  }, [resetting, id]);
  const n = (value: number | undefined) =>
    value === undefined ? "" : new Intl.NumberFormat(i18n.locale).format(value);
  const rangeHint =
    entry.type === "int" && entry.min !== undefined && entry.max !== undefined
      ? t`From ${n(entry.min)} to ${n(entry.max)}.`
      : undefined;
  const fullHint = [hint, rangeHint].filter((part) => part !== undefined).join(" ");
  const described = describedBy(
    fullHint !== "" && hintId,
    entry.secret && `${id}-stored`,
    envLocked && lockId,
    rootOnly && rootOnlyId,
    displayOnly && displayOnlyId,
    resetting && resetId,
    error !== undefined && errorId,
  );
  const defaultText =
    entry.type === "bool"
      ? entry.default === true
        ? t`on`
        : t`off`
      : entry.type === "enum"
        ? settingText.enumLabel(entry.key, String(entry.default))
        : String(entry.default) === ""
          ? t`empty`
          : String(entry.default);

  const pills = (
    <span className="flex flex-wrap gap-1.5">
      {displayOnly && (
        <Pill
          icon={<LockIcon aria-hidden="true" className="size-3 shrink-0" />}
          data-badge="display-only"
        >
          {t`Read only`}
        </Pill>
      )}
      {!envLocked && rootOnly && (
        <Pill
          icon={<LockIcon aria-hidden="true" className="size-3 shrink-0" />}
          data-badge="root-only"
        >
          {t`Root admins only`}
        </Pill>
      )}
      {envLocked && (
        <Pill
          tone="warn"
          icon={<LockIcon aria-hidden="true" className="size-3 shrink-0" />}
          data-badge="locked"
        >
          {t`Set by the environment`}
        </Pill>
      )}
      {!locked && custom && !resetting && <Pill data-badge="custom">{t`Changed`}</Pill>}
    </span>
  );

  let input: ReactNode;
  let toggle: ReactNode;
  const common = {
    id,
    "aria-describedby": described,
    "aria-invalid": error !== undefined,
  };
  if (entry.type === "bool") {
    toggle = (
      <SettingsToggle
        {...common}
        checked={shown === true}
        // Locked controls stay focusable (like the read-only text fields),
        // so the lock explanation is reachable with the keyboard.
        aria-disabled={locked || undefined}
        onChange={(event) => {
          if (!locked) onDraft(event.currentTarget.checked);
        }}
      />
    );
  } else if (entry.type === "enum") {
    input = (
      <select
        {...common}
        className={cn(selectClass, locked && lockedFieldClass)}
        value={String(shown)}
        aria-disabled={locked || undefined}
        onChange={(event) => {
          if (!locked) onDraft(event.currentTarget.value);
        }}
      >
        {offeredValues(entry).map((value) => (
          <option key={value} value={value}>
            {settingText.enumLabel(entry.key, value)}
          </option>
        ))}
      </select>
    );
  } else if (entry.secret) {
    input = (
      <Input
        {...common}
        type="password"
        // Write-only (D11): the field starts empty and an empty field keeps
        // the stored value; the browser must not offer to save or fill it.
        autoComplete="new-password"
        spellCheck={false}
        className={cn("h-10 font-mono", locked && lockedFieldClass)}
        value={typeof draft === "string" ? draft : ""}
        readOnly={locked || resetting}
        onChange={(event) => {
          const value = event.currentTarget.value;
          onDraft(value === "" ? undefined : value);
        }}
      />
    );
  } else {
    input = (
      <Input
        {...common}
        type="text"
        autoComplete="off"
        spellCheck={false}
        className={cn(
          "h-10",
          entry.type === "int" && "max-w-48 tabular-nums",
          // A locked field looks like one: muted, without the hover of a field to fill in.
          locked && lockedFieldClass,
        )}
        value={String(shown)}
        readOnly={locked}
        inputMode={
          entry.type === "int" ? "numeric" : entry.key === "mail.from_address" ? "email" : "text"
        }
        onChange={(event) => onDraft(event.currentTarget.value)}
      />
    );
  }

  // No description, no gap: a row with only a label keeps its control close.
  const describe = (fullHint !== "" || rootOnly || displayOnly || envLocked) && (
    <>
      {fullHint !== "" && <p id={hintId}>{fullHint}</p>}
      {rootOnly && (
        <p id={rootOnlyId}>
          <Trans>Only a root admin can change this setting.</Trans>
        </p>
      )}
      {displayOnly && (
        <p id={displayOnlyId}>
          <Trans>
            Shown for reference. It is changed only in the update configuration on the server
            (/etc/halvo/update.env).
          </Trans>
        </p>
      )}
      {envLocked && (
        <p id={lockId}>
          <Trans>
            Set by the environment variable{" "}
            <code translate="no" className="font-mono text-xs break-all">
              {entry.env}
            </code>
            . Change or remove it there and restart the panel.
          </Trans>
        </p>
      )}
    </>
  );

  return (
    <SettingsRow
      data-setting={entry.key}
      // Marks a row with an unsaved change (the save bar counts them).
      data-dirty={draft !== undefined || undefined}
      label={
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <Label htmlFor={id} className="leading-snug break-words">
            {label}
          </Label>
          {pills}
        </div>
      }
      description={describe}
      toggle={toggle}
    >
      {input}
      {entry.secret && (
        <p id={`${id}-stored`} className="text-sm break-words" data-secret-state>
          {entry.key === "mail.password"
            ? setting?.has_value === true
              ? t`A password is stored. It is never shown; leave the field empty to keep it.`
              : t`No password is stored.`
            : setting?.has_value === true
              ? t`A secret key is stored. It is never shown; leave the field empty to keep it.`
              : t`No secret key is stored.`}
        </p>
      )}
      {entry.key === "mail.encryption" && shown === "none" && (
        <p className="flex items-start gap-2 text-sm" data-warning="mail-unencrypted">
          <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          <span className="min-w-0 break-words">
            <Trans>
              Mails, reset links and the SMTP password are sent unencrypted. Use this only for a
              relay on the same machine.
            </Trans>
          </span>
        </p>
      )}
      {entry.key === "auth.captcha" && shown === "turnstile" && (
        <p className="flex items-start gap-2 text-sm" data-warning="captcha-turnstile">
          <ShieldAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
          <span className="min-w-0 break-words">
            <Trans>
              Visitors of the sign-in, reset and setup pages load a script from Cloudflare, and
              Cloudflare receives data about them, such as their IP address and browser. Mention
              this in your privacy policy. Visitors whose browser, extension or network blocks
              Cloudflare cannot sign in with a password. Proof of work needs no third party.
            </Trans>
          </span>
        </p>
      )}
      {!locked && resetting && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <p id={resetId} className="text-sm break-words">
            {entry.secret
              ? entry.key === "mail.password"
                ? t`The stored password is removed when you save.`
                : t`The stored secret key is removed when you save.`
              : t`Goes back to the default (${defaultText}) when you save.`}
          </p>
          <Button
            type="button"
            variant="ghost"
            aria-label={t`Undo: ${label}`}
            ref={undoRef}
            onClick={() => {
              focusAfter.current = "reset";
              onDraft(undefined);
            }}
          >
            <Undo2Icon aria-hidden="true" />
            <Trans>Undo</Trans>
          </Button>
        </div>
      )}
      {canReset && (
        <div>
          <Button
            type="button"
            variant="ghost"
            size="wrap"
            className="keeps-label -ml-2.5 max-w-[calc(100%+0.625rem)] text-left text-muted-foreground hover:text-foreground"
            // The visible text starts the accessible name (WCAG 2.5.3); a form
            // has at most one secret, so its button needs no field name.
            aria-label={entry.secret ? undefined : t`Reset to default: ${label}`}
            ref={resetRef}
            onClick={() => {
              focusAfter.current = "undo";
              onDraft(null);
            }}
          >
            <RotateCcwIcon aria-hidden="true" />
            {entry.secret ? (
              entry.key === "mail.password" ? (
                <Trans>Remove the stored password</Trans>
              ) : (
                <Trans>Remove the stored secret key</Trans>
              )
            ) : (
              <Trans>Reset to default</Trans>
            )}
          </Button>
        </div>
      )}
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </SettingsRow>
  );
}
