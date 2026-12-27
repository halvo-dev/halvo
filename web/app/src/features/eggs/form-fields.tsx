// Labelled form controls for the egg editor and server creation. Each control is
// addressed by the JSON Pointer of its value, so a 422 `errors[].pointer` from the
// panel lands on the right field (AC-35, AC-37).
import { createContext, type ReactNode, useContext, useId, useState } from "react";
import { selectClass, textareaClass } from "@/components/ui/control";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

export { selectClass, textareaClass };

export const checkboxClass = "size-4 shrink-0 accent-primary";

interface FieldErrors {
  /** Prefix of every element ID of this form (from `useId`). */
  formId: string;
  errors: ReadonlyMap<string, string>;
}

export const FieldErrorsContext = createContext<FieldErrors>({ formId: "form", errors: new Map() });

/** The DOM ID of the control for `pointer` in the form `formId`. */
export function fieldId(formId: string, pointer: string): string {
  return `${formId}-field${pointer.replaceAll("/", "-") || "-root"}`;
}

export function useField(pointer: string) {
  const { formId, errors } = useContext(FieldErrorsContext);
  const id = fieldId(formId, pointer);
  const error = errors.get(pointer);
  return { id, error, errorId: `${id}-error`, hintId: `${id}-hint` };
}

function describedBy(...ids: (string | false | undefined)[]): string | undefined {
  const list = ids.filter((value): value is string => typeof value === "string");
  return list.length > 0 ? list.join(" ") : undefined;
}

function FieldText({
  hint,
  hintId,
  error,
  errorId,
}: {
  hint: ReactNode;
  hintId: string;
  error: string | undefined;
  errorId: string;
}) {
  return (
    <>
      {hint !== undefined && (
        <p id={hintId} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </>
  );
}

interface BaseProps {
  pointer: string;
  label: string;
  hint?: ReactNode;
  className?: string;
}

/** The kind of line break in `value`; undefined for a value on one line. */
function lineBreakOf(value: string): string | undefined {
  return /\r\n|\r|\n/.exec(value)?.[0];
}

export function TextField({
  pointer,
  label,
  hint,
  className,
  value,
  onChange,
  mono = false,
  inputMode,
  type = "text",
  maxLength,
  placeholder,
}: BaseProps & {
  value: string;
  onChange: (value: string) => void;
  mono?: boolean;
  inputMode?: "numeric" | "url" | "text";
  type?: "text" | "url";
  maxLength?: number;
  placeholder?: string;
}) {
  const { id, error, errorId, hintId } = useField(pointer);
  // An <input> removes line breaks without a word. A value that comes with one gets a
  // field with several lines and keeps it, so the focus stays when the break is deleted.
  const [lineBreak, setLineBreak] = useState(() => lineBreakOf(value));
  if (lineBreak === undefined && lineBreakOf(value) !== undefined) {
    setLineBreak(lineBreakOf(value));
  }
  const shared = {
    id,
    value,
    spellCheck: false,
    autoComplete: "off",
    "aria-invalid": error !== undefined,
    "aria-describedby": describedBy(hint !== undefined && hintId, error !== undefined && errorId),
    ...(maxLength !== undefined ? { maxLength } : {}),
    ...(placeholder !== undefined ? { placeholder } : {}),
  };
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", className)}>
      <Label htmlFor={id}>{label}</Label>
      {lineBreak !== undefined ? (
        <textarea
          {...shared}
          rows={3}
          // A <textarea> reports every break as \n; the value keeps its own kind.
          onChange={(event) => onChange(event.currentTarget.value.replaceAll("\n", lineBreak))}
          className={cn(textareaClass, mono && "font-mono")}
        />
      ) : (
        <Input
          {...shared}
          type={type}
          onChange={(event) => onChange(event.currentTarget.value)}
          className={cn("h-10", mono && "font-mono")}
          {...(inputMode !== undefined ? { inputMode } : {})}
        />
      )}
      <FieldText hint={hint} hintId={hintId} error={error} errorId={errorId} />
    </div>
  );
}

/** A whole number edited as text (the draft keeps what the user typed). */
export function NumberField(
  props: BaseProps & { value: string; onChange: (value: string) => void },
) {
  return <TextField {...props} inputMode="numeric" />;
}

export function TextAreaField({
  pointer,
  label,
  hint,
  className,
  value,
  onChange,
  mono = false,
  wrap = false,
  rows = 4,
}: BaseProps & {
  value: string;
  onChange: (value: string) => void;
  mono?: boolean;
  /** Code that is one long line: it wraps instead of scrolling sideways. */
  wrap?: boolean;
  rows?: number;
}) {
  const { id, error, errorId, hintId } = useField(pointer);
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", className)}>
      <Label htmlFor={id}>{label}</Label>
      <textarea
        id={id}
        value={value}
        rows={rows}
        onChange={(event) => onChange(event.currentTarget.value)}
        spellCheck={!mono}
        className={cn(
          textareaClass,
          "grow",
          mono && "font-mono",
          mono && !wrap && "whitespace-pre",
          wrap && "break-all",
        )}
        aria-invalid={error !== undefined}
        aria-describedby={describedBy(hint !== undefined && hintId, error !== undefined && errorId)}
      />
      <FieldText hint={hint} hintId={hintId} error={error} errorId={errorId} />
    </div>
  );
}

