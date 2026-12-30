// Form fields shared by the admin create form and the resource edit dialog
// (SPEC-0004 AC-36, AC-53; TASK-0034): CPU mode and dedicated cores, unlimited
// flags, the contention confirmation and the JVM settings. The controls are
// uncontrolled and read from FormData; 422 pointers map onto the field keys
// below. Nothing here computes a heap (ADR-0037, D22).
import { jvmProfileIds } from "@halvo/api-client";
import { Trans, useLingui } from "@lingui/react/macro";
import { type ReactNode, useState } from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import {
  type ExtraFlagsProblem,
  JVM_EXTRA_FLAGS_MAX,
  parseExtraFlags,
} from "@/features/resources/resource-model";
import type { Node, ServerCpuRequest, ServerJvmSettings } from "@/lib/api";

export type ResourceField =
  | "memory_mib"
  | "cpu_percent"
  | "disk_mib"
  | "unlimited_disk"
  | "unlimited_cpu"
  | "cpu_mode"
  | "dedicated_cores"
  | "jvm_mode"
  | "jvm_profile"
  | "jvm_extra_flags"
  | "confirm_contention";

const RESOURCE_POINTERS: Record<string, ResourceField> = {
  "/limits/memory_mib": "memory_mib",
  "/limits/cpu_percent": "cpu_percent",
  "/limits/disk_mib": "disk_mib",
  "/limits/unlimited": "unlimited_cpu",
  "/limits/unlimited/disk": "unlimited_disk",
  "/limits/unlimited/cpu": "unlimited_cpu",
  "/cpu": "cpu_mode",
  "/cpu/mode": "cpu_mode",
  "/cpu/dedicated_cores": "dedicated_cores",
  "/jvm": "jvm_mode",
  "/jvm/mode": "jvm_mode",
  "/jvm/profile": "jvm_profile",
  "/jvm/extra_flags": "jvm_extra_flags",
  "/confirm_unlimited_cpu_contention": "confirm_contention",
};

/** The resource field of a 422 pointer (`/cpu/...`, `/jvm/...`, `/limits/...`). */
export function resourceFieldForPointer(pointer: string): ResourceField | undefined {
  if (/^\/jvm\/extra_flags\/\d+$/.test(pointer)) return "jvm_extra_flags";
  return RESOURCE_POINTERS[pointer];
}

/** SPEC-0001 § Limits with the SPEC-0004 CPU cap of 6400 % (D53). */
export const RESOURCE_LIMITS = {
  memory_mib: { min: 128, max: 1_048_576 },
  cpu_percent: { min: 10, max: 6400 },
  disk_mib: { min: 256, max: 1_048_576 },
} as const;
/** The most memory and swap that a daemon below NodeLink v1.13 takes (TASK-0745). */
export const LEGACY_MEMORY_MAX_MIB = 65_536;
export const DEDICATED_CORES_MAX = 64;

export type FieldErrors = Partial<Record<string, string>>;

/** Texts for 422 and client errors of the resource fields. */
export function useResourceFieldText() {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (field: ResourceField): string => {
    switch (field) {
      case "memory_mib":
      case "cpu_percent":
      case "disk_mib": {
        const { min, max } = RESOURCE_LIMITS[field];
        return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
      }
      case "unlimited_disk":
        return t`Unlimited disk was refused. Check that you may give servers unlimited resources, or clear the box.`;
      case "unlimited_cpu":
        return t`Unlimited CPU cannot be combined with dedicated cores.`;
      case "cpu_mode":
        return t`Select shared or dedicated.`;
      case "dedicated_cores":
        return t`Enter a number of cores the node has free, from 1 to 64; CPU (%) must be the cores × 100.`;
      case "jvm_mode":
        return t`Select a JVM mode.`;
      case "jvm_profile":
        return t`Select a profile that supports the image's Java version.`;
      case "jvm_extra_flags":
        return t`Each flag starts with -X or -D, has no spaces and may not set the heap, GC, processor count or huge pages (except in mode off).`;
      case "confirm_contention":
        return t`Confirm the contention with servers that have unlimited CPU.`;
    }
  };
}

export function useExtraFlagsProblemText() {
  const { t, i18n } = useLingui();
  return (problem: ExtraFlagsProblem): string => {
    const line = new Intl.NumberFormat(i18n.locale).format(
      problem.kind === "too_many" ? 0 : problem.line,
    );
    switch (problem.kind) {
      case "too_many":
        return t`Enter at most ${JVM_EXTRA_FLAGS_MAX} flags.`;
      case "length":
        return t`Line ${line}: a flag has 2 to 256 bytes.`;
      case "pattern":
        return t`Line ${line}: a flag starts with -X or -D and has no spaces.`;
    }
  };
}

