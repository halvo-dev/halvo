// The payload template editor (D24, AC-14): the file manager's CodeMirror JSON
// editor (shadow root, CSP-safe) or its textarea fallback, live validation of
// the template against the chosen events, and the placeholders those events
// offer. Tab moves on (no tab indentation), so the editor never traps the focus.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { checkboxClass } from "@/features/eggs/form-fields";
import {
  CodeEditor,
  type EditorHandle,
  supportsShadowEditor,
  TextareaEditor,
} from "@/features/files/code-editor";
import { allowedPlaceholders, templateProblem } from "@/features/webhooks/webhook-model";
import { useTemplateProblemText } from "@/features/webhooks/webhook-ui";

// Passed as a value: braces and angle brackets in a message are ICU/tag syntax.
const placeholderExample = "{{event}}";

export function TemplateEditor({
  enabled,
  onEnabledChange,
  value,
  onChange,
  events,
  serverError,
  errorId,
}: {
  enabled: boolean;
  onEnabledChange: (enabled: boolean) => void;
  value: string;
  onChange: (value: string) => void;
  events: readonly string[];
  /** The panel's answer to the last save (`webhook_template_invalid`). */
  serverError: string | undefined;
  errorId: string;
}) {
  const { t } = useLingui();
  const id = useId();
  const problemText = useTemplateProblemText();
  const problem = enabled ? templateProblem(value, events) : undefined;
  const placeholders = allowedPlaceholders(events);
  const statusId = `${id}-status`;
  const validText = t`The template is valid JSON and uses only offered placeholders.`;
  const statusText = problem !== undefined ? problemText(problem) : validText;
  const announcement = useSettledAnnouncement(enabled ? statusText : "", problem?.kind ?? "valid");

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <div className="flex items-start gap-2">
        <input
          id={`${id}-enabled`}
          type="checkbox"
          className={`${checkboxClass} mt-0.5`}
          checked={enabled}
          onChange={(event) => onEnabledChange(event.currentTarget.checked)}
          aria-describedby={`${id}-enabled-hint`}
        />
        <div className="flex min-w-0 flex-col gap-1">
          <label htmlFor={`${id}-enabled`} className="text-sm font-medium leading-snug">
            {t`Send a custom payload`}
          </label>
          <p id={`${id}-enabled-hint`} className="text-sm text-muted-foreground">
            <Trans>
              Without a template, Halvo sends its standard JSON (or a Discord message). A template
              is a JSON document whose text values may contain placeholders such as{" "}
              <code translate="no" className="font-mono">
                {placeholderExample}
              </code>
              ; each is replaced once with the event's value, never evaluated.
            </Trans>
          </p>
        </div>
      </div>
      {enabled && (
        <div className="flex min-w-0 flex-col gap-3 [--code-editor-height:18rem]">
          <p className="text-sm text-muted-foreground">
            <Trans>Press Esc, then Tab to leave the editor.</Trans>
          </p>
          <TemplateCode
            value={value}
            onChange={onChange}
            label={t`Payload template (JSON)`}
            description={[statusText, serverError].filter(Boolean).join(" ")}
            describedBy={[statusId, serverError !== undefined ? errorId : undefined]
              .filter(Boolean)
              .join(" ")}
          />
          {/* Announced only once typing settles and the kind of result changed, not per key (L4). */}
          <p role="status" className="sr-only">
            {announcement}
          </p>
          <div id={statusId} className="text-sm">
            {problem !== undefined ? (
              <p
                className="flex items-start gap-2 break-words text-destructive"
                data-template="invalid"
              >
                <CircleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                <span className="min-w-0">{statusText}</span>
              </p>
            ) : (
              <p className="flex items-start gap-2" data-template="valid">
                <CircleCheckIcon
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0 text-success"
                />
                <span>{validText}</span>
              </p>
            )}
          </div>
          {serverError !== undefined && (
            <p id={errorId} className="text-sm break-words text-destructive">
              {serverError}
            </p>
          )}
          <details className="rounded-lg border p-3 text-sm">
            <summary className="cursor-pointer font-medium">
              {t`Placeholders of the chosen events`}
            </summary>
            {placeholders.length === 0 ? (
              <p className="mt-2 text-muted-foreground">
                <Trans>Choose events to see their placeholders.</Trans>
              </p>
            ) : (
              <ul className="mt-2 flex flex-wrap gap-2">
                {placeholders.map((path) => (
                  <li key={path}>
                    <code
                      translate="no"
                      className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs break-all"
                    >
                      {`{{${path}}}`}
                    </code>
                  </li>
                ))}
              </ul>
            )}
          </details>
        </div>
      )}
    </div>
  );
}

/**
 * The text for a live region: it follows `text` only after typing has settled
 * for a moment, and only when the kind of result changed since the last
 * announcement, so a screen reader is not told about every keystroke.
 */
function useSettledAnnouncement(text: string, kind: string): string {
  const [announced, setAnnounced] = useState("");
  const lastKind = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (text === "") {
      lastKind.current = undefined;
      return;
    }
    const timer = window.setTimeout(() => {
      if (lastKind.current === kind) return;
      lastKind.current = kind;
      setAnnounced(text);
    }, ANNOUNCE_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [text, kind]);
  return text === "" ? "" : announced;
}

const ANNOUNCE_DELAY_MS = 800;

/** The editor itself; uncontrolled, so it starts from the value it mounts with. */
function TemplateCode({
  value,
  onChange,
  label,
  description,
  describedBy,
}: {
  value: string;
  onChange: (value: string) => void;
  label: string;
  description: string;
  describedBy: string;
}) {
  const handleRef = useRef<EditorHandle | null>(null);
  const [initial] = useState(value);
  const [shadow] = useState(() => supportsShadowEditor());
  const Editor = shadow ? CodeEditor : TextareaEditor;
  return (
    <Editor
      initialValue={initial}
      label={label}
      description={description}
      describedBy={describedBy}
      fileName="template.json"
      readOnly={false}
      tabIndents={false}
      onChange={() => onChange(handleRef.current?.getValue() ?? "")}
      onSave={() => {}}
      handleRef={handleRef}
    />
  );
}
