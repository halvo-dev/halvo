// `/admin/settings/banners` (SPEC-0013 D14, D25(16), D31(2); TASK-0125): the
// admin banners. Up to 10, each with an English and a German plain text of at
// most 500 characters, a severity, an audience and an optional window. Reading
// needs admin.settings.read, saving admin.settings.manage (S-01: the panel
// checks again). The window is entered in the account's time zone.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, MegaphoneIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { type SaveBarStatus, SettingsSaveBar } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { isForbidden } from "@/features/admin/admin-ui";
import { SettingsFrame, useDirtyForms } from "@/features/admin-settings/settings-frame";
import { selectClass, textareaClass } from "@/features/eggs/form-fields";
import { BannerPreview } from "@/features/notifications/banner-list";
import {
  type AdminBanner,
  adminBannersQueryOptions,
  notificationKeys,
} from "@/features/notifications/notification-queries";
import { ApiError, api, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { fromZonedInputValue, toZonedInputValue } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** D14: at most 10 admin banners, each text at most 500 characters. */
export const MAX_BANNERS = 10;
export const MAX_BANNER_TEXT = 500;
// biome-ignore lint/suspicious/noControlCharactersInRegex: the contract refuses control characters.
const CONTROL_CHARACTERS = /[\u0000-\u001f\u007f-\u009f]/;

type Severity = Schemas["BannerSeverity"];
type Audience = Schemas["BannerAudience"];

interface Draft {
  /** A stable key for React; the banner's ID once it is stored. */
  key: string;
  id: string | undefined;
  en: string;
  de: string;
  severity: Severity;
  audience: Audience;
  startsAt: string;
  endsAt: string;
}

type FieldKey = "en" | "de" | "startsAt" | "endsAt";
type Errors = Map<string, string>;

const errorKey = (index: number, field: FieldKey) => `${index}/${field}`;

let nextDraftKey = 0;
function draftKey(): string {
  nextDraftKey += 1;
  return `new-${nextDraftKey}`;
}

function draftOf(banner: AdminBanner): Draft {
  return {
    key: banner.id,
    id: banner.id,
    en: banner.text.en,
    de: banner.text.de,
    severity: banner.severity,
    audience: banner.audience,
    startsAt: toZonedInputValue(banner.starts_at),
    endsAt: toZonedInputValue(banner.ends_at),
  };
}

function emptyDraft(): Draft {
  return {
    key: draftKey(),
    id: undefined,
    en: "",
    de: "",
    severity: "info",
    audience: "all",
    startsAt: "",
    endsAt: "",
  };
}

function sameDrafts(a: readonly Draft[], b: readonly Draft[]): boolean {
  return (
    a.length === b.length &&
    a.every((draft, index) => {
      const other = b[index];
      return (
        other !== undefined &&
        draft.id === other.id &&
        draft.en === other.en &&
        draft.de === other.de &&
        draft.severity === other.severity &&
        draft.audience === other.audience &&
        draft.startsAt === other.startsAt &&
        draft.endsAt === other.endsAt
      );
    })
  );
}

export function AdminBannersPage() {
  const { t } = useLingui();
  return (
    <SettingsFrame
      title={t`Settings`}
      description={<Trans>Instance-wide settings. Values set by the environment are locked.</Trans>}
    >
      {() => <BannersSection />}
    </SettingsFrame>
  );
}

function BannersSection() {
  const { t } = useLingui();
  const query = useQuery(adminBannersQueryOptions);
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-3">
        <p role="status" className="sr-only">
          {t`Loading the banners…`}
        </p>
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The banners could not be loaded</Trans>}
        error={query.error}
        {...(isForbidden(query.error)
          ? { description: t`You do not have permission to see the banners.` }
          : {})}
        onRetry={() => query.refetch()}
      />
    );
  }
  return <BannersForm banners={query.data.data} />;
}

