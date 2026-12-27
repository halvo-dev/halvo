// Labelled form controls for the egg editor and server creation. Each control is
// addressed by the JSON Pointer of its value, so a 422 `errors[].pointer` from the
// panel lands on the right field (AC-35, AC-37).
import { createContext, type ReactNode, useContext } from "react";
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
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", className)}>
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        type={type}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        autoComplete="off"
        spellCheck={false}
        className={cn("h-10", mono && "font-mono")}
        aria-invalid={error !== undefined}
        aria-describedby={describedBy(hint !== undefined && hintId, error !== undefined && errorId)}
        {...(inputMode !== undefined ? { inputMode } : {})}
        {...(maxLength !== undefined ? { maxLength } : {})}
        {...(placeholder !== undefined ? { placeholder } : {})}
      />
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
