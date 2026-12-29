// The parts of the key form for keys in the format of another panel (SPEC-0016
// § Setup, TASK-0614): which panel the key is for, and the resource matrix of an
// application key.
import { Trans, useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Label } from "@/components/ui/label";
import {
  type CompatFormat,
  type CompatLevel,
  type CompatLevels,
  type CompatResourceId,
  compatResources,
  FORMAT_NAMES,
  type KeyFormat,
} from "@/features/account/api-key-compat";
import { checkboxClass } from "@/features/eggs/form-fields";
import { cn } from "@/lib/utils";

export function KeyFormatField({
  id,
  value,
  onChange,
  describedBy,
  error,
}: {
  id: string;
  value: KeyFormat;
  onChange: (format: KeyFormat) => void;
  describedBy: string | undefined;
  error: ReactNode;
}) {
  const { t } = useLingui();
  const hints: Record<KeyFormat, string> = {
    halvo: t`For your own scripts and for tools that know the Halvo API.`,
    pterodactyl: t`For a tool made for Pterodactyl, for example a billing module or a bot.`,
    pelican: t`For a tool made for Pelican.`,
  };
  return (
    <fieldset
      id={id}
      tabIndex={-1}
      className="flex min-w-0 flex-col gap-2"
      aria-describedby={describedBy}
    >
      <legend className="mb-2 text-sm font-medium">{t`Format`}</legend>
      {(Object.keys(FORMAT_NAMES) as KeyFormat[]).map((format) => (
        <div key={format} className="flex min-w-0 items-start gap-2">
          <input
            id={`${id}-${format}`}
            type="radio"
            name="format"
            className={cn(checkboxClass, "mt-1")}
            checked={value === format}
            onChange={() => onChange(format)}
            aria-describedby={`${id}-${format}-hint`}
          />
          <div className="flex min-w-0 flex-col">
            <Label
              htmlFor={`${id}-${format}`}
              translate="no"
              className="min-h-6 w-fit cursor-pointer leading-snug"
            >
              {FORMAT_NAMES[format]}
            </Label>
            <p id={`${id}-${format}-hint`} className="text-sm break-words text-muted-foreground">
              {hints[format]}
            </p>
          </div>
        </div>
      ))}
      {error}
    </fieldset>
  );
}

/** The names of the resources, as far as the panel of the format has them. */
export function useCompatResourceLabel() {
  const { t } = useLingui();
  return (id: CompatResourceId, format: CompatFormat): string => {
    switch (id) {
      case "users":
        return t`Users`;
      case "servers":
        return t`Servers`;
      case "nodes":
        return format === "pterodactyl"
          ? t`Nodes, allocations and locations`
          : t`Nodes and allocations`;
      case "eggs":
        return format === "pterodactyl" ? t`Nests and eggs` : t`Eggs`;
      case "database_hosts":
        return t`Database hosts`;
      case "server_databases":
        return t`Databases of servers`;
      case "mounts":
        return t`Mounts`;
      case "roles":
        return t`Roles`;
      case "webhooks":
        return t`Webhooks`;
    }
  };
}

/**
 * None, read, or read and write per resource. Each row is one group of radio
 * buttons (one Tab stop, arrow keys inside); in a wide form their columns line
 * up, in a narrow one a row wraps below its name.
 */
export function CompatMatrix({
  id,
  format,
  levels,
  onChange,
}: {
  id: string;
  format: CompatFormat;
  levels: CompatLevels;
  onChange: (levels: CompatLevels) => void;
}) {
  const { t } = useLingui();
  const label = useCompatResourceLabel();
  const names: Record<CompatLevel, string> = {
    none: t({ context: "access to a resource", message: "None" }),
    read: t({ context: "access to a resource", message: "Read" }),
    write: t({ context: "access to a resource", message: "Read and write" }),
  };
  return (
    <div className="@container min-w-0">
      <div className="flex min-w-0 flex-col divide-y rounded-lg border @xl:grid @xl:grid-cols-[minmax(0,1fr)_auto_auto_auto]">
        {compatResources(format).map((resource) => {
          const row = `${id}-${resource.id}`;
          const level = levels[resource.id] ?? "none";
          const choices: CompatLevel[] =
            resource.read.length > 0 ? ["none", "read", "write"] : ["none", "write"];
          const needs = resource.needs.length > 0;
          return (
            <div
              key={resource.id}
              role="radiogroup"
              aria-labelledby={`${row}-label`}
              aria-describedby={needs ? `${row}-hint` : undefined}
              data-compat-resource={resource.id}
              className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-1 px-3 py-2.5 @xl:col-span-full @xl:grid @xl:grid-cols-subgrid"
            >
              <div className="flex w-full min-w-0 flex-col">
                <span id={`${row}-label`} className="text-sm break-words">
                  {label(resource.id, format)}
                </span>
                {needs && (
                  <span id={`${row}-hint`} className="text-sm break-words text-muted-foreground">
                    <Trans>Also needs at least “Read” for the servers.</Trans>
                  </span>
                )}
              </div>
              {choices.map((choice) => (
                <Label
                  key={choice}
                  htmlFor={`${row}-${choice}`}
                  className={cn(
                    "min-h-6 cursor-pointer leading-snug font-normal pointer-coarse:min-h-11",
                    choice === "write" && "@xl:col-start-4",
                  )}
                >
                  <input
                    id={`${row}-${choice}`}
                    type="radio"
                    name={row}
                    className={checkboxClass}
                    checked={level === choice}
                    onChange={() => onChange({ ...levels, [resource.id]: choice })}
                  />
                  {names[choice]}
                </Label>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}
