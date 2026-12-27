// The rows of the node's settings (TASK-0640 Q2): the look of the panel
// settings (components/layout/settings-layout.tsx) for groups that are one
// request each and so have their own save button in their last row.
import { Trans } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { SettingsRow } from "@/components/layout/settings-layout";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";

/** The rows of a form inside a `SettingsPanel`. */
export const settingsFormClass = "flex min-w-0 flex-col divide-y";

/** The padding of a row that is not a `SettingsRow` (a note, the save row). */
export const plainRowClass = "min-w-0 px-4 py-3.5 sm:px-[1.4375rem]";

/** The width of a number; a full row would promise a longer value. */
export const numberFieldClass =
  "h-10 max-w-60 tabular-nums read-only:bg-muted dark:read-only:bg-muted";

/**
 * One field: its label and help on the left, the control with its notes and
 * its error on the right. The help is `${fieldId}-hint`, the error
 * `${fieldId}-error`; the control names both in `aria-describedby`.
 */
export function FieldRow({
  fieldId,
  label,
  hint,
  error,
  toggle,
  children,
}: {
  fieldId: string;
  label: ReactNode;
  hint: ReactNode;
  error?: string | undefined;
  /** The control is a switch and stays beside its label. */
  toggle?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <SettingsRow
      label={
        <Label id={`${fieldId}-label`} htmlFor={fieldId} className="leading-snug">
          {label}
        </Label>
      }
      description={<span id={`${fieldId}-hint`}>{hint}</span>}
      toggle={toggle}
    >
      {children}
      {error !== undefined && (
        <p id={`${fieldId}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </SettingsRow>
  );
}

/** The last row of a group: what a save means, what went wrong, the button and its result. */
export function SaveFooter({
  label,
  pending,
  note,
  error,
  children,
}: {
  /** What the button says, e.g. "Save details". */
  label: ReactNode;
  pending: boolean;
  note?: ReactNode;
  error?: string | undefined;
  /** The result: a `role="status"` line that stays mounted. */
  children: ReactNode;
}) {
  return (
    <div className={`${plainRowClass} flex flex-col gap-3`}>
      {error !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      {note !== undefined && (
        <p className="text-sm text-pretty break-words text-muted-foreground">{note}</p>
      )}
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2">
        {/* aria-disabled, not disabled: a disabled button drops keyboard focus
            while the request runs; the form ignores a second submit. */}
        <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Saving…</Trans> : label}
        </Button>
        {children}
      </div>
    </div>
  );
}