function BannersForm({ banners }: { banners: readonly AdminBanner[] }) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const { setDirty } = useDirtyForms();
  const formRef = useRef<HTMLFormElement>(null);
  const canManage = canPerform(user, "admin.settings.manage");
  const [saved, setSaved] = useState<Draft[]>(() => banners.map(draftOf));
  const [drafts, setDrafts] = useState<Draft[]>(saved);
  const [errors, setErrors] = useState<Errors>(new Map());
  const [status, setStatusState] = useState<SaveBarStatus>({ kind: "idle" });
  const setStatus = (text: string) =>
    setStatusState(text === "" ? { kind: "idle" } : { kind: "saved", text });
  const setFormError = (text: string | undefined) =>
    setStatusState(text === undefined ? { kind: "idle" } : { kind: "failed", text });
  const [pending, setPending] = useState(false);
  // The element to focus after the list changed (WCAG 2.4.3): the new banner's
  // English text after "Add", a neighbouring banner or "Add" after "Remove".
  const [focusId, setFocusId] = useState<string | undefined>(undefined);
  const dirty = !sameDrafts(drafts, saved);
  const changes = changedBanners(drafts, saved);
  const addId = `${formId}-add`;

  useEffect(() => {
    if (focusId === undefined) return;
    document.getElementById(focusId)?.focus();
    setFocusId(undefined);
  }, [focusId]);

  useEffect(() => {
    setDirty("banners", dirty && !pending);
    return () => setDirty("banners", false);
  }, [dirty, pending, setDirty]);

  function update(index: number, change: Partial<Draft>) {
    setStatus("");
    setDrafts((current) =>
      current.map((draft, position) => (position === index ? { ...draft, ...change } : draft)),
    );
  }

  function focusFirstError() {
    queueMicrotask(() =>
      formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus(),
    );
  }

  function textProblem(value: string): string | undefined {
    if (value.trim() === "") return t`Enter a text.`;
    if ([...value].length > MAX_BANNER_TEXT) {
      return t`Enter at most ${MAX_BANNER_TEXT} characters.`;
    }
    if (CONTROL_CHARACTERS.test(value)) return t`Remove line breaks and control characters.`;
    return undefined;
  }

  function validate(): { errors: Errors; body: Schemas["AdminBannersUpdate"] } {
    const found: Errors = new Map();
    const body: Schemas["AdminBannersUpdate"] = { banners: [] };
    drafts.forEach((draft, index) => {
      for (const field of ["en", "de"] as const) {
        const problem = textProblem(draft[field]);
        if (problem !== undefined) found.set(errorKey(index, field), problem);
      }
      const startsAt = draft.startsAt === "" ? undefined : fromZonedInputValue(draft.startsAt);
      const endsAt = draft.endsAt === "" ? undefined : fromZonedInputValue(draft.endsAt);
      if (draft.startsAt !== "" && startsAt === undefined) {
        found.set(errorKey(index, "startsAt"), t`Enter a date and time.`);
      }
      if (draft.endsAt !== "" && endsAt === undefined) {
        found.set(errorKey(index, "endsAt"), t`Enter a date and time.`);
      } else if (startsAt !== undefined && endsAt !== undefined && endsAt <= startsAt) {
        found.set(errorKey(index, "endsAt"), t`The end must be after the start.`);
      }
      body.banners.push({
        ...(draft.id !== undefined ? { id: draft.id } : {}),
        text: { en: draft.en.trim(), de: draft.de.trim() },
        severity: draft.severity,
        audience: draft.audience,
        starts_at: startsAt === undefined ? null : new Date(startsAt).toISOString(),
        ends_at: endsAt === undefined ? null : new Date(endsAt).toISOString(),
      });
    });
    return { errors: found, body };
  }

  function serverErrors(error: unknown): boolean {
    if (!(error instanceof ApiError) || error.fieldErrors.length === 0) return false;
    const found: Errors = new Map();
    let unmapped = false;
    for (const fieldError of error.fieldErrors) {
      const match = /^\/banners\/(\d+)\/(text\/en|text\/de|starts_at|ends_at)$/.exec(
        fieldError.pointer,
      );
      if (match === null) {
        unmapped = true;
        continue;
      }
      const index = Number(match[1]);
      const field: FieldKey =
        match[2] === "text/en"
          ? "en"
          : match[2] === "text/de"
            ? "de"
            : match[2] === "starts_at"
              ? "startsAt"
              : "endsAt";
      found.set(errorKey(index, field), t`The panel did not accept this value.`);
    }
    setErrors(found);
    return !unmapped && found.size > 0;
  }

  function discard() {
    if (pending) return;
    setDrafts(saved);
    setErrors(new Map());
    setStatus(t`Changes discarded.`);
    setFocusId(addId);
  }

  async function submit(event?: FormEvent) {
    event?.preventDefault();
    if (pending || !canManage) return;
    setStatus("");
    const { errors: found, body } = validate();
    setErrors(found);
    if (found.size > 0) {
      setFormError(t`Check the marked fields.`);
      focusFirstError();
      return;
    }
    if (!dirty) {
      return;
    }
    setFormError(undefined);
    setPending(true);
    try {
      const result = await unwrap(api.PUT("/api/application/settings/banners", { body }));
      const next = result.data.map(draftOf);
      setSaved(next);
      setDrafts(next);
      queryClient.setQueryData(notificationKeys.adminBanners, result);
      // The caller's own banner list changes with it.
      void queryClient.invalidateQueries({ queryKey: notificationKeys.banners });
      setStatus(t`The banners were saved.`);
    } catch (error) {
      if (serverErrors(error)) {
        setFormError(t`The panel did not accept the marked fields.`);
        focusFirstError();
      } else {
        setFormError(failureText(i18n, error, t`The banners could not be saved. Try again.`));
        return;
      }
    } finally {
      setPending(false);
    }
  }

  const fieldError = (index: number, field: FieldKey, id: string) => {
    const text = errors.get(errorKey(index, field));
    return text === undefined ? null : (
      <p id={`${id}-error`} className="text-sm break-words text-destructive">
        {text}
      </p>
    );
  };
  const describedBy = (index: number, field: FieldKey, id: string, hint?: string) =>
    [hint, errors.has(errorKey(index, field)) ? `${id}-error` : undefined]
      .filter((value) => value !== undefined)
      .join(" ") || undefined;

  return (
    <section aria-labelledby={`${formId}-title`} className="flex max-w-6xl min-w-0 flex-col gap-4">
      <div className="flex max-w-prose flex-col gap-1">
        <h2 id={`${formId}-title`} className="text-section">
          <Trans>Banners</Trans>
        </h2>
        <p className="max-w-[56ch] text-sm break-words text-muted-foreground">
          <Trans>
            Banners appear above every page for the chosen audience. Each one needs an English and a
            German text; users see the one of their language. Users can dismiss a banner, except a
            critical one. Times are in your time zone.
          </Trans>
        </p>
      </div>
      {!canManage && (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You can see the banners but not change them.</Trans>
          </AlertDescription>
        </Alert>
      )}
      <form
        ref={formRef}
        noValidate
        className="flex flex-col gap-4"
        onSubmit={(event) => void submit(event)}
      >
        {drafts.length === 0 ? (
          <EmptyState
            icon={<MegaphoneIcon aria-hidden="true" />}
            titleAs="h3"
            title={t`No banners are set up`}
            description={
              canManage
                ? t`Add a banner to tell everyone about maintenance or news. You see how it looks before you save.`
                : t`When an admin adds a banner, it shows here.`
            }
          />
        ) : (
          <ol className="flex flex-col gap-4">
            {drafts.map((draft, index) => {
              const id = `${formId}-${draft.key}`;
              const position = index + 1;
              const previewText =
                (i18n.locale === "de" ? draft.de : draft.en).trim() ||
                (i18n.locale === "de" ? draft.en : draft.de).trim();
              return (
                <li
                  key={draft.key}
                  className="min-w-0 rounded-xl border bg-panel"
                  data-admin-banner=""
                >
                  <fieldset className="flex min-w-0 flex-col" disabled={!canManage}>
                    {/* The legend stays the fieldset's first child (its name);
                        the visible title sits in the header row beside Remove. */}
                    <legend className="sr-only">{t`Banner ${position}`}</legend>
                    <div className="flex flex-wrap items-center justify-between gap-3 border-b px-4 py-3 sm:px-5">
                      <p aria-hidden="true" className="text-base font-semibold">
                        {t`Banner ${position}`}
                      </p>
                      {canManage && (
                        <Button
                          size="wrap"
                          type="button"
                          variant="ghost"
                          className="text-muted-foreground hover:text-foreground"
                          id={`${id}-remove`}
                          onClick={() => {
                            setStatus("");
                            setErrors(new Map());
                            const neighbour = drafts[index + 1] ?? drafts[index - 1];
                            setFocusId(
                              neighbour === undefined ? addId : `${formId}-${neighbour.key}-remove`,
                            );
                            setDrafts((current) =>
                              current.filter((_, position) => position !== index),
                            );
                          }}
                        >
                          <Trash2Icon aria-hidden="true" />
                          {t`Remove banner ${position}`}
                        </Button>
                      )}
                    </div>
                    {/* The live preview (P-11): the look of this banner above the
                        pages, in the viewer's language. Not a live region. */}
                    <figure
                      className="flex min-w-0 flex-col gap-2 border-b px-4 py-4 sm:px-5"
                      data-banner-preview-for={draft.key}
                    >
                      <figcaption className="text-xs font-medium text-muted-foreground">
                        {i18n.locale === "de"
                          ? t`Preview: how users with German see it`
                          : t`Preview: how users with English see it`}
                      </figcaption>
                      {previewText === "" ? (
                        <p className="rounded-lg border border-dashed border-border-strong px-4 py-3 text-sm text-muted-foreground">
                          {t`Enter a text to see the preview.`}
                        </p>
                      ) : (
                        <BannerPreview
                          severity={draft.severity}
                          text={previewText}
                          dismissible={draft.severity !== "critical"}
                        />
                      )}
                    </figure>
                    <div className="grid min-w-0 gap-x-8 gap-y-4 px-4 py-4 sm:px-5 lg:grid-cols-2">
                      <div className="flex min-w-0 flex-col gap-4">
                        {(["en", "de"] as const).map((field) => {
                          const fieldId = `${id}-${field}`;
                          const length = [...draft[field]].length;
                          return (
                            <div key={field} className="flex min-w-0 flex-col gap-2">
                              <Label htmlFor={fieldId}>
                                {field === "en" ? t`Text in English` : t`Text in German`}
                              </Label>
                              <textarea
                                id={fieldId}
                                className={textareaClass}
                                rows={2}
                                lang={field}
                                value={draft[field]}
                                onChange={(event) =>
                                  update(index, { [field]: event.currentTarget.value })
                                }
                                aria-invalid={errors.has(errorKey(index, field))}
                                aria-describedby={describedBy(
                                  index,
                                  field,
                                  fieldId,
                                  `${fieldId}-count`,
                                )}
                              />
                              <p
                                id={`${fieldId}-count`}
                                className="text-sm text-muted-foreground tabular-nums"
                              >
                                {t`${length} of ${MAX_BANNER_TEXT} characters`}
                              </p>
                              {fieldError(index, field, fieldId)}
                            </div>
                          );
                        })}
                      </div>
                      <div className="grid min-w-0 content-start gap-4 sm:grid-cols-2 lg:grid-cols-1 2xl:grid-cols-2">
                        <div className="flex min-w-0 flex-col gap-2">
                          <Label htmlFor={`${id}-severity`}>{t`Severity`}</Label>
                          <select
                            id={`${id}-severity`}
                            className={selectClass}
                            value={draft.severity}
                            onChange={(event) =>
                              update(index, { severity: event.currentTarget.value as Severity })
                            }
                            aria-describedby={`${id}-severity-hint`}
                          >
                            <option value="info">{t`Information`}</option>
                            <option value="warning">{t`Warning`}</option>
                            <option value="critical">{t`Critical (cannot be dismissed)`}</option>
                          </select>
                          <p
                            id={`${id}-severity-hint`}
                            className="text-sm break-words text-muted-foreground"
                          >
                            {t`Critical banners stay until they end or are removed.`}
                          </p>
                        </div>
                        <div className="flex min-w-0 flex-col gap-2">
                          <Label htmlFor={`${id}-audience`}>{t`Audience`}</Label>
                          <select
                            id={`${id}-audience`}
                            className={selectClass}
                            value={draft.audience}
                            onChange={(event) =>
                              update(index, { audience: event.currentTarget.value as Audience })
                            }
                          >
                            <option value="all">{t`Everyone who is signed in`}</option>
                            <option value="admins">{t`Admins only`}</option>
                          </select>
                        </div>
                        {(["startsAt", "endsAt"] as const).map((field) => {
                          const fieldId = `${id}-${field}`;
                          return (
                            <div key={field} className="flex min-w-0 flex-col gap-2">
                              <Label htmlFor={fieldId}>
                                {field === "startsAt" ? t`Shown from` : t`Shown until`}
                              </Label>
                              <Input
                                id={fieldId}
                                type="datetime-local"
                                className="h-10"
                                value={draft[field]}
                                onChange={(event) =>
                                  update(index, { [field]: event.currentTarget.value })
                                }
                                aria-invalid={errors.has(errorKey(index, field))}
                                aria-describedby={describedBy(
                                  index,
                                  field,
                                  fieldId,
                                  `${fieldId}-hint`,
                                )}
                              />
                              <p
                                id={`${fieldId}-hint`}
                                className="text-sm break-words text-muted-foreground"
                              >
                                {field === "startsAt"
                                  ? t`Empty: from now on.`
                                  : t`Empty: until the banner is removed.`}
                              </p>
                              {fieldError(index, field, fieldId)}
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  </fieldset>
                </li>
              );
            })}
          </ol>
        )}
        {canManage && (
          <div className="flex flex-wrap items-center gap-3">
            <Button
              size="wrap"
              type="button"
              variant="outline"
              id={addId}
              // aria-disabled: a disabled button would drop focus at the limit.
              aria-disabled={drafts.length >= MAX_BANNERS}
              aria-describedby={`${formId}-limit`}
              onClick={() => {
                if (drafts.length >= MAX_BANNERS) return;
                setStatus("");
                const draft = emptyDraft();
                setFocusId(`${formId}-${draft.key}-en`);
                setDrafts((current) => [...current, draft]);
              }}
            >
              <PlusIcon aria-hidden="true" />
              <Trans>Add a banner</Trans>
            </Button>
            <p id={`${formId}-limit`} className="text-sm text-muted-foreground">
              {t`At most ${MAX_BANNERS} banners.`}
            </p>
          </div>
        )}
        {/* Enter in a field saves; the visible action is the save bar. */}
        <button type="submit" hidden />
      </form>
      {canManage && (
        <SettingsSaveBar
          changes={changes}
          pending={pending}
          status={status}
          onSave={() => void submit()}
          onDiscard={discard}
          saveLabel={t`Save banners`}
        />
      )}
    </section>
  );
}

/** How many banners differ from the saved list: added, removed or edited. */
function changedBanners(drafts: readonly Draft[], saved: readonly Draft[]): number {
  const byId = new Map(saved.filter((d) => d.id !== undefined).map((d) => [d.id, d]));
  let count = 0;
  for (const [index, draft] of drafts.entries()) {
    const before = draft.id === undefined ? undefined : byId.get(draft.id);
    if (before === undefined || !sameDrafts([draft], [before]) || saved[index]?.id !== draft.id) {
      count += 1;
    }
  }
  const kept = new Set(drafts.map((d) => d.id));
  for (const draft of saved) if (!kept.has(draft.id)) count += 1;
  return count;
}