function ErrorText({ id, error }: { id: string; error: string | undefined }) {
  if (error === undefined) return null;
  return (
    <p id={id} className="text-sm break-words text-destructive">
      {error}
    </p>
  );
}

function describedBy(...ids: (string | false | undefined)[]): string | undefined {
  const value = ids.filter((id): id is string => typeof id === "string").join(" ");
  return value === "" ? undefined : value;
}

/** Checkbox with label, hint and error (WCAG: label, description, error text). */
function Checkbox({
  id,
  name,
  label,
  hint,
  error,
  defaultChecked,
  onChange,
}: {
  id: string;
  name: string;
  label: ReactNode;
  hint?: ReactNode;
  error: string | undefined;
  defaultChecked?: boolean;
  onChange?: ((checked: boolean) => void) | undefined;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      {/* The label wraps the box, so box, gap and text are one hit target. */}
      <Label htmlFor={id} className="items-start leading-snug font-normal break-words">
        <input
          id={id}
          name={name}
          type="checkbox"
          defaultChecked={defaultChecked}
          onChange={(event) => onChange?.(event.currentTarget.checked)}
          className={`${checkboxClass} mt-0.5`}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy(
            hint !== undefined && `${id}-hint`,
            error !== undefined && `${id}-error`,
          )}
        />
        <span className="min-w-0 font-medium">{label}</span>
      </Label>
      {hint !== undefined && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      <ErrorText id={`${id}-error`} error={error} />
    </div>
  );
}

/** "Unlimited disk" and "Unlimited CPU" (D40); render only with admin.servers.unlimited. */
export function UnlimitedFields({
  formId,
  errors,
  initial,
  onCpuChange,
}: {
  formId: string;
  errors: FieldErrors;
  initial?: { disk: boolean; cpu: boolean };
  onCpuChange?: ((checked: boolean) => void) | undefined;
}) {
  const { t } = useLingui();
  return (
    <div className="flex flex-col gap-3">
      <Checkbox
        id={`${formId}-unlimited_disk`}
        name="unlimited_disk"
        label={t`Unlimited disk`}
        hint={t`The disk limit is not enforced; only the node reserve protects the host.`}
        error={errors.unlimited_disk}
        defaultChecked={initial?.disk ?? false}
      />
      <Checkbox
        id={`${formId}-unlimited_cpu`}
        name="unlimited_cpu"
        label={t`Unlimited CPU`}
        hint={t`No CPU ceiling; CPU (%) then only sets the server's share when the node is busy.`}
        error={errors.unlimited_cpu}
        defaultChecked={initial?.cpu ?? false}
        onChange={onCpuChange}
      />
    </div>
  );
}

/** The contention confirmation of D46/D51 (unlimited CPU next to dedicated cores). */
export function ContentionField({ formId, errors }: { formId: string; errors: FieldErrors }) {
  const { t } = useLingui();
  return (
    <Checkbox
      id={`${formId}-confirm_contention`}
      name="confirm_unlimited_cpu_contention"
      label={t`I accept that servers with unlimited CPU and dedicated cores compete on this node`}
      hint={t`Needed when this change puts dedicated cores next to a server with unlimited CPU. The confirmation stays with the current dedicated allocations.`}
      error={errors.confirm_contention}
    />
  );
}

/** Reads the unlimited checkboxes; undefined when the fields are not shown. */
export function readUnlimited(
  data: FormData,
  shown: boolean,
): { disk: boolean; cpu: boolean } | undefined {
  if (!shown) return undefined;
  return { disk: data.get("unlimited_disk") === "on", cpu: data.get("unlimited_cpu") === "on" };
}

export type CpuMode = ServerCpuRequest["mode"];

/**
 * CPU mode and the number of dedicated cores (D14). Free cores come from the
 * node's core map minus the reserved shared cores (D46); `ownCores` are the
 * cores this server already holds (edit). Dedicated is disabled with a reason
 * when the node has no free core or has not reported its topology. Without
 * admin.nodes.manage the core map is not readable: dedicated stays possible
 * and the panel decides.
 */
