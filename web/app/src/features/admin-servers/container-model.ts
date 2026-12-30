// TASK-0592 (F2-ER-01, F2-ER-03, F2-ER-08, F2-ER-09): the per-server container
// limits of TASK-0508: swap, the PID limit, Docker labels and /tmp. The bounds
// give early feedback only; the panel checks every value again (S-01). The
// fields are uncontrolled and read from FormData, by the create form and by
// the edit sheet of the server page.
import type { AdminServer, NodeSettings, Schemas, ServerLimits } from "@/lib/api";

export type ContainerOverrides = Schemas["ServerContainerSettings"];
type DockerLabel = NonNullable<ContainerOverrides["docker_labels"]>[number];

export const CONTAINER_BOUNDS = {
  swap_mib: { min: -1, max: 1_048_576 },
  pids: { min: 1, max: 32_768 },
  tmpfs_size_mib: { min: 1, max: 4096 },
} as const;
export type ContainerNumberField = keyof typeof CONTAINER_BOUNDS;

export const DOCKER_LABELS_MAX = 32;
const LABEL_KEY = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/;
/** The prefixes of Halvo, Docker and the image format (case-sensitive). */
const RESERVED_LABEL = /^(?:halvo\.|com\.docker\.|io\.containerd\.|org\.opencontainers\.)/;
const LABEL_VALUE_BYTES = 256;

/** What a node uses while it has no setting of its own (contracts NodeSettings). */
const BUILT_IN = { pids: 512, tmpfs_size_mib: 100, tmpfs_exec: false } as const;

export interface NodeDefaults {
  pids: number;
  tmpfs_size_mib: number;
  tmpfs_exec: boolean;
}

/** The container defaults of a node; undefined while its settings are not known. */
export function nodeDefaults(settings: NodeSettings | undefined): NodeDefaults | undefined {
  if (settings === undefined) return undefined;
  return {
    pids: settings.pids ?? BUILT_IN.pids,
    tmpfs_size_mib: settings.tmpfs_size_mib ?? BUILT_IN.tmpfs_size_mib,
    tmpfs_exec: settings.tmpfs_exec ?? BUILT_IN.tmpfs_exec,
  };
}

/** One server's own values; an undefined one follows the node. */
export interface ContainerValues {
  swap: number;
  pids: number | undefined;
  tmpfsSize: number | undefined;
  tmpfsExec: boolean | undefined;
  labels: DockerLabel[];
}

export function containerValues(
  limits: ServerLimits,
  overrides: AdminServer["container_settings"],
): ContainerValues {
  return {
    swap: limits.swap_mib ?? 0,
    pids: limits.pids,
    tmpfsSize: overrides?.tmpfs_size_mib,
    tmpfsExec: overrides?.tmpfs_exec,
    labels: overrides?.docker_labels ?? [],
  };
}

export type LabelProblem = "key" | "reserved" | "duplicate" | "value";

export function labelProblem(
  label: DockerLabel,
  earlier: readonly DockerLabel[],
): LabelProblem | undefined {
  if (!LABEL_KEY.test(label.key)) return "key";
  if (RESERVED_LABEL.test(label.key)) return "reserved";
  if (earlier.some((other) => other.key === label.key)) return "duplicate";
  if (new TextEncoder().encode(label.value).length > LABEL_VALUE_BYTES) return "value";
  return undefined;
}

const KEY_PREFIX = "docker_label_key:";
const VALUE_PREFIX = "docker_label_value:";
/** The control names of one label row; the row ID survives the removal of other rows. */
export const labelKeyField = (row: string) => `${KEY_PREFIX}${row}`;
export const labelValueField = (row: string) => `${VALUE_PREFIX}${row}`;

/** Why a field was refused; the field names are the control names. */
export type ContainerProblem =
  | "range"
  | "pids_kept"
  | "exec"
  | "too_many_labels"
  | "label_refused"
  | `label_${LabelProblem}`;

export interface ContainerRead {
  values: ContainerValues;
  /** Label row IDs in the order of `values.labels`, to place a 422 pointer. */
  rows: string[];
  problems: Partial<Record<string, ContainerProblem>>;
}

function readNumber(
  data: FormData,
  field: ContainerNumberField,
  problems: ContainerRead["problems"],
): number | undefined {
  const raw = String(data.get(field) ?? "").trim();
  if (raw === "") return undefined;
  const value = Number(raw);
  const { min, max } = CONTAINER_BOUNDS[field];
  if (!/^-?\d+$/.test(raw) || value < min || value > max) problems[field] = "range";
  return value;
}

/**
 * Reads the container fields. `current` are the server's stored values: a
 * field that is not in the form (locked) keeps them, and a stored PID limit
 * cannot be emptied, because the contract reads an absent `pids` as "keep".
 */
