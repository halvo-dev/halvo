// TASK-0597 AC-02 (F2-ER-05 to F2-ER-07): autostart and the time zone of one
// server, and what the stored OOM setting means on today's nodes.
import { Trans, useLingui } from "@lingui/react/macro";
import { RotateCcwIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { TimezoneCombobox } from "@/features/account/timezone-combobox";
import type { NodeGap } from "@/features/admin-servers/lifecycle-model";
import { checkboxClass } from "@/features/eggs/form-fields";
import { NodeGapNote } from "@/features/nodes/locked-fields";
import { cn } from "@/lib/utils";

/** One checkbox with its help below the label. */
export function CheckRow({
  id,
  label,
  hint,
  error,
  locked,
  note,
  ...input
}: {
  id: string;
  label: string;
  hint: string;
  error?: string | undefined;
  checked: boolean;
  disabled?: boolean;
  /** It keeps its value but stays reachable, so that `note` can say why. */
  locked?: boolean;
  /** Below the help, with the id `${id}-note`. */
  note?: ReactNode;
  onChange?: (checked: boolean) => void;
}) {
  const { onChange, ...state } = input;
  const describedBy = [
    `${id}-hint`,
    ...(note !== undefined ? [`${id}-note`] : []),
    ...(error !== undefined ? [`${id}-error`] : []),
  ].join(" ");
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <div className="flex items-start gap-2">
        <input
          {...state}
          id={id}
          type="checkbox"
          className={cn(checkboxClass, "mt-0.5 aria-disabled:opacity-50")}
          readOnly={onChange === undefined || locked === true}
          aria-disabled={locked === true ? true : undefined}
          onChange={(event) => {
            if (locked !== true) onChange?.(event.currentTarget.checked);
          }}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
        />
        <Label htmlFor={id} className="leading-snug">
          {label}
        </Label>
      </div>
      <p id={`${id}-hint`} className="ps-6 text-sm break-words text-muted-foreground">
        {hint}
      </p>
      {note !== undefined && <div className="ps-6">{note}</div>}
      {error !== undefined && (
        <p id={`${id}-error`} className="ps-6 text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

export function AutostartField({
  id,
  checked,
  onChange,
  gap,
  error,
}: {
  id: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  /** The node always starts the server again; a stored "no" can still go. */
  gap: NodeGap | undefined;
  error?: string | undefined;
}) {
  const { t } = useLingui();
  return (
    <CheckRow
      id={id}
      label={t`Start again after the node restarts`}
      hint={t`Only when the server was running before. A stopped, suspended or crash-locked server stays offline.`}
      checked={checked}
      onChange={onChange}
      locked={gap !== undefined && checked}
      note={
        gap !== undefined ? (
          <NodeGapNote id={`${id}-note`} field="autostart" gap={gap} />
        ) : undefined
      }
      error={error}
    />
  );
}

/** "" follows the node. */
export function ServerTimezoneField({
  id,
  value,
  onChange,
  gap,
  error,
}: {
  id: string;
  value: string;
  onChange: (zone: string) => void;
  /** The node cannot take a time zone; a stored one can still go. */
  gap: NodeGap | undefined;
  error: string | undefined;
}) {
  const { t } = useLingui();
  const [resets, setResets] = useState(0);
  const describedBy = `${id}-hint${gap !== undefined ? ` ${id}-gap` : ""}${error !== undefined ? ` ${id}-error` : ""}`;
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{t`Time zone`}</Label>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <div className="min-w-0 flex-1 basis-56">
          {gap !== undefined ? (
            <Input
              id={id}
              readOnly
              value={value === "" ? t`From the node` : value}
              className="h-10 max-w-sm read-only:bg-muted dark:read-only:bg-muted"
              aria-invalid={error !== undefined}
              aria-describedby={describedBy}
            />
          ) : (
            // Remounted by the reset, which also clears a half-typed search.
            <TimezoneCombobox
              key={resets}
              id={id}
              value={value}
              onChange={onChange}
              invalid={error !== undefined}
              describedBy={describedBy}
            />
          )}
        </div>
        {value !== "" && (
          <Button
            type="button"
            variant="outline"
            size="wrap"
            onClick={() => {
              onChange("");
              setResets((count) => count + 1);
              // The button goes away with the server's own time zone.
              requestAnimationFrame(() => document.getElementById(id)?.focus());
            }}
          >
            <RotateCcwIcon aria-hidden="true" />
            <Trans>Use the node's time zone</Trans>
          </Button>
        )}
      </div>
      <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
        {value === ""
          ? t`The server uses the time zone of its node.`
          : t`This server has its own time zone. It applies at the next start.`}
      </p>
      {gap !== undefined && <NodeGapNote id={`${id}-gap`} field="timezone" gap={gap} />}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

/** SPEC-0017 D1: stored, but without effect on every node of today. */
export function OomKillerFact({ id, requested }: { id: string; requested: boolean }) {
  const { t } = useLingui();
  const hint = t`cgroup v2 cannot turn the OOM killer off. A server that reaches its memory limit is ended, and that counts as a crash.`;
  return (
    <CheckRow
      id={id}
      label={t`OOM killer`}
      hint={requested ? hint : `${hint} ${t`Requested: off (has no effect on this system).`}`}
      checked
      disabled
    />
  );
}
