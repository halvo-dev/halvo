// The one text search (TASK-0314, docs/design/patterns.md "Filters and
// search"): a labelled search input and an outline "Search" button in a form.
// Enter or the button applies the text (the caller puts it into the URL); typing
// alone sends nothing, so a screen reader hears one result line per search
// (the list's `role="status"` count) instead of one per keystroke. Escape in
// the field clears the draft and, if a text was applied, the search with it: an
// empty field over a filtered list would not say why rows are missing. Chips
// and selects next to it apply at once.
import { useLingui } from "@lingui/react/macro";
import { SearchIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

export function SearchField({
  label,
  value,
  onSearch,
  hint,
  error,
  placeholder,
  mono,
  pending,
  maxLength,
  actions,
  formLabel,
  clearOnSearch,
  className,
}: {
  label: string;
  /** The applied text (from the URL); the draft starts from it and follows it. */
  value: string;
  /** Applies the text; `false` refuses it (the caller shows `error`), focus stays in the field. */
  onSearch: (text: string) => boolean | undefined;
  hint?: ReactNode;
  /** A problem with the text (shown instead of the hint, the field is invalid). */
  error?: string | undefined;
  placeholder?: string;
  /** Identifiers: monospace text. */
  mono?: boolean;
  /** The search runs ("Searching…"); the button stays focusable. */
  pending?: boolean;
  maxLength?: number;
  /** More buttons after "Search" (e.g. "Clear search"). */
  actions?: ReactNode;
  /** The form's accessible name when the label is not enough. */
  formLabel?: string;
  /** The applied text becomes a filter chip elsewhere: empty the field after a search. */
  clearOnSearch?: boolean;
  className?: string;
}) {
  const { t } = useLingui();
  const id = useId();
  const [draft, setDraft] = useState(value);
  const [applied, setApplied] = useState(value);
  if (value !== applied) {
    setApplied(value);
    setDraft(value);
  }
  const busy = pending ?? false;
  const describedBy =
    error !== undefined ? `${id}-error` : hint !== undefined ? `${id}-hint` : undefined;

  function submit(event: FormEvent) {
    event.preventDefault();
    if (busy) return;
    if (onSearch(draft.trim()) === false) {
      document.getElementById(`${id}-input`)?.focus();
      return;
    }
    if (clearOnSearch === true) setDraft("");
  }

  return (
    <form
      noValidate
      onSubmit={submit}
      {...(formLabel !== undefined ? { "aria-label": formLabel } : {})}
      className={cn("flex min-w-0 flex-col gap-1.5", className)}
      data-search-field=""
    >
      <Label htmlFor={`${id}-input`}>{label}</Label>
      <div className="flex min-w-0 flex-wrap gap-2">
        <div className="relative min-w-0 flex-1 basis-48">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 start-3 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            id={`${id}-input`}
            type="search"
            value={draft}
            onChange={(event) => setDraft(event.currentTarget.value)}
            onKeyDown={(event) => {
              if (event.key !== "Escape" || busy) return;
              setDraft("");
              if (value !== "") onSearch("");
            }}
            autoComplete="off"
            spellCheck={false}
            className={cn("h-10 ps-9 pointer-coarse:h-11", mono === true && "font-mono rtl:ps-3 rtl:pe-9")}
            {...(placeholder !== undefined ? { placeholder } : {})}
            {...(maxLength !== undefined ? { maxLength } : {})}
            aria-invalid={error !== undefined}
            aria-describedby={describedBy}
          />
        </div>
        <Button
          type="submit"
          variant="outline"
          aria-disabled={busy}
          className="max-[23.5rem]:px-3"
        >
          <SearchIcon aria-hidden="true" />
          {/* On the narrowest phones the icon alone, so field and button share a line. */}
          <span className="max-[23.5rem]:sr-only">{busy ? t`Searching…` : t`Search`}</span>
        </Button>
        {actions}
      </div>
      {error !== undefined ? (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      ) : (
        hint !== undefined && (
          <p id={`${id}-hint`} className="text-xs text-muted-foreground">
            {hint}
          </p>
        )
      )}
    </form>
  );
}
