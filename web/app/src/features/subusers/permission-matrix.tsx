// The subuser permission matrix (SPEC-0005 D14–D16, AC-34): every server key of
// the catalog grouped by catalog group, with the DE/EN description of
// `web/permissions`. Page audit P-03: each group is a disclosure with "x of y";
// the raw key is only a tooltip. A key the session does not hold on this server is
// disabled with an explanation, because granting or removing it would be
// refused (D16). `server.details.read` is implicit and always included (D15).
import { type Permission, permissions } from "@halvo/permissions";
import { useLingui } from "@lingui/react/macro";
import {
  ActivityIcon,
  ArchiveIcon,
  CalendarClockIcon,
  ChevronRightIcon,
  CircleAlertIcon,
  DatabaseIcon,
  FolderIcon,
  HardDriveIcon,
  type LucideIcon,
  NetworkIcon,
  PowerIcon,
  RocketIcon,
  ServerIcon,
  SettingsIcon,
  TerminalIcon,
  UsersIcon,
  WebhookIcon,
} from "lucide-react";
import { useId, useState } from "react";
import { checkboxClass } from "@/features/eggs/form-fields";
import { isGrantableToSubuser, serverPermissionGroups } from "@/lib/permissions";

export const IMPLICIT_PERMISSION: Permission = "server.details.read";

/** A small glyph per catalog area (decorative; the label names the area). */
export const AREA_ICON: Record<string, LucideIcon> = {
  details: ServerIcon,
  console: TerminalIcon,
  power: PowerIcon,
  files: FolderIcon,
  allocations: NetworkIcon,
  subusers: UsersIcon,
  startup: RocketIcon,
  settings: SettingsIcon,
  backups: ArchiveIcon,
  schedules: CalendarClockIcon,
  databases: DatabaseIcon,
  activity: ActivityIcon,
  webhooks: WebhookIcon,
  mounts: HardDriveIcon,
};

export function useGroupLabel() {
  const { t } = useLingui();
  return (group: string): string => {
    switch (group) {
      case "details":
        return t`Server`;
      case "console":
        return t`Console`;
      case "power":
        return t`Power`;
      case "files":
        return t`Files`;
      case "allocations":
        return t`Network`;
      case "subusers":
        return t`Subusers`;
      case "startup":
        return t`Startup`;
      case "settings":
        return t`Settings`;
      case "backups":
        return t`Backups`;
      case "schedules":
        return t`Schedules`;
      case "databases":
        return t`Databases`;
      case "activity":
        return t`Activity`;
      case "webhooks":
        return t`Webhooks`;
      case "mounts":
        return t`Mounts`;
      case "updates":
        return t`Updates`;
      default:
        return group;
    }
  };
}

/** The catalog description in the active locale (German for `de`, English otherwise). */
export function permissionDescription(key: Permission, locale: string): string {
  const description = permissions[key];
  return locale.startsWith("de") ? description.descriptionDe : description.descriptionEn;
}

