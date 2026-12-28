// TASK-0594: the pieces the sections of a user's page share. The actions look
// like the ones of the server admin page (admin-servers/lifecycle-section.tsx):
// a title and what it does on the left, its buttons on the right.
import type { HTMLInputTypeAttribute, ReactNode } from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { cn } from "@/lib/utils";

/** One action: what it does on the left, its buttons on the right. */
export function ActionRow({
  title,
  text,
  children,
}: {
  title: string;
  text: ReactNode;
  children?: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-8 gap-y-3 not-first:border-t not-first:pt-4">
      <div className="flex min-w-0 max-w-prose grow basis-64 flex-col gap-1">
        <h3 className="text-sm font-semibold">{title}</h3>
        <div className="text-sm break-words text-muted-foreground">{text}</div>
      </div>
      {children !== undefined && <div className="flex flex-wrap gap-2">{children}</div>}
    </div>
  );
}

/** What became of the last action of a section; mounted from the start, so it is announced. */
export function ActionStatus({ children }: { children: string }) {
  return (
    <p role="status" className="text-sm break-words empty:sr-only">
      {children}
    </p>
  );
}

/** A labelled text field with its hint and error; `${id}` is the control. */
export function TextField({
  id,
  label,
  value,
  onChange,
  error,
  hint,
  type,
  mono,
  lockedBy,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  error: string | undefined;
  hint?: ReactNode;
  type?: HTMLInputTypeAttribute;
  /** An identifier: never translated, never corrected. */
  mono?: boolean;
  /** The ID of the text that says why the field cannot be changed. */
  lockedBy?: string | undefined;
}) {
  const locked = lockedBy !== undefined;
  const describedBy = [
    ...(hint !== undefined ? [`${id}-hint`] : []),
    ...(locked ? [lockedBy] : []),
    ...(error !== undefined ? [`${id}-error`] : []),
  ].join(" ");
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        type={type ?? "text"}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        readOnly={locked}
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        translate={mono === true ? "no" : undefined}
        aria-invalid={error !== undefined}
        aria-describedby={describedBy === "" ? undefined : describedBy}
        className={cn(
          "h-10 read-only:bg-muted dark:read-only:bg-muted",
          mono === true && "font-mono",
        )}
      />
      {hint !== undefined && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}
