// Page audit P-03 (TASK-0294): what a subuser can do, in words. The stored keys
// become one chip per area ("Konsole", "Dateien (nur lesen)", "Backups: 2 von
// 4"); raw keys stay out of the page (they are in the matrix's tooltips). The
// presets of the invite and edit dialogs live here too, so the chips and the
// presets describe the same areas.
import type { Permission } from "@halvo/permissions";
import { useLingui } from "@lingui/react/macro";
import { EyeIcon, type LucideIcon, ShieldCheckIcon } from "lucide-react";
import {
  AREA_ICON,
  IMPLICIT_PERMISSION,
  useGroupLabel,
} from "@/features/subusers/permission-matrix";
import { isGrantableToSubuser, serverPermissionGroups } from "@/lib/permissions";
import { cn } from "@/lib/utils";

/** The grantable keys per catalog area, without the implicit details key (D15). */
export function grantableAreas(): { group: string; keys: Permission[] }[] {
  return serverPermissionGroups()
    .map(({ group, keys }) => ({
      group,
      keys: keys.filter((key) => isGrantableToSubuser(key) && key !== IMPLICIT_PERMISSION),
    }))
    .filter(({ keys }) => keys.length > 0);
}

/** Keys that only look (`*.read`, reading file contents). */
export function isReadKey(key: string): boolean {
  return /\.read(_content)?$/.test(key);
}

export type AreaLevel = "full" | "read" | "partial";

export interface AreaSummary {
  group: string;
  held: number;
  total: number;
  level: AreaLevel;
}

/** One entry per area the keys touch, in catalog order. */
export function summarizePermissions(keys: Iterable<string>): AreaSummary[] {
  const set = new Set(keys);
  const out: AreaSummary[] = [];
  for (const { group, keys: areaKeys } of grantableAreas()) {
    const held = areaKeys.filter((key) => set.has(key));
    if (held.length === 0) continue;
    const level: AreaLevel =
      held.length === areaKeys.length ? "full" : held.every(isReadKey) ? "read" : "partial";
    out.push({ group, held: held.length, total: areaKeys.length, level });
  }
  return out;
}

/** Whether the keys hold every grantable key (one "all permissions" chip). */
export function holdsEverything(keys: Iterable<string>): boolean {
  const set = new Set(keys);
  return grantableAreas().every(({ keys: areaKeys }) => areaKeys.every((key) => set.has(key)));
}

export type PresetId = "view" | "console" | "moderation" | "all-but-subusers";

const CONSOLE_KEYS = [
  "server.console.read",
  "server.console.command",
  "server.power.start",
  "server.power.stop",
  "server.power.restart",
];

/** The keys of a preset, limited to what the catalog lets a subuser have. */
export function presetKeys(id: PresetId): Set<string> {
  const grantable = grantableAreas();
  const all = grantable.flatMap(({ keys }) => keys);
  let keys: string[];
  switch (id) {
    case "view":
      // Looking only; the list of other subusers and webhook targets stay private.
      keys = all.filter(
        (key) =>
          isReadKey(key) &&
          key !== "server.subusers.read" &&
          key !== "server.webhooks.read" &&
          key !== "server.files.read_content",
      );
      break;
    case "console":
      keys = CONSOLE_KEYS;
      break;
    case "moderation":
      keys = [
        ...CONSOLE_KEYS,
        "server.files.read",
        "server.files.read_content",
        "server.backups.read",
        "server.backups.create",
        "server.schedules.read",
        "server.activity.read",
        "server.allocations.read",
        "server.startup.read",
        "server.databases.read",
      ];
      break;
    case "all-but-subusers":
      keys = grantable.filter(({ group }) => group !== "subusers").flatMap(({ keys: k }) => k);
      break;
  }
  const allowed = new Set<string>(all);
  return new Set(keys.filter((key) => allowed.has(key)));
}

export const PRESETS: readonly PresetId[] = ["view", "console", "moderation", "all-but-subusers"];

