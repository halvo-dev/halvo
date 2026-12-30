// TASK-0597 AC-01: the server's own startup line, offered only for an egg in
// shell mode, with the line as it will run below it. The line is text of an
// admin: it is shown as text and never run or rendered here (S-12, D51).
import { Trans, useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { textareaClass } from "@/components/ui/control";
import { Label } from "@/components/ui/label";
import { checkboxClass } from "@/features/eggs/form-fields";
import {
  type KnownValue,
  type LineProblem,
  MAX_PLACEHOLDERS,
  type PreviewPart,
  previewLine,
} from "@/features/startup/shell-line";
import { cn } from "@/lib/utils";

/** Shown as text, never as a message placeholder (ICU braces). */
const PLACEHOLDER_EXAMPLE = "{{var.NAME}}";

export function useLineProblemText() {
  const { t } = useLingui();
  return (problem: LineProblem): string => {
    switch (problem.kind) {
      case "empty":
        return t`Enter a command, or use the command of the egg.`;
      case "too_long":
        return t`The command may be at most 4096 bytes long.`;
      case "control":
        return t`Write the command on one line, without line breaks or other control characters.`;
      case "syntax":
        return t`A placeholder is not complete. It starts with two opening braces and ends with two closing ones.`;
      case "too_many":
        return t`Use at most ${MAX_PLACEHOLDERS} placeholders.`;
      case "unknown_key":
        return t`The placeholder “${problem.key}” does not exist.`;
      case "undeclared":
        return t`The egg has no variable “${problem.key}”.`;
    }
  };
}

const partClass: Record<PreviewPart["kind"], string | undefined> = {
  text: undefined,
  value: "font-semibold text-foreground",
  hidden: "text-muted-foreground",
  open: "rounded-sm bg-primary/15 px-0.5 text-foreground",
};

/** Every part with its place in the line, which tells two equal parts apart. */
function withOffsets(parts: readonly PreviewPart[]) {
  let offset = 0;
  return parts.map((part) => {
    const entry = { offset, part };
    offset += part.text.length + 1;
    return entry;
  });
}

/** The line with the values of this page filled in; hidden ones stay `[redacted]`. */
function LinePreview({ parts }: { parts: readonly PreviewPart[] }) {
  return (
    <pre
      translate="no"
      className="min-w-0 rounded-lg border bg-muted/50 px-3 py-2.5 font-mono text-xs leading-relaxed [overflow-wrap:anywhere] whitespace-pre-wrap"
      data-command-preview=""
    >
      {withOffsets(parts).map(({ offset, part }) => (
        <span key={offset} className={partClass[part.kind]} data-part={part.kind}>
          {part.text}
        </span>
      ))}
    </pre>
  );
}

export function OwnCommandField({
  id,
  own,
  eggLine,
  onChange,
  error,
  known,
  children,
}: {
  /** The ID of the text field; its hint and error derive from it. */
  id: string;
  /** The server's own line; null uses the egg's command. */
  own: string | null;
  /** The egg's chosen command, where an own line starts from. */
  eggLine: string;
  onChange: (own: string | null) => void;
  error: string | undefined;
  known: (key: string) => KnownValue;
  /** The choice of the egg's command, where it belongs to the same form section. */
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const radio = (label: string, checked: boolean, choose: () => void) => (
    <label className="flex items-center gap-2 text-sm">
      <input
        type="radio"
        name={`${id}-kind`}
        className={checkboxClass}
        checked={checked}
        onChange={choose}
      />
      {label}
    </label>
  );
  return (
    <fieldset className="flex min-w-0 flex-col gap-3" data-own-command="">
      <legend className="mb-3 text-sm leading-none font-medium">{t`Startup command`}</legend>
      {radio(t`A command of the egg`, own === null, () => onChange(null))}
      {own === null && children !== undefined && (
        <div className="flex min-w-0 flex-col gap-2 ps-6">{children}</div>
      )}
      {radio(t`A command for this server only`, own !== null, () => onChange(eggLine))}
      {own !== null && (
        <div className="flex min-w-0 flex-col gap-2 ps-6">
          <Label htmlFor={id}>{t`Command line`}</Label>
          <textarea
            id={id}
            value={own}
            rows={4}
            onChange={(event) => onChange(event.currentTarget.value)}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            translate="no"
            className={cn(textareaClass, "font-mono break-all")}
            aria-invalid={error !== undefined}
            aria-describedby={error !== undefined ? `${id}-hint ${id}-error` : `${id}-hint`}
          />
          {error !== undefined && (
            <p id={`${id}-error`} className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              One line that the shell in the server's container runs. Placeholders such as{" "}
              <code className="font-mono text-xs">{PLACEHOLDER_EXAMPLE}</code> are filled in at the
              start.
            </Trans>
          </p>
        </div>
      )}
      <div className="flex min-w-0 flex-col gap-2">
        <h3 className="text-sm font-medium">
          <Trans>Preview with the current values</Trans>
        </h3>
        <LinePreview parts={previewLine(own ?? eggLine, known)} />
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            Values that only admins may see are replaced by [redacted]. The node fills in
            highlighted placeholders at the start.
          </Trans>
        </p>
      </div>
    </fieldset>
  );
}