export function readContainer(data: FormData, current: ContainerValues): ContainerRead {
  const problems: ContainerRead["problems"] = {};
  let swap = current.swap;
  if (data.has("swap_mib")) {
    const read = readNumber(data, "swap_mib", problems);
    if (read === undefined) problems.swap_mib = "range";
    else swap = read;
  }
  let pids = current.pids;
  if (data.has("pids")) {
    const read = readNumber(data, "pids", problems);
    if (read !== undefined) pids = read;
    else if (current.pids !== undefined) problems.pids = "pids_kept";
  }
  const exec = data.get("tmpfs_exec");
  const labels: DockerLabel[] = [];
  const rows: string[] = [];
  for (const [name, raw] of data.entries()) {
    if (!name.startsWith(KEY_PREFIX)) continue;
    const row = name.slice(KEY_PREFIX.length);
    const label = {
      key: String(raw).trim(),
      value: String(data.get(labelValueField(row)) ?? ""),
    };
    // A row nobody filled in is no label.
    if (label.key === "" && label.value === "") continue;
    const problem = labelProblem(label, labels);
    if (problem !== undefined) {
      problems[problem === "value" ? labelValueField(row) : labelKeyField(row)] =
        `label_${problem}`;
    }
    labels.push(label);
    rows.push(row);
  }
  if (labels.length > DOCKER_LABELS_MAX) problems.docker_labels = "too_many_labels";
  return {
    values: {
      swap,
      pids,
      tmpfsSize: readNumber(data, "tmpfs_size_mib", problems),
      tmpfsExec: exec === "on" ? true : exec === "off" ? false : undefined,
      labels,
    },
    rows,
    problems,
  };
}

/** The control a 422 pointer belongs to, and what to say there. */
export function containerFieldForPointer(
  pointer: string,
  rows: readonly string[],
): { field: string; problem: ContainerProblem } | undefined {
  switch (pointer) {
    case "/limits/swap_mib":
      return { field: "swap_mib", problem: "range" };
    case "/limits/pids":
      return { field: "pids", problem: "range" };
    case "/container_settings/tmpfs_size_mib":
      return { field: "tmpfs_size_mib", problem: "range" };
    case "/container_settings/tmpfs_exec":
      return { field: "tmpfs_exec", problem: "exec" };
    case "/container_settings/docker_labels":
      return { field: "docker_labels", problem: "label_refused" };
  }
  const label = /^\/container_settings\/docker_labels\/(\d+)(?:\/(key|value))?$/.exec(pointer);
  const row = label === null ? undefined : rows[Number(label[1])];
  if (label === null || row === undefined) return undefined;
  return label[2] === "value"
    ? { field: labelValueField(row), problem: "label_value" }
    : { field: labelKeyField(row), problem: "label_refused" };
}

/** ServerContainerSettings: an absent member follows the node; undefined when all of them do. */
export function containerOverrides(values: ContainerValues): ContainerOverrides | undefined {
  const overrides: ContainerOverrides = {
    ...(values.labels.length > 0 ? { docker_labels: values.labels } : {}),
    ...(values.tmpfsSize !== undefined ? { tmpfs_size_mib: values.tmpfsSize } : {}),
    ...(values.tmpfsExec !== undefined ? { tmpfs_exec: values.tmpfsExec } : {}),
  };
  return Object.keys(overrides).length > 0 ? overrides : undefined;
}

/** Whether both give the container the same labels; their order has no meaning. */
function sameLabels(a: readonly DockerLabel[], b: readonly DockerLabel[]): boolean {
  return (
    a.length === b.length &&
    a.every((label) => b.some((other) => other.key === label.key && other.value === label.value))
  );
}

/**
 * The parts of a resource update that change `current` into `next`. An absent
 * swap or PID limit keeps its value, so only a changed one is sent; container
 * settings replace every override, so a change sends all of them.
 */
export function containerUpdate(
  limits: ServerLimits,
  current: ContainerValues,
  next: ContainerValues,
): Pick<Schemas["ServerResourcesUpdate"], "limits" | "container_settings"> | undefined {
  const swap = next.swap !== current.swap;
  const pids = next.pids === current.pids ? undefined : next.pids;
  const settings =
    next.tmpfsSize !== current.tmpfsSize ||
    next.tmpfsExec !== current.tmpfsExec ||
    !sameLabels(next.labels, current.labels);
  if (!swap && pids === undefined && !settings) return undefined;
  return {
    limits:
      swap || pids !== undefined
        ? {
            memory_mib: limits.memory_mib,
            cpu_percent: limits.cpu_percent,
            disk_mib: limits.disk_mib,
            ...(limits.unlimited !== undefined ? { unlimited: limits.unlimited } : {}),
            ...(swap ? { swap_mib: next.swap } : {}),
            ...(pids !== undefined ? { pids } : {}),
          }
        : null,
    ...(settings ? { container_settings: containerOverrides(next) ?? {} } : {}),
  };
}

/** The values of a new server: no swap, everything else follows the node. */
export const NEW_CONTAINER: ContainerValues = {
  swap: 0,
  pids: undefined,
  tmpfsSize: undefined,
  tmpfsExec: undefined,
  labels: [],
};

/** The create request's container parts; only what was set is sent. */
export function containerCreate(values: ContainerValues): {
  limits: Pick<ServerLimits, "swap_mib" | "pids">;
  container_settings?: ContainerOverrides;
} {
  const overrides = containerOverrides(values);
  return {
    limits: {
      ...(values.swap !== 0 ? { swap_mib: values.swap } : {}),
      ...(values.pids !== undefined ? { pids: values.pids } : {}),
    },
    ...(overrides !== undefined ? { container_settings: overrides } : {}),
  };
}

/** Whether a create request carries a container setting an older node cannot apply. */
export function hasContainerParts(body: Schemas["ServerCreateRequest"]): boolean {
  return (
    body.limits.swap_mib !== undefined ||
    body.limits.pids !== undefined ||
    body.container_settings !== undefined
  );
}
