// Node settings (SPEC-0004 D42, D46, D50, § Behavior 18; AC-53): overallocation
// percentages, reserved shared cores and the memory reserve; TASK-0593
// (F2-AO-02) adds the CPU capacity and CPU overallocation. Only changed
// fields are sent (null or an absent field keeps a value); the panel checks
// every bound again.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, LockIcon, TriangleAlertIcon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { LockedNote, lockedFieldsOf } from "@/features/nodes/locked-fields";
import { nodeKeys } from "@/features/nodes/node-queries";
import { ApiError, api, type Node, type NodeSettings, type Schemas, unwrap } from "@/lib/api";
import { formatMiB, inputUnits } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

// TASK-0058 adds the backup controls; this form edits the four implemented
// settings and the two CPU fields of the node itself (TASK-0509).
type SettingsField = keyof Pick<
  NodeSettings,
  | "disk_overallocation_percent"
  | "memory_overallocation_percent"
  | "reserved_shared_cores"
  | "memory_reserve_mib"
>;
type CpuField = keyof Pick<Node, "cpu_capacity_percent" | "cpu_overallocation_percent">;
type Field = SettingsField | CpuField;
type Errors = Partial<Record<Field, string>>;

/** Defaults of D42, D46, D50 while a panel before TASK-0033 sends no settings. */
const DEFAULTS: NodeSettings = {
  disk_overallocation_percent: 0,
  memory_overallocation_percent: 0,
  reserved_shared_cores: 1,
  memory_reserve_mib: 1024,
};

const FIELDS: readonly Field[] = [
  "disk_overallocation_percent",
  "memory_overallocation_percent",
  "cpu_capacity_percent",
  "cpu_overallocation_percent",
  "reserved_shared_cores",
  "memory_reserve_mib",
];

/** The contract's bound for cpu_capacity_percent (100 = one logical core). */
export const CPU_CAPACITY_MAX = 25_600;

/** The stored value of a field; the CPU fields default to 0 (TASK-0509). */
function currentValue(node: Node, settings: NodeSettings, field: Field): number {
  switch (field) {
    case "cpu_capacity_percent":
    case "cpu_overallocation_percent":
      return node[field] ?? 0;
    default:
      return settings[field];
  }
}

/** The bounds of each field on this node (§ Behavior 18). */
export function settingsBounds(node: Node): Record<Field, { min: number; max: number }> {
  const cores = node.cpu_cores?.length ?? 0;
  const ram = node.allocation?.memory_total_mib ?? null;
  return {
    disk_overallocation_percent: { min: 0, max: 1000 },
    memory_overallocation_percent: { min: 0, max: 1000 },
    cpu_capacity_percent: { min: 0, max: CPU_CAPACITY_MAX },
    cpu_overallocation_percent: { min: 0, max: 1000 },
    // Unknown topology → only 1 (D46).
    reserved_shared_cores: { min: 1, max: Math.max(1, cores) },
    // Unknown RAM → only the default 1024 (D50).
    memory_reserve_mib:
      ram === null ? { min: 1024, max: 1024 } : { min: 512, max: Math.max(512, ram - 1024) },
  };
}

