// The create and edit form of a webhook (SPEC-0008 D21–D25, D42, D46 (9),
// D48; AC-14). Checks run before the request and focus the first problem; the
// panel's answer (field pointers and the webhook problem codes) lands on the
// field it is about. The endpoint is write-only: when editing, the stored one
// is shown masked and kept unless a new one is typed.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SideSheetBody, SideSheetClose, SideSheetFooter } from "@/components/ui/side-sheet";
import { revealFocused } from "@/features/backups/sheet-focus";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { checkboxClass, textareaClass } from "@/features/eggs/form-fields";
import { EventPicker } from "@/features/webhooks/event-picker";
import { HeaderEditor } from "@/features/webhooks/header-editor";
import { TemplateEditor } from "@/features/webhooks/template-editor";
import {
  endpointProblem,
  headerProblems,
  headersForOrigin,
  originChanged,
  suggestType,
  templateProblem,
  WEBHOOK_LIMITS,
  type Webhook,
  type WebhookDraft,
  type WebhookScope,
  type WebhookType,
} from "@/features/webhooks/webhook-model";
import {
  useEndpointProblemText,
  useTemplateProblemText,
  useWebhookTypeLabel,
} from "@/features/webhooks/webhook-ui";
import { ApiError } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

type Field = "name" | "description" | "endpoint" | "events" | "template" | "headers";

const FIELD_ORDER: readonly Field[] = [
  "name",
  "description",
  "endpoint",
  "events",
  "template",
  "headers",
];

/** The form field a panel field pointer is about. */
function fieldOfPointer(pointer: string): Field | undefined {
  if (pointer === "/name") return "name";
  if (pointer === "/description") return "description";
  if (pointer === "/endpoint") return "endpoint";
  if (pointer === "/events" || pointer.startsWith("/events/")) return "events";
  if (pointer === "/payload_template") return "template";
  if (pointer === "/headers" || pointer.startsWith("/headers/")) return "headers";
  return undefined;
}

function charCount(value: string): number {
  return [...value].length;
}

