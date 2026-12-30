// TASK-0597 AC-02 (SPEC-0017 D2, F2-ER-11): the crash policy of one server.
// Every field says what it does when it is left alone: the node's default,
// with its value where the viewer may read the node.
import { Trans, useLingui } from "@lingui/react/macro";
import { RotateCcwIcon } from "lucide-react";
import { useRef } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  type Choice,
  CRASH_BOUNDS,
  type CrashDraft,
  type CrashField,
  type CrashNumberField,
  FOLLOW_NODE,
  followsNode,
  type NodeCrashDefaults,
  type NodeGap,
} from "@/features/admin-servers/lifecycle-model";
import { selectClass } from "@/features/eggs/form-fields";
import { NodeGapNote } from "@/features/nodes/locked-fields";

const CHOICES: readonly Choice[] = ["node", "on", "off"];

export type CrashErrors = Partial<Record<CrashField, string>>;

/** The texts for the refused fields of the crash policy, for the form's error map. */
export function useCrashErrorText() {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (field: CrashField): string => {
    if (field === "enabled" || field === "clean_exit_is_crash") {
      return t`Select one of the listed values.`;
    }
    const { min, max } = CRASH_BOUNDS[field as CrashNumberField];
    return t`Enter a whole number from ${n(min)} to ${n(max)}, or leave the field empty.`;
  };
}

/** The field of a 422 pointer below /crash_overrides or /crash_policy. */
export function crashFieldForPointer(pointer: string): CrashField | undefined {
  const field = /^\/crash_(?:overrides|policy)\/([a-z_]+)$/.exec(pointer)?.[1];
  return (Object.keys(FOLLOW_NODE) as CrashField[]).find((known) => known === field);
}

export function CrashFields({
  id,
  draft,
  onChange,
  defaults,
  gap,
  errors,
}: {
  id: string;
  draft: CrashDraft;
  onChange: (draft: CrashDraft) => void;
  /** The node's defaults; undefined while no node is chosen or it cannot be read. */
  defaults: NodeCrashDefaults | undefined;
  /** The node applies only its built-in lock window and excerpt. */
  gap: NodeGap | undefined;
  errors: CrashErrors;
}) {
  const { t, i18n } = useLingui();
  const firstRef = useRef<HTMLSelectElement>(null);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const describedBy = (field: CrashField, locked = false) =>
    `${id}-${field}-hint${locked ? ` ${id}-${field}-gap` : ""}${errors[field] !== undefined ? ` ${id}-${field}-error` : ""}`;
  const note = (field: CrashField, hint: string) => (
    <>
      <p id={`${id}-${field}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
      {errors[field] !== undefined && (
        <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
          {errors[field]}
        </p>
      )}
    </>
  );
  const choice = (field: "enabled" | "clean_exit_is_crash", label: string, hint: string) => (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={`${id}-${field}`}>{label}</Label>
      <select
        id={`${id}-${field}`}
        {...(field === "enabled" ? { ref: firstRef } : {})}
        className={selectClass}
        value={draft[field]}
        onChange={(event) => {
          const next = CHOICES.find((option) => option === event.currentTarget.value);
          if (next !== undefined) onChange({ ...draft, [field]: next });
        }}
        aria-invalid={errors[field] !== undefined}
        aria-describedby={describedBy(field)}
      >
        <option value="node">
          {defaults === undefined
            ? t`Follow the node`
            : defaults[field]
              ? t`Follow the node (currently on)`
              : t`Follow the node (currently off)`}
        </option>
        <option value="on">{t`On`}</option>
        <option value="off">{t`Off`}</option>
      </select>
      {note(field, hint)}
    </div>
  );
  const number = (field: CrashNumberField, label: string, hint: string) => {
    const follow =
      defaults === undefined
        ? t`Empty: the server follows its node.`
        : t`Empty: the server follows its node, currently ${n(defaults[field])}.`;
    return (
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-${field}`}>{label}</Label>
        <Input
          id={`${id}-${field}`}
          inputMode="numeric"
          autoComplete="off"
          value={draft[field]}
          onChange={(event) => onChange({ ...draft, [field]: event.currentTarget.value })}
          readOnly={gap !== undefined}
          className="h-10 tabular-nums read-only:bg-muted dark:read-only:bg-muted"
          aria-invalid={errors[field] !== undefined}
          aria-describedby={describedBy(field, gap !== undefined)}
        />
        {note(field, `${follow} ${hint}`)}
        {gap !== undefined && <NodeGapNote id={`${id}-${field}-gap`} field={field} gap={gap} />}
      </div>
    );
  };
  return (
    <fieldset className="flex min-w-0 flex-col gap-4" data-crash-fields="">
      <legend className="mb-3 text-sm leading-none font-medium">{t`Crash handling`}</legend>
      <div className="grid min-w-0 gap-5 sm:grid-cols-2 sm:items-start">
        {choice(
          "enabled",
          t`Restart after a crash`,
          t`Off: the server stays offline after a crash.`,
        )}
        {choice(
          "clean_exit_is_crash",
          t`Exit code 0 counts as a crash`,
          t`Stops requested through Halvo are never crashes.`,
        )}
        {number(
          "lock_seconds",
          t`Seconds between two crashes`,
          t`A second crash within this time ends the restarts until someone starts the server. 0: Halvo always restarts the server, after a pause of up to 60 seconds.`,
        )}
        {number(
          "excerpt_lines",
          t`Console lines after a crash`,
          t`Halvo repeats this many last lines in the server's console, 0 to 50.`,
        )}
      </div>
      <Button
        type="button"
        variant="outline"
        size="wrap"
        className="self-start"
        aria-disabled={followsNode(draft)}
        onClick={() => {
          if (followsNode(draft)) return;
          onChange(FOLLOW_NODE);
          firstRef.current?.focus();
        }}
      >
        <RotateCcwIcon aria-hidden="true" />
        <Trans>Use the node's crash settings</Trans>
      </Button>
    </fieldset>
  );
}
