// Page audit P-03 (TASK-0294): the permission part of the invite and edit
// dialogs. Presets first ("Nur zuschauen", "Konsole", "Moderation", "Alles
// außer Unterbenutzer"), then the grouped matrix for the fine print. A preset
// only sets keys the session holds (D16); the matching preset is pressed.
import { useLingui } from "@lingui/react/macro";
import { CheckIcon } from "lucide-react";
import { useId } from "react";
import { PermissionMatrix } from "@/features/subusers/permission-matrix";
import {
  applyPreset,
  matchingPreset,
  PRESETS,
  presetKeys,
  usePresetText,
} from "@/features/subusers/permission-summary";
import { cn } from "@/lib/utils";

export function PermissionPicker({
  selected,
  onChange,
  held,
  errors,
}: {
  selected: ReadonlySet<string>;
  onChange: (next: Set<string>) => void;
  held: ReadonlySet<string>;
  errors?: ReadonlyMap<string, string> | undefined;
}) {
  const { t } = useLingui();
  const presetText = usePresetText();
  const baseId = useId();
  const active = matchingPreset(selected, held);
  return (
    <div className="flex min-w-0 flex-col gap-5">
      <fieldset className="flex min-w-0 flex-col gap-2">
        <legend className="mb-1 text-sm font-medium">{t`Start from a preset`}</legend>
        <div className="grid min-w-0 gap-2 sm:grid-cols-2">
          {PRESETS.map((id) => {
            const { label, description } = presetText(id);
            const pressed = active === id;
            const usable = [...presetKeys(id)].some((key) => held.has(key));
            const descriptionId = `${baseId}-${id}`;
            // The button names the preset; its description sits beside it and the
            // button's hit area stretches over the whole card (axe
            // label-content-name-mismatch: no extra visible text in the button).
            return (
              <div
                key={id}
                className={cn(
                  "relative flex min-h-11 min-w-0 flex-col items-start gap-0.5 rounded-lg border px-3 py-2.5 transition-colors duration-200 has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring motion-reduce:transition-none",
                  pressed
                    ? "border-primary bg-primary/10"
                    : usable
                      ? "border-border-strong bg-secondary hover:bg-accent"
                      : "border-dashed border-border-strong",
                )}
              >
                <span className="flex w-full min-w-0 items-center gap-2 text-sm font-semibold">
                  <button
                    type="button"
                    aria-pressed={pressed}
                    aria-describedby={descriptionId}
                    disabled={!usable}
                    data-preset={id}
                    onClick={() => onChange(applyPreset(id, selected, held))}
                    className="min-w-0 flex-1 text-start break-words outline-none after:absolute after:inset-0 after:rounded-lg disabled:cursor-not-allowed disabled:text-muted-foreground"
                  >
                    {label}
                  </button>
                  {pressed && (
                    <CheckIcon aria-hidden="true" className="size-4 shrink-0 text-primary" />
                  )}
                </span>
                <span id={descriptionId} className="text-xs break-words text-muted-foreground">
                  {description}
                </span>
              </div>
            );
          })}
        </div>
      </fieldset>
      <PermissionMatrix
        legend={t`Permissions in detail`}
        selected={selected}
        onChange={onChange}
        held={held}
        errors={errors}
      />
    </div>
  );
}