export function NodeSettingsForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const mib = inputUnits.mib();
  const hostShare = formatMiB(1024, i18n.locale);
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const settings = node.settings ?? DEFAULTS;
  const bounds = settingsBounds(node);
  // SPEC-0014 D7, D59: under --no-remote-settings the node keeps its local
  // values for these fields; the panel answers a change with 409.
  const locked = lockedFieldsOf(node);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [saved, setSaved] = useState<"none" | "saved" | "over">("none");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  function label(field: Field): string {
    switch (field) {
      case "disk_overallocation_percent":
        return t`Disk overallocation (%)`;
      case "memory_overallocation_percent":
        return t`Memory overallocation (%)`;
      case "cpu_capacity_percent":
        return t`CPU capacity (%)`;
      case "cpu_overallocation_percent":
        return t`CPU overallocation (%)`;
      case "reserved_shared_cores":
        return t`Reserved shared cores`;
      case "memory_reserve_mib":
        return t`Memory reserve for the host (${mib})`;
    }
  }

  function hint(field: Field): string {
    const { min, max } = bounds[field];
    switch (field) {
      case "disk_overallocation_percent":
        return t`0 to 1000. How far the disk limits of all servers may exceed the capacity; the disk reserve is never overallocated.`;
      case "memory_overallocation_percent":
        return t`0 to 1000. Scales the node's RAM, never the memory reserve.`;
      case "cpu_capacity_percent":
        return t`0 to ${n(max)}. 100 equals one logical core; 0 uses the capacity the node reports.`;
      case "cpu_overallocation_percent":
        return t`0 to 1000. Extra shared CPU in percent of the capacity; dedicated cores still need free cores.`;
      case "reserved_shared_cores":
        return node.cpu_cores === null || node.cpu_cores === undefined
          ? t`Only 1 while the core topology is unknown. Cores that dedicated servers can never take.`
          : t`${n(min)} to ${n(max)}. Physical cores that dedicated servers can never take.`;
      case "memory_reserve_mib":
        return node.allocation?.memory_total_mib === null ||
          node.allocation?.memory_total_mib === undefined
          ? t`Only 1024 while the node's RAM is unknown.`
          : t`${n(min)} to ${n(max)} (the node's RAM minus ${hostShare}). RAM kept free for the host.`;
    }
  }

  function rangeError(field: Field): string {
    const { min, max } = bounds[field];
    return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const next: Errors = {};
    const body: Schemas["NodeSettingsUpdate"] = {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
    };
    let changed = false;
    for (const field of FIELDS) {
      if (locked.has(field)) continue;
      const raw = String(data.get(field) ?? "").trim();
      const value = Number(raw);
      const stored = currentValue(node, settings, field);
      // An unchanged value is kept by null (or left out); only changed values
      // are checked, so a stored value outside today's bounds never blocks
      // other fields.
      if (raw !== "" && value === stored) continue;
      const { min, max } = bounds[field];
      if (raw === "" || !Number.isInteger(value) || value < min || value > max) {
        next[field] = rangeError(field);
        continue;
      }
      if (value !== stored) {
        body[field] = value;
        changed = true;
      }
    }
    setErrors(next);
    setFormError(undefined);
    setSaved("none");
    if (Object.keys(next).length > 0) {
      setFocusRequest((count) => count + 1);
      return;
    }
    if (!changed) {
      setFormError(t`Nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body,
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      // The form is not remounted (focus stays on the button); show the values
      // the panel stored. A background refetch never touches the inputs.
      const stored = updated.settings ?? settings;
      for (const field of FIELDS) {
        const input = formRef.current?.elements.namedItem(field);
        if (input instanceof HTMLInputElement) {
          input.value = String(currentValue(updated, stored, field));
        }
      }
      void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
      setSaved(updated.allocation?.over_allowed === true ? "over" : "saved");
    } catch (error) {
      if (!(error instanceof ApiError)) {
        setFormError(t`The settings could not be saved. Check your connection and try again.`);
        return;
      }
      if (error.code === "validation_failed" && error.fieldErrors.length > 0) {
        const mapped: Errors = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const field = FIELDS.find((name) => fieldError.pointer === `/${name}`);
          if (field === undefined) unmapped = true;
          else mapped[field] = rangeError(field);
        }
        setErrors(mapped);
        if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
        setFocusRequest((count) => count + 1);
      } else if (error.code === "cpu_cores_unavailable") {
        setErrors({
          reserved_shared_cores: t`The current dedicated servers leave too few shared cores for this value.`,
        });
        setFocusRequest((count) => count + 1);
      } else {
        setFormError(
          error.code !== undefined
            ? problemMessage(i18n, error.code)
            : t`The settings could not be saved. Try again.`,
        );
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <PreviewSection title={t`Settings`}>
      <form
        ref={formRef}
        noValidate
        onSubmit={(event) => void handleSubmit(event)}
        className="flex max-w-3xl flex-col gap-4"
      >
        {formError !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription>{formError}</AlertDescription>
          </Alert>
        )}
        {node.remote_settings_disabled === true && (
          // TASK-0309 (density rule 10): static notice, no live region; why the
          // fields are locked sits behind "Details".
          <Callout
            data-remote-settings-disabled=""
            icon={<LockIcon aria-hidden="true" />}
            title={<Trans>Remote settings are turned off on this node</Trans>}
            description={<Trans>Change the locked fields in the node's configuration.</Trans>}
            detailsLabel={<Trans>Details</Trans>}
            details={
              <p>
                <Trans>
                  This node runs with remote settings turned off (--no-remote-settings). It keeps
                  its own values for the locked fields below; change them in the node's
                  configuration. Security settings are still applied.
                </Trans>
              </p>
            }
          />
        )}
        <div className="grid gap-4 sm:grid-cols-2">
          {FIELDS.map((field) => {
            const fieldId = `${id}-${field}`;
            const error = errors[field];
            const isLocked = locked.has(field);
            return (
              <div key={field} className="flex min-w-0 flex-col gap-2">
                <Label htmlFor={fieldId} className="leading-snug">
                  {label(field)}
                </Label>
                <Input
                  id={fieldId}
                  name={field}
                  type="number"
                  inputMode="numeric"
                  min={bounds[field].min}
                  max={bounds[field].max}
                  step={1}
                  defaultValue={currentValue(node, settings, field)}
                  readOnly={isLocked}
                  autoComplete="off"
                  className="h-10 tabular-nums read-only:bg-muted"
                  aria-invalid={error !== undefined}
                  aria-describedby={`${fieldId}-hint${isLocked ? ` ${fieldId}-locked` : ""}${error !== undefined ? ` ${fieldId}-error` : ""}`}
                />
                <p id={`${fieldId}-hint`} className="text-sm break-words text-muted-foreground">
                  {hint(field)}
                </p>
                {isLocked && <LockedNote id={`${fieldId}-locked`} field={field} />}
                {error !== undefined && (
                  <p id={`${fieldId}-error`} className="text-sm break-words text-destructive">
                    {error}
                  </p>
                )}
              </div>
            );
          })}
        </div>
        <p className="text-sm text-muted-foreground">
          <Trans>
            A change affects only new servers and resource increases; running and existing servers
            keep their limits.
          </Trans>
        </p>
        <div>
          {/* aria-disabled, not disabled: a disabled button drops keyboard focus
              while the request runs; handleSubmit ignores a second submit. */}
          <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
            {pending ? <Trans>Saving…</Trans> : <Trans>Save settings</Trans>}
          </Button>
        </div>
      </form>
      <div role="status" className="text-sm">
        {saved === "saved" && <Trans>The settings were saved.</Trans>}
        {saved === "over" && (
          <span className="flex items-start gap-2 font-medium text-destructive">
            <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <Trans>
              The settings were saved. Current allocations exceed the new limit; new servers and
              memory increases are refused until it fits.
            </Trans>
          </span>
        )}
      </div>
    </PreviewSection>
  );
}