export function SelectField<V extends string>({
  pointer,
  label,
  hint,
  className,
  value,
  onChange,
  options,
}: BaseProps & {
  value: V;
  onChange: (value: V) => void;
  options: readonly { value: V; label: string }[];
}) {
  const { id, error, errorId, hintId } = useField(pointer);
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", className)}>
      <Label htmlFor={id}>{label}</Label>
      <select
        id={id}
        value={value}
        onChange={(event) => {
          const next = options.find((option) => option.value === event.currentTarget.value);
          if (next !== undefined) onChange(next.value);
        }}
        className={selectClass}
        aria-invalid={error !== undefined}
        aria-describedby={describedBy(hint !== undefined && hintId, error !== undefined && errorId)}
      >
        {options.map((option) => (
          <option key={option.value} value={option.value}>
            {option.label}
          </option>
        ))}
      </select>
      <FieldText hint={hint} hintId={hintId} error={error} errorId={errorId} />
    </div>
  );
}

export function CheckboxField({
  pointer,
  label,
  hint,
  className,
  checked,
  onChange,
}: BaseProps & { checked: boolean; onChange: (checked: boolean) => void }) {
  const { id, error, errorId, hintId } = useField(pointer);
  return (
    <div className={cn("flex min-w-0 flex-col gap-1", className)}>
      <div className="flex items-start gap-2">
        <input
          id={id}
          type="checkbox"
          checked={checked}
          onChange={(event) => onChange(event.currentTarget.checked)}
          className={cn(checkboxClass, "mt-0.5")}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy(
            hint !== undefined && hintId,
            error !== undefined && errorId,
          )}
        />
        <Label htmlFor={id} className="leading-snug">
          {label}
        </Label>
      </div>
      {/* The help starts under the label, not under the box. */}
      <div className="flex min-w-0 flex-col gap-1 ps-6 empty:hidden">
        <FieldText hint={hint} hintId={hintId} error={error} errorId={errorId} />
      </div>
    </div>
  );
}

/** One choice of a few, each with an optional line of help. */
export function RadioField<V extends string>({
  pointer,
  legend,
  value,
  onChange,
  options,
  inline,
}: {
  /** For a value that a 422 can point at: an error link lands on the group. */
  pointer?: string;
  legend: string;
  value: V;
  onChange: (value: V) => void;
  options: readonly { value: V; label: string; hint?: string }[];
  /** Short labels without help: side by side. */
  inline?: boolean;
}) {
  const id = useId();
  const field = useField(pointer ?? `/${id}`);
  return (
    <fieldset
      id={field.id}
      tabIndex={pointer !== undefined ? -1 : undefined}
      className="min-w-0"
      aria-describedby={field.error !== undefined ? field.errorId : undefined}
    >
      <legend className="mb-3 text-sm leading-none font-medium">{legend}</legend>
      <div
        className={cn(
          "flex min-w-0",
          inline === true ? "flex-wrap gap-x-6 gap-y-2" : "flex-col gap-3",
        )}
      >
        {options.map((option) => {
          const optionId = `${id}-${option.value}`;
          return (
            <div key={option.value} className="flex min-w-0 items-start gap-2">
              <input
                id={optionId}
                type="radio"
                name={id}
                value={option.value}
                checked={value === option.value}
                onChange={() => onChange(option.value)}
                className={cn(checkboxClass, "mt-0.5")}
                aria-describedby={option.hint !== undefined ? `${optionId}-hint` : undefined}
              />
              <div className="flex min-w-0 flex-col gap-1">
                <label htmlFor={optionId} className="text-sm leading-snug">
                  {option.label}
                </label>
                {option.hint !== undefined && (
                  <p id={`${optionId}-hint`} className="text-sm break-words text-muted-foreground">
                    {option.hint}
                  </p>
                )}
              </div>
            </div>
          );
        })}
        <FieldText
          hint={undefined}
          hintId={field.hintId}
          error={field.error}
          errorId={field.errorId}
        />
      </div>
    </fieldset>
  );
}