export function WebhookForm({
  scope,
  webhook,
  initial,
  submitLabel,
  pendingLabel,
  onSubmit,
  focusSubmitOnMount = false,
  inSheet = false,
  onDirtyChange,
  submitNote,
}: {
  scope: WebhookScope;
  /** The stored webhook when editing. */
  webhook?: Webhook;
  initial: WebhookDraft;
  submitLabel: string;
  pendingLabel: string;
  /** Sends the draft; throws an ApiError when the panel refuses it. Resolves to false when nothing changed. */
  onSubmit: (draft: WebhookDraft) => Promise<boolean>;
  /** After a save remounted the form: keep the focus where the user was. */
  focusSubmitOnMount?: boolean;
  /**
   * TASK-0312: the edit form lives in a side sheet. The fields scroll in the
   * sheet's body, Cancel and Save sit in its fixed footer, and the sections
   * are plain headed groups instead of cards (no card in a card).
   */
  inSheet?: boolean;
  /** Told when the draft starts or stops differing from what is stored. */
  onDirtyChange?: (dirty: boolean) => void;
  /** Page mode: a short note beside the submit button. */
  submitNote?: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const formRef = useRef<HTMLFormElement>(null);
  const submitRef = useRef<HTMLButtonElement>(null);
  const [focusOnMount] = useState(focusSubmitOnMount);
  useEffect(() => {
    if (focusOnMount) submitRef.current?.focus();
  }, [focusOnMount]);
  const [draft, setDraft] = useState<WebhookDraft>(initial);
  const [baseline, setBaseline] = useState(() => JSON.stringify(initial));
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});
  const [general, setGeneral] = useState<string | undefined>(undefined);
  const [showHeaderProblems, setShowHeaderProblems] = useState(false);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  const typeLabel = useWebhookTypeLabel();
  const endpointText = useEndpointProblemText();
  const templateText = useTemplateProblemText();
  const editing = webhook !== undefined;
  const global = scope.kind === "global";
  const dirty = JSON.stringify(draft) !== baseline;
  useUnsavedChangesGuard(dirty && !pending);
  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);
  const Section = inSheet ? SheetSection : PreviewSection;

  const set = (patch: Partial<WebhookDraft>) => setDraft((current) => ({ ...current, ...patch }));
  const suggested = draft.endpoint.trim() !== "" ? suggestType(draft.endpoint.trim()) : undefined;
  const newOrigin = editing && originChanged(webhook.endpoint_display, draft.endpoint);
  const headerCheck = headerProblems(headersForOrigin(draft.headers, newOrigin), scope);
  const fieldDomId = (field: Field) => `${id}-${field}`;
  const errorDomId = (field: Field) => `${id}-${field}-error`;

  function validate(): Partial<Record<Field, string>> {
    const next: Partial<Record<Field, string>> = {};
    const name = draft.name.trim();
    if (name === "") next.name = t`Enter a name.`;
    else if (charCount(name) > WEBHOOK_LIMITS.nameChars)
      next.name = t`The name may have at most 191 characters.`;
    if (charCount(draft.description) > WEBHOOK_LIMITS.descriptionChars) {
      next.description = t`The description may have at most 1,024 characters.`;
    }
    if (!editing || draft.endpoint.trim() !== "") {
      const problem = endpointProblem(draft.endpoint, scope);
      if (problem !== undefined) next.endpoint = endpointText(problem, global);
    }
    if (draft.events.length === 0) next.events = t`Choose at least one event.`;
    else if (draft.events.length > WEBHOOK_LIMITS.events)
      next.events = t`Choose at most 128 events.`;
    if (draft.useTemplate) {
      const problem = templateProblem(draft.template, draft.events);
      if (problem !== undefined && problem.kind !== "no_events") {
        next.template = templateText(problem);
      }
    }
    if (headerCheck.rows.size > 0 || headerCheck.tooMany) next.headers = t`Check the headers.`;
    return next;
  }

  function focusField(field: Field) {
    const form = formRef.current;
    if (form === null) return;
    const target =
      field === "events"
        ? form.querySelector<HTMLElement>(`#${CSS.escape(fieldDomId("events"))} input`)
        : field === "headers"
          ? form.querySelector<HTMLElement>(
              `#${CSS.escape(fieldDomId("headers"))} [aria-invalid="true"], #${CSS.escape(fieldDomId("headers"))} button`,
            )
          : field === "template"
            ? form.querySelector<HTMLElement>(
                `#${CSS.escape(fieldDomId("template"))} textarea, #${CSS.escape(fieldDomId("template"))} [data-testid="code-editor-host"]`,
              )
            : form.querySelector<HTMLElement>(`#${CSS.escape(fieldDomId(field))}`);
    if (target?.dataset.testid === "code-editor-host") {
      target.shadowRoot?.querySelector<HTMLElement>(".cm-content")?.focus();
      return;
    }
    target?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setGeneral(undefined);
    setShowHeaderProblems(true);
    const found = validate();
    setErrors(found);
    const first = FIELD_ORDER.find((field) => found[field] !== undefined);
    if (first !== undefined) {
      focusField(first);
      return;
    }
    setPending(true);
    try {
      const changed = await onSubmit(draft);
      setBaseline(JSON.stringify(draft));
      setShowHeaderProblems(false);
      if (!changed) setStatus(t`Nothing to save: no field was changed.`);
    } catch (failure) {
      const mapped: Partial<Record<Field, string>> = {};
      let generalText: string | undefined;
      if (failure instanceof ApiError) {
        switch (failure.code) {
          case "webhook_endpoint_refused":
            // The panel's `detail` is fixed English text; the catalog text is localized.
            mapped.endpoint = problemMessage(i18n, failure.code);
            break;
          case "webhook_template_invalid":
            mapped.template = problemMessage(i18n, failure.code);
            break;
          case "webhook_header_protected":
          case "webhook_header_unknown":
            mapped.headers = problemMessage(i18n, failure.code);
            break;
          case "validation_failed": {
            for (const fieldError of failure.fieldErrors) {
              const field = fieldOfPointer(fieldError.pointer);
              if (field !== undefined && mapped[field] === undefined) {
                mapped[field] = problemMessage(i18n, fieldError.code);
              }
            }
            if (Object.keys(mapped).length === 0) generalText = problemMessage(i18n, failure.code);
            break;
          }
          default:
            generalText = failureText(i18n, failure, t`The webhook could not be saved. Try again.`);
        }
      } else {
        generalText = t`The webhook could not be saved. Check your connection and try again.`;
      }
      setErrors(mapped);
      setGeneral(generalText);
      const firstMapped = FIELD_ORDER.find((field) => mapped[field] !== undefined);
      if (firstMapped !== undefined) focusField(firstMapped);
      else requestAnimationFrame(() => document.getElementById(`${id}-general`)?.focus());
    } finally {
      setPending(false);
    }
  }

  const describedBy = (field: Field, hint?: string) =>
    [hint, errors[field] !== undefined ? errorDomId(field) : undefined].filter(Boolean).join(" ") ||
    undefined;
  const fieldError = (field: Field) =>
    errors[field] !== undefined && (
      <p id={errorDomId(field)} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    );

  const fields = (
    <>
      {general !== undefined && (
        <Alert variant="destructive" id={`${id}-general`} tabIndex={-1} className="outline-none">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The webhook was not saved</Trans>
          </AlertTitle>
          <AlertDescription>
            <p>{general}</p>
          </AlertDescription>
        </Alert>
      )}
      <Section title={t`Details`}>
        {/* Two columns when the card is wide enough (density rule 3, container query). */}
        <div className="@container">
          <div className="grid min-w-0 gap-4 @xl:grid-cols-2 @xl:gap-x-6">
            <div className="flex min-w-0 flex-col gap-1.5">
              <Label htmlFor={fieldDomId("name")}>{t`Name`}</Label>
              <Input
                id={fieldDomId("name")}
                className="h-10"
                autoComplete="off"
                value={draft.name}
                onChange={(event) => set({ name: event.currentTarget.value })}
                aria-invalid={errors.name !== undefined}
                aria-describedby={describedBy("name")}
              />
              {fieldError("name")}
            </div>
            <div className="flex min-w-0 flex-col gap-1.5">
              <Label htmlFor={fieldDomId("description")}>{t`Description (optional)`}</Label>
              <textarea
                id={fieldDomId("description")}
                className={textareaClass}
                rows={2}
                value={draft.description}
                onChange={(event) => set({ description: event.currentTarget.value })}
                aria-invalid={errors.description !== undefined}
                aria-describedby={describedBy("description")}
              />
              {fieldError("description")}
            </div>
            <div className="flex min-w-0 flex-col gap-1.5">
              <Label htmlFor={fieldDomId("endpoint")}>
                {editing ? t`New endpoint URL (optional)` : t`Endpoint URL`}
              </Label>
              <Input
                id={fieldDomId("endpoint")}
                type="url"
                inputMode="url"
                className="h-10 font-mono"
                autoComplete="off"
                spellCheck={false}
                placeholder="https://"
                value={draft.endpoint}
                onChange={(event) => {
                  const endpoint = event.currentTarget.value;
                  // D46 (9): a Discord endpoint preselects the Discord type until the user picks one.
                  const patch: Partial<WebhookDraft> = { endpoint };
                  if (!draft.typeChosen && !editing) patch.type = suggestType(endpoint.trim());
                  set(patch);
                }}
                aria-invalid={errors.endpoint !== undefined}
                aria-describedby={describedBy("endpoint", `${id}-endpoint-hint`)}
              />
              <p id={`${id}-endpoint-hint`} className="text-sm break-words text-muted-foreground">
                {editing ? (
                  <>
                    <Trans>Stored endpoint:</Trans>{" "}
                    <code translate="no" className="font-mono break-all">
                      {webhook.endpoint_display}
                    </code>
                    . <Trans>Leave the field empty to keep it.</Trans>
                  </>
                ) : global ? (
                  <Trans>
                    The URL is stored encrypted; only its host is shown later. Halvo follows no
                    redirects.
                  </Trans>
                ) : (
                  <Trans>
                    An https URL on the public internet. The URL is stored encrypted; only its host
                    is shown later. Halvo follows no redirects.
                  </Trans>
                )}
              </p>
              {fieldError("endpoint")}
            </div>
            <fieldset className="flex min-w-0 flex-col gap-2" aria-describedby={`${id}-type-hint`}>
              <legend className="mb-2 text-sm font-medium">{t`Format`}</legend>
              {(["regular", "discord"] as const satisfies readonly WebhookType[]).map((type) => (
                <div key={type} className="flex items-center gap-2">
                  <input
                    id={`${id}-type-${type}`}
                    type="radio"
                    name={`${id}-type`}
                    className={checkboxClass}
                    checked={draft.type === type}
                    onChange={() => set({ type, typeChosen: true })}
                    // A click on the already checked option is a choice too (no change event).
                    onClick={() => set({ typeChosen: true })}
                  />
                  <Label htmlFor={`${id}-type-${type}`}>{typeLabel(type)}</Label>
                </div>
              ))}
              <p
                id={`${id}-type-hint`}
                className="text-sm text-muted-foreground"
                data-fact="type-hint"
              >
                {suggested === "discord" && draft.type === "discord" ? (
                  <Trans>Discord was chosen because the endpoint is a Discord webhook URL.</Trans>
                ) : suggested === "discord" ? (
                  <Trans>
                    The endpoint looks like a Discord webhook URL; Discord messages fit it best.
                  </Trans>
                ) : (
                  <Trans>
                    JSON sends Halvo's standard payload; Discord sends a formatted message.
                  </Trans>
                )}
              </p>
            </fieldset>
            <div className="flex items-center gap-2">
              <input
                id={`${id}-active`}
                type="checkbox"
                className={checkboxClass}
                checked={draft.active}
                onChange={(event) => set({ active: event.currentTarget.checked })}
              />
              <Label htmlFor={`${id}-active`}>{t`Active (send deliveries)`}</Label>
            </div>
          </div>
        </div>
      </Section>

      <Section title={t`Events`}>
        <div id={fieldDomId("events")}>
          <EventPicker
            scope={scope}
            selected={draft.events}
            onChange={(events) => set({ events })}
            error={errors.events}
            errorId={errorDomId("events")}
            legendId={`${id}-events-legend`}
          />
        </div>
      </Section>

      {/* TASK-0312 (density rule 3): on a wide page payload and headers sit side by side. */}
      <div className={inSheet ? "contents" : "card-row grid min-w-0 gap-5 xl:grid-cols-2"}>
        <Section title={t`Payload`}>
          <div id={fieldDomId("template")}>
            <TemplateEditor
              enabled={draft.useTemplate}
              onEnabledChange={(useTemplate) => set({ useTemplate })}
              value={draft.template}
              onChange={(template) => set({ template })}
              events={draft.events}
              serverError={errors.template}
              errorId={errorDomId("template")}
            />
          </div>
        </Section>

        <Section title={t`Headers`}>
          <div id={fieldDomId("headers")}>
            <HeaderEditor
              scope={scope}
              rows={draft.headers}
              newOrigin={newOrigin}
              onChange={(headers) => set({ headers })}
              problems={showHeaderProblems ? headerCheck.rows : new Map()}
              tooMany={headerCheck.tooMany}
              serverError={
                errors.headers !== undefined && headerCheck.rows.size === 0
                  ? errors.headers
                  : undefined
              }
              errorId={errorDomId("headers")}
            />
          </div>
        </Section>
      </div>
    </>
  );
  const statusLine = (
    <p role="status" className="text-sm empty:sr-only">
      {status}
    </p>
  );
  const submitButton = (
    <Button ref={submitRef} type="submit" aria-busy={pending} aria-disabled={pending}>
      {pending ? pendingLabel : submitLabel}
    </Button>
  );

  if (inSheet) {
    return (
      <form
        ref={formRef}
        noValidate
        onSubmit={(event) => void submit(event)}
        className="flex min-h-0 flex-1 flex-col"
      >
        <SideSheetBody className="gap-5" onFocus={revealFocused}>
          {fields}
        </SideSheetBody>
        <SideSheetFooter className="sm:items-center">
          <div className="min-w-0 sm:me-auto">{statusLine}</div>
          <SideSheetClose render={<Button type="button" variant="outline" />}>
            <Trans>Cancel</Trans>
          </SideSheetClose>
          {submitButton}
        </SideSheetFooter>
      </form>
    );
  }
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className="flex flex-col gap-5"
    >
      {fields}
      <div className="flex flex-wrap items-center gap-3">
        {submitButton}
        {submitNote}
        {statusLine}
      </div>
    </form>
  );
}

/** A headed group of the form inside the side sheet (rule 6: no card in a card). */
function SheetSection({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <section aria-labelledby={id} className="flex min-w-0 flex-col gap-3">
      <h3 id={id} className="text-section">
        {title}
      </h3>
      {children}
    </section>
  );
}
