// The one form for a server's backup and database limit (SPEC-0006 D18,
// SPEC-0007 § 3), so both tabs show it in the same place and the same way: a
// panel below the list, the limit as its lead, saved on its own.
import { Trans } from "@lingui/react/macro";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useSectionDirty } from "@/features/admin-servers/admin-server-sections";
import { parseWhole } from "@/features/databases/database-model";

export function FeatureLimitForm({
  name,
  label,
  hint,
  current,
  max,
  saveLabel,
  invalidText,
  onSave,
  children,
}: {
  name: "backup_limit" | "database_limit";
  label: string;
  hint: ReactNode;
  current: number;
  max: number;
  saveLabel: string;
  /** Shown at the field for anything but a whole number from 0 to `max`. */
  invalidText: string;
  /** Saves the limit and says what is true now, or why it was not saved. */
  onSave: (limit: number) => Promise<{ status: string } | { error: string }>;
  /** What else belongs to the limit, e.g. a link; stands below the form. */
  children?: ReactNode;
}) {
  const id = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const [draft, setDraft] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const dirty = draft !== undefined && draft !== String(current);
  useSectionDirty(dirty && !pending);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    const value = parseWhole(draft ?? String(current), 0, max);
    if (value === undefined) {
      setError(invalidText);
      inputRef.current?.focus();
      return;
    }
    setError(undefined);
    setStatus("");
    setPending(true);
    const result = await onSave(value);
    setPending(false);
    if ("error" in result) {
      setError(result.error);
      inputRef.current?.focus();
      return;
    }
    setDraft(undefined);
    setStatus(result.status);
  }

  return (
    <Card>
      <CardContent className="flex flex-col gap-4">
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-2">
          <Label htmlFor={id}>{label}</Label>
          <div className="flex flex-wrap items-start gap-2">
            <Input
              ref={inputRef}
              id={id}
              name={name}
              type="number"
              inputMode="numeric"
              min={0}
              max={max}
              step={1}
              value={draft ?? String(current)}
              onChange={(event) => setDraft(event.currentTarget.value)}
              autoComplete="off"
              className="h-10 w-32 tabular-nums"
              aria-invalid={error !== undefined}
              aria-describedby={`${id}-hint${error !== undefined ? ` ${id}-error` : ""}`}
            />
            <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : saveLabel}
            </Button>
          </div>
          {error !== undefined && (
            <p id={`${id}-error`} className="text-sm break-words text-destructive">
              {error}
            </p>
          )}
          <p id={`${id}-hint`} className="max-w-prose text-sm text-muted-foreground">
            {hint}
          </p>
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </form>
        {children}
      </CardContent>
    </Card>
  );
}