export function CpuFields({
  formId,
  node,
  nodeLoading,
  nodeAccess = true,
  disabled = false,
  errors,
  initialMode = "shared",
  initialCores,
  ownCores = 0,
  onChange,
}: {
  formId: string;
  node: Node | undefined;
  nodeLoading: boolean;
  /** Whether the caller may read the node (admin.nodes.manage). */
  nodeAccess?: boolean;
  disabled?: boolean;
  errors: FieldErrors;
  initialMode?: CpuMode;
  initialCores?: number | null;
  ownCores?: number;
  onChange: (mode: CpuMode, cores: number) => void;
}) {
  const { t, i18n } = useLingui();
  const [mode, setMode] = useState<CpuMode>(initialMode);
  // The raw text, so the field can be empty while typing.
  const [cores, setCores] = useState<string>(String(initialCores ?? 1));
  const topology = node?.cpu_cores;
  const reserved = node?.settings?.reserved_shared_cores ?? 1;
  const notHeld = (topology ?? []).filter((core) => core.server_id === null).length;
  const available = Math.min(DEDICATED_CORES_MAX, Math.max(0, notHeld - reserved) + ownCores);
  const unknown = !nodeAccess;
  const unavailable = !unknown && (topology === null || topology === undefined || available === 0);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  let reason: string;
  if (unknown) {
    reason = t`Free cores are shown only with the permission to manage nodes; the panel checks them when you save.`;
  } else if (node === undefined) {
    reason = nodeLoading ? t`Loading the node's cores…` : t`Select a node to see its free cores.`;
  } else if (topology === null || topology === undefined) {
    reason = t`Dedicated cores are not available: the node has not reported its cores yet.`;
  } else if (available === 0) {
    reason = t`Dedicated cores are not available: no core is free beyond the ${n(reserved)} kept for shared servers.`;
  } else {
    reason = t`Up to ${n(available)} of ${n(topology.length)} physical cores can become dedicated (${n(reserved)} stay for shared servers). The panel checks the rest when you save.`;
  }
  const modeId = `${formId}-cpu_mode`;
  const coresId = `${formId}-dedicated_cores`;

  return (
    <div className="grid gap-4 sm:grid-cols-2">
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={modeId}>
          <Trans>CPU mode</Trans>
        </Label>
        <select
          id={modeId}
          name="cpu_mode"
          className={selectClass}
          value={mode}
          disabled={disabled}
          onChange={(event) => {
            const next = event.currentTarget.value === "dedicated" ? "dedicated" : "shared";
            setMode(next);
            onChange(next, Number(cores));
          }}
          aria-invalid={errors.cpu_mode !== undefined}
          aria-describedby={describedBy(
            `${modeId}-hint`,
            errors.cpu_mode !== undefined && `${modeId}-error`,
          )}
        >
          <option value="shared">{t`Shared`}</option>
          <option value="dedicated" disabled={unavailable && mode !== "dedicated"}>
            {t`Dedicated cores`}
          </option>
        </select>
        <p id={`${modeId}-hint`} className="text-sm break-words text-muted-foreground">
          {reason}
        </p>
        <ErrorText id={`${modeId}-error`} error={errors.cpu_mode} />
      </div>
      {mode === "dedicated" && (
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={coresId}>
            <Trans>Dedicated cores</Trans>
          </Label>
          <Input
            id={coresId}
            name="dedicated_cores"
            type="number"
            inputMode="numeric"
            autoComplete="off"
            min={1}
            max={unknown ? DEDICATED_CORES_MAX : Math.max(1, available)}
            step={1}
            value={cores}
            disabled={disabled}
            onChange={(event) => {
              const raw = event.currentTarget.value;
              setCores(raw);
              onChange(mode, Number(raw));
            }}
            className="h-10 tabular-nums"
            aria-invalid={errors.dedicated_cores !== undefined}
            aria-describedby={describedBy(
              `${coresId}-hint`,
              errors.dedicated_cores !== undefined && `${coresId}-error`,
            )}
          />
          <p id={`${coresId}-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              Whole physical cores with all their threads. CPU (%) is set to the cores × 100.
            </Trans>
          </p>
          <ErrorText id={`${coresId}-error`} error={errors.dedicated_cores} />
        </div>
      )}
    </div>
  );
}

/** Reads CPU mode and cores. */
export function readCpu(data: FormData): ServerCpuRequest {
  if (data.get("cpu_mode") !== "dedicated") return { mode: "shared", dedicated_cores: null };
  return { mode: "dedicated", dedicated_cores: Number(data.get("dedicated_cores") ?? "") };
}

/**
 * JVM mode, profile and extra flags (D23, ADR-0038). Profile IDs come from the
 * generated client; the heap and the chosen profile are computed by the panel.
 */
export function JvmFields({
  formId,
  errors,
  initial,
  heapHint,
}: {
  formId: string;
  errors: FieldErrors;
  initial?: ServerJvmSettings;
  heapHint: ReactNode;
}) {
  const { t } = useLingui();
  const [mode, setMode] = useState<ServerJvmSettings["mode"]>(initial?.mode ?? "auto");
  const modeId = `${formId}-jvm_mode`;
  const profileId = `${formId}-jvm_profile`;
  const flagsId = `${formId}-jvm_extra_flags`;
  const modeHint =
    mode === "auto"
      ? t`Halvo picks the profile and heap from the RAM, the CPU and the Java version.`
      : mode === "profile"
        ? t`Use the selected profile; the heap still follows the RAM.`
        : t`Halvo adds no JVM flags; only the extra flags below are used. SERVER_MEMORY stays the heap.`;

  return (
    <fieldset className="flex min-w-0 flex-col gap-4">
      <legend className="mb-3 text-sm font-medium">
        <Trans>JVM</Trans>
      </legend>
      <p className="-mt-2 text-sm text-muted-foreground">{heapHint}</p>
      <div className="grid gap-4 sm:grid-cols-2">
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={modeId}>
            <Trans>JVM mode</Trans>
          </Label>
          <select
            id={modeId}
            name="jvm_mode"
            className={selectClass}
            value={mode}
            onChange={(event) => {
              const value = event.currentTarget.value;
              setMode(value === "profile" ? "profile" : value === "off" ? "off" : "auto");
            }}
            aria-invalid={errors.jvm_mode !== undefined}
            aria-describedby={describedBy(
              `${modeId}-hint`,
              errors.jvm_mode !== undefined && `${modeId}-error`,
            )}
          >
            <option value="auto">{t`Automatic`}</option>
            <option value="profile">{t`Fixed profile`}</option>
            <option value="off">{t`Off (extra flags only)`}</option>
          </select>
          <p id={`${modeId}-hint`} className="text-sm break-words text-muted-foreground">
            {modeHint}
          </p>
          <ErrorText id={`${modeId}-error`} error={errors.jvm_mode} />
        </div>
        {mode === "profile" && (
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={profileId}>
              <Trans>JVM profile</Trans>
            </Label>
            <select
              id={profileId}
              name="jvm_profile"
              className={selectClass}
              defaultValue={initial?.profile ?? jvmProfileIds[0]}
              aria-invalid={errors.jvm_profile !== undefined}
              aria-describedby={errors.jvm_profile !== undefined ? `${profileId}-error` : undefined}
            >
              {jvmProfileIds.map((profile) => (
                <option key={profile} value={profile}>
                  {profile}
                </option>
              ))}
            </select>
            <ErrorText id={`${profileId}-error`} error={errors.jvm_profile} />
          </div>
        )}
      </div>
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={flagsId}>
          <Trans>Extra JVM flags</Trans>
        </Label>
        <textarea
          id={flagsId}
          name="jvm_extra_flags"
          rows={3}
          spellCheck={false}
          autoComplete="off"
          defaultValue={(initial?.extra_flags ?? []).join("\n")}
          className={`${textareaClass} font-mono`}
          aria-invalid={errors.jvm_extra_flags !== undefined}
          aria-describedby={describedBy(
            `${flagsId}-hint`,
            errors.jvm_extra_flags !== undefined && `${flagsId}-error`,
          )}
        />
        <p id={`${flagsId}-hint`} className="text-sm break-words text-muted-foreground">
          <Trans>
            One flag per line, for example -Dfile.encoding=UTF-8. At most 32; appended after Halvo's
            flags.
          </Trans>
        </p>
        <ErrorText id={`${flagsId}-error`} error={errors.jvm_extra_flags} />
      </div>
    </fieldset>
  );
}

/** Reads the JVM fields; the shape of extra flags is checked here, the rest by the panel. */
export function readJvm(data: FormData): { jvm: ServerJvmSettings; problem?: ExtraFlagsProblem } {
  const rawMode = data.get("jvm_mode");
  const mode = rawMode === "profile" ? "profile" : rawMode === "off" ? "off" : "auto";
  const rawProfile = data.get("jvm_profile");
  const profile =
    mode === "profile" ? (jvmProfileIds.find((id) => id === rawProfile) ?? jvmProfileIds[0]) : null;
  const { flags, problem } = parseExtraFlags(String(data.get("jvm_extra_flags") ?? ""));
  return {
    jvm: { mode, profile, extra_flags: flags },
    ...(problem !== undefined ? { problem } : {}),
  };
}
