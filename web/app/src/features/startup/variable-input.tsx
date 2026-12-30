// One controlled input per variable by its rule type (SPEC-0002 variable rules,
// SPEC-0005 D27): booleans as switches with the egg's true/false values, enums
// as selects, integers and strings as text. Values and descriptions are text
// (T-B07). The panel validates; the UI never renders templates (D51).
import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { SettingsSwitch } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useRulesSummary } from "@/features/eggs/egg-preview";
import { selectClass } from "@/features/eggs/form-fields";
import type { EggVariableRules } from "@/lib/api";

export interface VariableLike {
  env_name: string;
  name: string;
  description: string;
  rules: EggVariableRules;
}

/** The egg's boolean values; `1`/`0` when the egg names none (D27). */
export function booleanValues(rules: EggVariableRules): { on: string; off: string } {
  return { on: rules.true_value ?? "1", off: rules.false_value ?? "0" };
}

export function VariableInput({
  id,
  variable,
  value,
  onChange,
  readOnly = false,
  error,
  note,
}: {
  id: string;
  variable: VariableLike;
  value: string;
  onChange: (value: string) => void;
  readOnly?: boolean;
  error?: string | undefined;
  /** Extra hint below the rules (e.g. "read only"). */
  note?: ReactNode;
}) {
  const { t } = useLingui();
  const rulesSummary = useRulesSummary({ hint: true });
  const rules = variable.rules;
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const describedBy = error !== undefined ? `${hintId} ${errorId}` : hintId;

  let control: ReactNode;
  switch (rules.type) {
    case "boolean": {
      const { on, off } = booleanValues(rules);
      const checked = value === on;
      control = (
        <div className="flex items-center gap-2">
          <SettingsSwitch
            id={id}
            checked={checked}
            disabled={readOnly}
            onChange={(event) => onChange(event.currentTarget.checked ? on : off)}
            aria-invalid={error !== undefined}
            aria-describedby={describedBy}
          />
          <Label htmlFor={id} className="leading-snug break-words">
            {variable.name}
          </Label>
        </div>
      );
      break;
    }
    case "enum":
      control = (
        <select
          id={id}
          value={value}
          disabled={readOnly}
          onChange={(event) => onChange(event.currentTarget.value)}
          className={selectClass}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
        >
          {!rules.values.includes(value) && (
            <option value={value}>{value === "" ? t`(empty)` : value}</option>
          )}
          {rules.values.map((option) => (
            <option key={option} value={option}>
              {option === "" ? t`(empty)` : option}
            </option>
          ))}
        </select>
      );
      break;
    case "integer":
    case "string":
      control = (
        <Input
          id={id}
          type="text"
          value={value}
          readOnly={readOnly}
          onChange={(event) => onChange(event.currentTarget.value)}
          autoComplete="off"
          spellCheck={false}
          className="h-10 font-mono read-only:border-border read-only:bg-muted"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
          {...(rules.type === "integer" ? { inputMode: "numeric" as const } : {})}
          {...(rules.type === "string" && rules.max_length !== null
            ? { maxLength: rules.max_length }
            : {})}
        />
      );
      break;
  }

  return (
    <div className="flex min-w-0 flex-col gap-2" data-variable={variable.env_name}>
      {rules.type !== "boolean" && (
        <Label htmlFor={id} className="flex-wrap leading-snug break-words">
          {variable.name}
        </Label>
      )}
      {control}
      <div id={hintId} className="flex flex-col gap-0.5 text-sm text-muted-foreground">
        {/* What it is comes first, the technical line second. */}
        {variable.description !== "" && <span className="break-words">{variable.description}</span>}
        <span className="text-xs leading-5 break-words">
          <code className="font-mono break-all">{variable.env_name}</code> · {rulesSummary(rules)}
        </span>
        {note !== undefined && <span className="text-xs leading-5 break-words">{note}</span>}
      </div>
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}
