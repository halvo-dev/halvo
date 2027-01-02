// TASK-0594: language and time zone of another user (`admin.users.preferences`).
// They are no credentials, so no session ends and no sudo is asked. The panel leaves
// out what was never chosen (TASK-0693); that field starts empty and is sent only
// after a choice.
import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, useEffect, useId, useState } from "react";
import { languageLabel } from "@/components/language-name";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { SectionCard } from "@/features/account/account-ui";
import { TimezoneCombobox } from "@/features/account/timezone-combobox";
import { useEdits } from "@/features/admin-users/use-edits";
import type { AdminUser } from "@/features/admin-users/user-queries";
import { selectClass } from "@/features/eggs/form-fields";
import { api, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { isLocale, LOCALES } from "@/lib/i18n";

type Preferences = Schemas["AdminUserPreferencesUpdate"];
type Language = NonNullable<Preferences["language"]>;

export function PreferencesForm({
  target,
  onSaved,
  onDirty,
}: {
  target: AdminUser;
  onSaved: (user: AdminUser) => Promise<void>;
  onDirty: (dirty: boolean) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [errors, setErrors] = useState<{ language?: string; timezone?: string }>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState("");
  const [pending, setPending] = useState(false);
  const form = useEdits<{ language: Language | ""; timezone: string }>(
    { language: target.language ?? "", timezone: target.timezone ?? "" },
    pending,
  );
  const { language, timezone } = form.values;
  // The stored language stays in the list even if it has no translations.
  const choices = [
    ...Object.keys(LOCALES),
    ...(target.language !== undefined && !isLocale(target.language) ? [target.language] : []),
  ];
  const unset = target.language === undefined || target.timezone === undefined;
  /** What a save would send: an empty field changes nothing. */
  const body: Preferences = {
    ...(language !== "" && language !== target.language ? { language } : {}),
    ...(timezone !== "" && timezone !== target.timezone ? { timezone } : {}),
  };
  const dirty = Object.keys(body).length > 0;
  const zoneNotes = [
    ...(errors.timezone !== undefined ? [`${id}-timezone-error`] : []),
    ...(target.timezone === undefined && errors.timezone === undefined ? [`${id}-unset`] : []),
    ...(timezone === "" && target.timezone !== undefined ? [`${id}-timezone-kept`] : []),
  ];
  useEffect(() => {
    onDirty(dirty && !pending);
  }, [dirty, pending, onDirty]);

  function showFailure(error: unknown) {
    const { errors: found, unmapped } = pointerErrors(error, (pointer) => {
      if (pointer === "/timezone") return t`The panel does not know this time zone.`;
      return pointer === "/language" ? t`Choose one of the listed languages.` : undefined;
    });
    const zone = found.get("/timezone");
    const lang = found.get("/language");
    setErrors({
      ...(lang !== undefined ? { language: lang } : {}),
      ...(zone !== undefined ? { timezone: zone } : {}),
    });
    if (lang !== undefined) document.getElementById(`${id}-language`)?.focus();
    else if (zone !== undefined) document.getElementById(`${id}-timezone`)?.focus();
    if (unmapped || found.size === 0) {
      setFormError(
        failureText(i18n, error, t`Language and time zone could not be saved. Try again.`),
      );
    }
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setErrors({});
    setFormError(undefined);
    setNotice("");
    if (!dirty) {
      setNotice(t`Nothing to save: nothing was changed.`);
      return;
    }
    const sent = form.edits;
    setPending(true);
    await attempt(
      async () => {
        const next = await unwrap(
          api.PATCH("/api/application/users/{user_id}/preferences", {
            params: { path: { user_id: target.id } },
            body,
          }),
        );
        await onSaved(next);
        form.settle(sent);
        setNotice(t`Language and time zone of ${next.username} were saved.`);
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  return (
    <SectionCard
      title={t`Language and time zone`}
      description={
        <Trans>
          For the panel and the emails of this user. They can change both in their own account.
        </Trans>
      }
    >
      <form
        noValidate
        aria-label={t`Language and time zone`}
        className="flex min-w-0 flex-col gap-4"
        onSubmit={(event) => void submit(event)}
      >
        {unset && (
          <p id={`${id}-unset`} className="text-sm break-words text-muted-foreground">
            <Trans>
              An empty field means that nothing was chosen yet. It stays that way if you leave it
              empty.
            </Trans>
          </p>
        )}
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-language`}>{t`Language`}</Label>
          <select
            id={`${id}-language`}
            name="language"
            value={language}
            onChange={(event) =>
              form.change("language", event.currentTarget.value as Language | "")
            }
            aria-invalid={errors.language !== undefined}
            aria-describedby={
              errors.language !== undefined
                ? `${id}-language-error`
                : target.language === undefined
                  ? `${id}-unset`
                  : undefined
            }
            className={`${selectClass} max-w-sm`}
          >
            {target.language === undefined && <option value="">{t`Not chosen`}</option>}
            {choices.map((code) => (
              <option key={code} value={code} lang={code}>
                {languageLabel(i18n, code)}
              </option>
            ))}
          </select>
          {errors.language !== undefined && (
            <p id={`${id}-language-error`} className="text-sm break-words text-destructive">
              {errors.language}
            </p>
          )}
        </div>
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-timezone`}>{t`Time zone`}</Label>
          <TimezoneCombobox
            id={`${id}-timezone`}
            value={timezone}
            onChange={(zone) => form.change("timezone", zone)}
            onClear={() => form.change("timezone", "")}
            invalid={errors.timezone !== undefined}
            describedBy={zoneNotes.length === 0 ? undefined : zoneNotes.join(" ")}
          />
          {timezone === "" && target.timezone !== undefined && (
            <p id={`${id}-timezone-kept`} className="text-sm break-words text-muted-foreground">
              <Trans>
                If you leave this empty, <span translate="no">{target.timezone}</span> stays.
              </Trans>
            </p>
          )}
          {errors.timezone !== undefined && (
            <p id={`${id}-timezone-error`} className="text-sm break-words text-destructive">
              {errors.timezone}
            </p>
          )}
        </div>
        {formError !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <Button
          type="submit"
          variant="outline"
          className="self-start"
          aria-busy={pending}
          aria-disabled={pending || undefined}
        >
          {pending ? t`Saving…` : t`Save language and time zone`}
        </Button>
        <p role="status" className="text-sm break-words empty:sr-only">
          {notice}
        </p>
      </form>
    </SectionCard>
  );
}