export function PermissionMatrix({
  selected,
  onChange,
  held,
  readOnly = false,
  errors,
  legend,
}: {
  selected: ReadonlySet<string>;
  onChange: (next: Set<string>) => void;
  /** The session's effective_permissions on this server. */
  held: ReadonlySet<string>;
  readOnly?: boolean;
  /** Error text per key (from a 422/403 at /permissions/<i>). */
  errors?: ReadonlyMap<string, string> | undefined;
  legend: string;
}) {
  const { t, i18n } = useLingui();
  const groupLabel = useGroupLabel();
  const baseId = useId();
  const notHeldId = `${baseId}-not-held`;
  const implicitId = `${baseId}-implicit`;
  // P-03: every area is a disclosure, closed until opened; an area with an
  // error opens so its message and the refused box are visible (MWG accordion).
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const groups = serverPermissionGroups()
    .map(({ group, keys }) => ({ group, keys: keys.filter(isGrantableToSubuser) }))
    .filter(({ keys }) => keys.length > 0);
  const anyNotHeld = groups.some(({ keys }) =>
    keys.some((key) => key !== IMPLICIT_PERMISSION && !held.has(key)),
  );
  const errorGroups = new Set(
    groups
      .filter(({ keys }) => keys.some((key) => errors?.has(key) === true))
      .map(({ group }) => group),
  );

  return (
    <fieldset className="flex min-w-0 flex-col gap-3">
      <legend className="mb-1 text-sm font-medium">{legend}</legend>
      <p id={implicitId} className="text-sm text-muted-foreground">
        {t`Every subuser can see the server and its state; that permission is always included.`}
      </p>
      {anyNotHeld && !readOnly && (
        <p id={notHeldId} className="text-sm text-muted-foreground" data-note="not-held">
          {t`Permissions you do not have yourself are locked: you cannot grant or remove them.`}
        </p>
      )}
      <div className="flex min-w-0 flex-col divide-y rounded-lg border">
        {groups.map(({ group, keys }) => {
          const label = groupLabel(group);
          const total = keys.length;
          const count = keys.filter(
            (key) => key === IMPLICIT_PERMISSION || selected.has(key),
          ).length;
          const isOpen = open.has(group) || errorGroups.has(group);
          const Icon = AREA_ICON[group];
          return (
            <details
              key={group}
              open={isOpen}
              onToggle={(event) => {
                const nowOpen = event.currentTarget.open;
                setOpen((current) => {
                  if (current.has(group) === nowOpen) return current;
                  const next = new Set(current);
                  if (nowOpen) next.add(group);
                  else next.delete(group);
                  return next;
                });
              }}
              className="group/area min-w-0"
              data-group={group}
            >
              <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2.5 rounded-lg px-3 py-2 text-sm outline-none select-none hover:bg-muted/60 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-[-2px] focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
                <ChevronRightIcon
                  aria-hidden="true"
                  className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-open/area:rotate-90 motion-reduce:transition-none"
                />
                {Icon !== undefined && (
                  <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
                )}
                <span className="min-w-0 flex-1 font-medium break-words">{label}</span>
                {errorGroups.has(group) && (
                  <CircleAlertIcon
                    aria-hidden="true"
                    className="size-4 shrink-0 text-destructive"
                  />
                )}
                <span
                  className={
                    count === 0
                      ? "shrink-0 text-xs text-muted-foreground tabular-nums"
                      : "shrink-0 text-xs font-medium text-foreground tabular-nums"
                  }
                >
                  {t`${count} of ${total}`}
                </span>
              </summary>
              <fieldset className="flex min-w-0 flex-col gap-1 px-3 pt-1 pb-3 sm:ps-[2.625rem]">
                <legend className="sr-only">{label}</legend>
                <ul className="flex flex-col gap-1">
                  {keys.map((key) => {
                    const id = `${baseId}-${key}`;
                    const implicit = key === IMPLICIT_PERMISSION;
                    const notHeld = !implicit && !held.has(key);
                    const error = errors?.get(key);
                    const checked = implicit || selected.has(key);
                    const note = implicit
                      ? t`always included`
                      : notHeld && !readOnly
                        ? t`you do not have this permission`
                        : undefined;
                    const describedBy = [
                      note !== undefined ? `${id}-description` : undefined,
                      implicit ? implicitId : undefined,
                      notHeld && !readOnly ? notHeldId : undefined,
                      error !== undefined ? `${id}-error` : undefined,
                    ]
                      .filter((value): value is string => value !== undefined)
                      .join(" ");
                    return (
                      <li key={key} className="min-w-0" data-permission={key}>
                        {/* One hit target: the label wraps the box and its text (no dead zone).
                            The raw key is only a tooltip (P-03, AC-02). */}
                        <label
                          htmlFor={id}
                          title={key}
                          className="flex min-h-11 min-w-0 cursor-pointer items-start gap-2.5 rounded-md py-1.5 has-disabled:cursor-not-allowed"
                        >
                          <input
                            id={id}
                            type="checkbox"
                            name="permissions"
                            value={key}
                            className={`${checkboxClass} mt-0.5`}
                            checked={checked}
                            disabled={readOnly || implicit || notHeld}
                            aria-invalid={error !== undefined}
                            aria-labelledby={`${id}-label`}
                            aria-describedby={describedBy === "" ? undefined : describedBy}
                            onChange={(event) => {
                              const next = new Set(selected);
                              if (event.currentTarget.checked) next.add(key);
                              else next.delete(key);
                              onChange(next);
                            }}
                          />
                          <span className="flex min-w-0 flex-col gap-0.5">
                            <span id={`${id}-label`} className="text-sm leading-snug break-words">
                              {permissionDescription(key, i18n.locale)}
                            </span>
                            {note !== undefined && (
                              <span
                                id={`${id}-description`}
                                className="text-xs break-words text-muted-foreground"
                              >
                                {note}
                              </span>
                            )}
                            {error !== undefined && (
                              <span
                                id={`${id}-error`}
                                className="text-sm break-words text-destructive"
                              >
                                {error}
                              </span>
                            )}
                          </span>
                        </label>
                      </li>
                    );
                  })}
                </ul>
              </fieldset>
            </details>
          );
        })}
      </div>
      <KeyList
        keys={groups
          .flatMap(({ keys }) => keys)
          .filter((key) => key === IMPLICIT_PERMISSION || selected.has(key))}
      />
    </fieldset>
  );
}

/**
 * The raw catalog keys of the selection, for admins and API users (AC-02:
 * behind a disclosure, reachable by keyboard and touch, unlike a tooltip).
 */
export function KeyList({ keys }: { keys: readonly string[] }) {
  const { t } = useLingui();
  return (
    <details className="group/keys min-w-0">
      <summary className="inline-flex min-h-10 cursor-pointer list-none items-center gap-2 rounded-md pe-2 text-sm font-medium text-muted-foreground outline-none hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon
          aria-hidden="true"
          className="size-4 shrink-0 transition-transform duration-200 group-open/keys:rotate-90 motion-reduce:transition-none"
        />
        {t`Technical keys (${keys.length})`}
      </summary>
      <ul className="mt-1 flex flex-col gap-0.5 ps-6 rtl:ps-0 rtl:pe-6 font-mono text-xs text-muted-foreground">
        {keys.map((key) => (
          <li key={key} translate="no" className="break-all select-all">
            {key}
          </li>
        ))}
      </ul>
    </details>
  );
}