/**
 * Applies a preset: the keys the session holds follow the preset; keys it
 * does not hold keep their state, because changing them would be refused (D16).
 */
export function applyPreset(
  id: PresetId,
  selected: ReadonlySet<string>,
  held: ReadonlySet<string>,
): Set<string> {
  const preset = presetKeys(id);
  const next = new Set<string>();
  for (const key of selected) if (!held.has(key)) next.add(key);
  for (const key of preset) if (held.has(key)) next.add(key);
  return next;
}

/** The preset the selection matches on the keys the session can change, if any. */
export function matchingPreset(
  selected: ReadonlySet<string>,
  held: ReadonlySet<string>,
): PresetId | undefined {
  const changeable = grantableAreas()
    .flatMap(({ keys }) => keys)
    .filter((key) => held.has(key));
  for (const id of PRESETS) {
    const preset = presetKeys(id);
    if (changeable.every((key) => preset.has(key) === selected.has(key))) {
      if (changeable.some((key) => preset.has(key))) return id;
    }
  }
  return undefined;
}

export function usePresetText() {
  const { t } = useLingui();
  return (id: PresetId): { label: string; description: string } => {
    switch (id) {
      case "view":
        return {
          label: t`View only`,
          description: t`Sees the console, files, backups and schedules, changes nothing.`,
        };
      case "console":
        return {
          label: t`Console`,
          description: t`Reads the console, sends commands, starts, stops and restarts.`,
        };
      case "moderation":
        return {
          label: t`Moderation`,
          description: t`Console and power, reads files, creates backups.`,
        };
      case "all-but-subusers":
        return {
          label: t`Everything except subusers`,
          description: t`Full access, but cannot invite or change other subusers.`,
        };
    }
  };
}

/** The chip text of one area. */
export function useAreaText() {
  const { t } = useLingui();
  const groupLabel = useGroupLabel();
  return (area: AreaSummary): string => {
    const label = groupLabel(area.group);
    const { held, total } = area;
    if (area.level === "full") return label;
    if (area.level === "read") return t`${label} (read only)`;
    return t`${label}: ${held} of ${total}`;
  };
}

/** The area chips of a permission set (the table cell and the own-access view). */
export function PermissionChips({
  keys,
  className,
}: {
  keys: readonly string[];
  className?: string;
}) {
  const { t } = useLingui();
  const areaText = useAreaText();
  const areas = summarizePermissions(keys);
  if (holdsEverything(keys)) {
    return (
      <ul className={cn("flex flex-wrap gap-1.5", className)} data-chips="all">
        <Chip icon={ShieldCheckIcon}>{t`All permissions`}</Chip>
      </ul>
    );
  }
  if (areas.length === 0) {
    return (
      <ul className={cn("flex flex-wrap gap-1.5", className)} data-chips="none">
        <Chip icon={EyeIcon}>{t`Server state only`}</Chip>
      </ul>
    );
  }
  return (
    <ul className={cn("flex flex-wrap gap-1.5", className)}>
      {areas.map((area) => (
        <Chip key={area.group} icon={AREA_ICON[area.group]} partial={area.level !== "full"}>
          {areaText(area)}
        </Chip>
      ))}
    </ul>
  );
}

function Chip({
  icon: Icon,
  partial: partialProp,
  children,
}: {
  icon: LucideIcon | undefined;
  partial?: boolean;
  children: string;
}) {
  const partial = partialProp ?? false;
  return (
    <li
      className={cn(
        "inline-flex max-w-full items-center gap-1.5 rounded-sm border px-1.5 py-px text-xs leading-5 font-medium break-words",
        partial
          ? "border-dashed border-border-strong bg-transparent text-muted-foreground"
          : "border-border-strong bg-subtle text-foreground",
      )}
      data-chip-level={partial ? "partial" : "full"}
    >
      {Icon !== undefined && <Icon aria-hidden="true" className="size-3 shrink-0" />}
      <span className="min-w-0">{children}</span>
    </li>
  );
}
