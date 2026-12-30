import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronRightIcon, CircleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SettingsSwitch } from "@/components/layout/settings-layout";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { BackLink } from "@/features/admin/admin-ui";
import {
  adminServerListQueryOptions,
  nodeAllocationsQueryOptions,
} from "@/features/admin-servers/admin-queries";
import {
  type CreateServerDraft,
  CreateServerSummary,
  type SummaryNode,
} from "@/features/admin-servers/admin-server-create-summary";
import { ContainerFields, useContainerErrors } from "@/features/admin-servers/container-fields";
import {
  containerCreate,
  containerFieldForPointer,
  hasContainerParts,
  NEW_CONTAINER,
  nodeDefaults,
  readContainer,
} from "@/features/admin-servers/container-model";
import { crashFieldForPointer, useCrashErrorText } from "@/features/admin-servers/crash-fields";
import { CreateSettingsFields } from "@/features/admin-servers/create-settings";
import {
  type CreateSettings,
  effectiveMode,
  hasLifecycleParts,
  NEW_SETTINGS,
  readCreateSettings,
} from "@/features/admin-servers/create-settings-model";
import { forcedIpRefusal, nodeGap } from "@/features/admin-servers/lifecycle-model";
import {
  OwnerPicker,
  ownerTypedButNotPicked,
  type PickedUser,
} from "@/features/admin-servers/owner-picker";
import { checkVariableValue, type ValueProblem } from "@/features/eggs/egg-model";
import { useRulesSummary } from "@/features/eggs/egg-preview";
import { eggOptionsQueryOptions, eggQueryOptions } from "@/features/eggs/egg-queries";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import { isShellMode } from "@/features/eggs/shell-mode";
import { nodeQueryOptions, useAllNodes } from "@/features/nodes/node-queries";
import {
  ContentionField,
  CpuFields,
  type CpuMode,
  JvmFields,
  LEGACY_MEMORY_MAX_MIB,
  RESOURCE_LIMITS,
  readCpu,
  readJvm,
  readUnlimited,
  resourceFieldForPointer,
  UnlimitedFields,
  useExtraFlagsProblemText,
  useResourceFieldText,
} from "@/features/resources/resource-fields";
import { BACKEND_ADDRESS_ENV } from "@/features/resources/resource-model";
import {
  DeployFields,
  type DeployRejection,
  DeployRejections,
  useReadDeploy,
} from "@/features/servers/deploy-fields";
import { serverKeys, serverQueryOptions, useAllPages } from "@/features/servers/server-queries";
import { formatAddress } from "@/features/servers/server-ui";
import {
  BACKEND_ENABLED_ENV,
  BACKEND_SECRET_ENV,
  FORWARDING_SECRET_ENV,
  generateSecret,
  ONLINE_MODE_ENV,
  ProxyPicker,
  readServerVariable,
  SECRET_ENVS,
} from "@/features/servers/velocity-network";
import { useDetailsErrorText } from "@/features/settings/details-rules";
import { useLineProblemText } from "@/features/startup/own-command";
import { type KnownValue, knownVariable } from "@/features/startup/shell-line";
import {
  type AdminServerListItem,
  ApiError,
  api,
  type EggDefinition,
  type EggVariable,
  isApiError,
  type Schemas,
  unwrap,
} from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatMiB, inputUnits } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { useEditedFormGuard } from "@/lib/unsaved";

type ServerCreateRequest = Schemas["ServerCreateRequest"];

/** SPEC-0001 § Limits with the SPEC-0004 CPU cap (D53); the panel validates the same ranges (422). */
const LIMITS = {
  memory_mib: { ...RESOURCE_LIMITS.memory_mib, initial: 1024 },
  cpu_percent: { ...RESOURCE_LIMITS.cpu_percent, initial: 100 },
  disk_mib: { ...RESOURCE_LIMITS.disk_mib, initial: 2048 },
} as const;
type LimitField = keyof typeof LIMITS;
const NAME_MAX = 64;
/** D45: the port the game binds inside the container. */
const PORT = { min: 1024, max: 65_535 } as const;

/** Fixed fields by the JSON Pointer of each in `ServerCreateRequest`. */
const POINTERS: Record<string, string> = {
  "/name": "name",
  "/owner_id": "owner_id",
  "/node_id": "node_id",
  "/egg": "egg_id",
  "/egg_id": "egg_id",
  "/image_label": "image_label",
  "/startup_label": "startup_label",
  "/container_port": "container_port",
  "/skip_install": "skip_install",
  "/variables": "variables",
  "/limits/memory_mib": "memory_mib",
  "/limits/cpu_percent": "cpu_percent",
  "/limits/disk_mib": "disk_mib",
  "/backup_limit": "backup_limit",
  "/database_limit": "database_limit",
  // SPEC-0014 D21, D65: the deploy fields; /deploy itself (with a node or a backup) maps to the tags.
  "/deploy": "deploy_tags",
  "/deploy/tags": "deploy_tags",
  "/deploy/port_range": "deploy_port_range",
  "/deploy/port_range/start": "deploy_port_range",
  "/deploy/port_range/end": "deploy_port_range",
  // TASK-0597: the optional settings.
  "/allocation_limit": "allocation_limit",
  "/description": "description",
  "/external_id": "external_id",
  "/start_on_completion": "start_on_completion",
  "/force_outgoing_ip": "force_outgoing_ip",
  "/startup_command": "startup_command",
  "/autostart": "autostart",
  "/timezone": "timezone",
  "/network_mode": "network_mode",
  "/network_name": "network_name",
};
const VARIABLE_POINTER = /^\/variables\/(\d+)(?:\/(?:value|env_name))?$/;

/** The form key of a 422 pointer; variables map by their index in the request. */
function fieldForPointer(pointer: string): string | undefined {
  if (pointer === "/allocations" || pointer.startsWith("/allocations/")) return "allocation";
  if (pointer.startsWith("/deploy/port_ranges")) return "deploy_port_range";
  const crash = crashFieldForPointer(pointer);
  if (crash !== undefined) return `crash:${crash}`;
  const variable = VARIABLE_POINTER.exec(pointer);
  if (variable !== null) return `var:${variable[1]}`;
  return POINTERS[pointer] ?? resourceFieldForPointer(pointer);
}

type Errors = Partial<Record<string, string>>;

type BackupServerDescription = Schemas["BackupServerDescription"];
/** SPEC-0006 D18: 0–1 000 backups; absent means 0 (D94). */
const BACKUP_LIMIT_MAX = 1000;
/** SPEC-0007 Behavior § 3: databases 0–100 (0 = turned off). */
const DATABASE_LIMIT_MAX = 100;
/** SPEC-0005 D8, D9: the owner's own allocations, the primary included. */
const ALLOCATION_LIMIT_MAX = 100;

/**
 * `/admin/servers/new`: create a server from an egg (SPEC-0002 § Behavior 5,
 * AC-37), or from a backup (SPEC-0006 D45, `?from_backup=`): the form is
 * pre-filled from the backup's server description and the panel restores the
 * backup instead of running the install script.
 */
export function CreateServerPage({ fromBackupId }: { fromBackupId?: string | undefined } = {}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const fromBackup = fromBackupId !== undefined && canPerform(user, "admin.backups.manage");
  const description = useQuery({
    queryKey: ["backups", "description", fromBackupId ?? ""],
    queryFn: () =>
      unwrap(
        api.GET("/api/application/backups/{backup_id}/description", {
          params: { path: { backup_id: fromBackupId ?? "" } },
        }),
      ),
    enabled: fromBackup,
    retry: false,
  });
  let form: ReactNode = <CreateServerForm />;
  if (fromBackup && fromBackupId !== undefined) {
    if (description.isPending) {
      form = (
        <p role="status" className="text-sm text-muted-foreground">
          {t`Loading the backup's server description…`}
        </p>
      );
    } else if (description.isError) {
      form = (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription className="flex flex-col items-start gap-2">
            <span>{failureText(i18n, description.error, t`The backup could not be loaded.`)}</span>
            <Link to="/admin/backups" className={buttonVariants({ variant: "outline" })}>
              <Trans>Back to the backups</Trans>
            </Link>
          </AlertDescription>
        </Alert>
      );
    } else {
      form = (
        <CreateServerForm
          key={fromBackupId}
          fromBackup={{ id: fromBackupId, description: description.data }}
        />
      );
    }
  }
  return (
    <>
      {fromBackup ? (
        <BackLink to="/admin/backups">
          <Trans>All backups</Trans>
        </BackLink>
      ) : canPerform(user, "admin.servers.read") ? (
        <BackLink to="/admin/servers">
          <Trans>All servers</Trans>
        </BackLink>
      ) : (
        <BackLink to="/servers">
          <Trans>Servers</Trans>
        </BackLink>
      )}
      <PageHeader
        title={fromBackup ? t`Create a server from a backup` : t`Create server`}
        description={
          fromBackup ? (
            <Trans>
              The form is filled in from the backup. After creation the backup is restored into the
              new server instead of running the install script.
            </Trans>
          ) : (
            <Trans>The server is created on the selected node from an egg.</Trans>
          )
        }
      />
      {canPerform(user, "admin.servers.create") ? (
        form
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to create servers.</Trans>
          </AlertDescription>
        </Alert>
      )}
    </>
  );
}

function useVariableProblemText() {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (problem: ValueProblem, variable: EggVariable): string => {
    switch (problem.kind) {
      case "required":
        return t`Enter a value; this variable is required.`;
      case "control":
        return t`Remove line breaks and other control characters.`;
      case "too_large":
        return t`The value may be at most 4096 bytes.`;
      case "too_short":
        return t`Enter at least ${n(problem.min)} characters.`;
      case "too_long":
        return t`Enter at most ${n(problem.max)} characters.`;
      case "integer":
        return t`Enter a whole number without leading zeros.`;
      case "below":
        return t`Enter a number of at least ${n(problem.min)}.`;
      case "above":
        return t`Enter a number of at most ${n(problem.max)}.`;
      case "boolean": {
        const on = variable.rules.true_value ?? "";
        const off = variable.rules.false_value ?? "";
        return t`The value must be ${on} or ${off}.`;
      }
      case "enum":
        return t`Select one of the listed values.`;
    }
  };
}

function CreateServerForm({
  fromBackup,
}: {
  fromBackup?: { id: string; description: BackupServerDescription };
} = {}) {
  const { t, i18n } = useLingui();
  const mib = inputUnits.mib();
  const prefill = fromBackup?.description;
  const id = useId();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const guard = useEditedFormGuard(pending);
  const [eggId, setEggId] = useState<string | undefined>(prefill?.egg_id ?? undefined);
  const [nodeId, setNodeId] = useState<string>("");
  const [allocation, setAllocation] = useState("auto");
  // SPEC-0014 D21, D65: a chosen node or automatic placement by tags (never from a backup).
  const [placement, setPlacement] = useState<"node" | "deploy">("node");
  const deploying = placement === "deploy" && fromBackup === undefined;
  const [rejections, setRejections] = useState<DeployRejection[] | undefined>(undefined);
  const readDeploy = useReadDeploy();
  const [cpu, setCpu] = useState<{ mode: CpuMode; cores: number }>({ mode: "shared", cores: 1 });
  const [unlimitedCpu, setUnlimitedCpu] = useState(false);
  // SPEC-0001: without a chosen owner the panel makes the caller the owner.
  const [owner, setOwner] = useState<PickedUser | undefined>(undefined);
  const canPickOwner = canPerform(user, "admin.users.read");
  // Cancel leads where the back link leads.
  const listPath =
    fromBackup !== undefined
      ? "/admin/backups"
      : canPerform(user, "admin.servers.read")
        ? "/admin/servers"
        : "/servers";
  // The live values the summary shows; the form itself stays uncontrolled.
  const [draft, setDraft] = useState<CreateServerDraft>(() => ({
    memoryMib: prefill?.limits.memory_mib ?? LIMITS.memory_mib.initial,
    diskMib: prefill?.limits.disk_mib ?? LIMITS.disk_mib.initial,
    cpuPercent: prefill?.limits.cpu_percent ?? LIMITS.cpu_percent.initial,
    unlimitedDisk: false,
    unlimitedCpu: false,
    backupLimit: 0,
    databaseLimit: 0,
  }));
  const problemText = useVariableProblemText();
  const resourceText = useResourceFieldText();
  const flagsText = useExtraFlagsProblemText();
  const containerErrors = useContainerErrors();
  const detailsText = useDetailsErrorText();
  const crashText = useCrashErrorText();
  const lineText = useLineProblemText();
  // TASK-0597: the optional settings of the closed group below the limits.
  const [settings, setSettings] = useState<CreateSettings>(NEW_SETTINGS);
  /** The egg's fields as typed, for the preview of a startup line of the server's own. */
  const [typed, setTyped] = useState<Readonly<Record<string, string>>>({});
  // Per the chosen node (SPEC-0010 D27, D53); before a node is chosen, any node.
  const onNode = nodeId !== "" ? { nodeId } : undefined;
  const canUnlimited = canPerform(user, "admin.servers.unlimited", onNode);
  // Free cores (AC-36) come from the node's core map (admin.nodes.manage).
  const node = useQuery({
    ...nodeQueryOptions(nodeId),
    enabled: nodeId !== "" && canPerform(user, "admin.nodes.manage", onNode),
  });
  const canListAllocations = canPerform(user, "admin.nodes.manage", onNode);
  const free = useAllPages(
    useInfiniteQuery({
      ...nodeAllocationsQueryOptions(nodeId, { ip: "", port: "", assigned: "free" }),
      enabled: nodeId !== "" && !deploying && canListAllocations,
    }),
  );
  const freeAllocations = (free.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (item) =>
      item.node_id === nodeId &&
      item.server_id === null &&
      item.held_by_server_id === null &&
      item.kind !== "macvlan",
  );
  // Velocity backends (D12): every server on the selected node from the admin
  // list (SPEC-0005 D22); the bridge address is read when one is picked.
  const nodeServers = useAllPages(
    useInfiniteQuery({
      ...adminServerListQueryOptions("", nodeId),
      enabled: nodeId !== "" && canPerform(user, "admin.servers.read", onNode),
    }),
  );
  const backends = (nodeServers.data?.pages.flatMap((page) => page.data) ?? []).filter(
    (candidate) => candidate.deletion_state === null,
  );
  // The same body is retried with the same key; a changed body gets a new key,
  // so a corrected form never hits idempotency_key_reused.
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);

  const nodes = useAllNodes();
  const canReadEggs = canPerform(user, "admin.eggs.read");
  const eggs = useInfiniteQuery({ ...eggOptionsQueryOptions, enabled: canReadEggs });
  const eggOptions = eggs.data?.pages.flatMap((page) => page.data) ?? [];
  // Until the admin picks one, the first egg is selected.
  const selectedEggId = eggId ?? eggOptions[0]?.id;
  const egg = useQuery({
    ...eggQueryOptions(selectedEggId ?? ""),
    enabled: selectedEggId !== undefined,
  });
  const definition = egg.data?.id === selectedEggId ? egg.data?.definition : undefined;

  const chosenNode = deploying
    ? undefined
    : (node.data ?? nodes.nodes.find((candidate) => candidate.id === nodeId));
  const network = effectiveMode(settings, chosenNode);
  const { ownAddress } = network;
  const forcible = forcedIpRefusal(network.mode, chosenNode) === undefined;
  const takesPort = !deploying && !ownAddress && allocation !== "none";
  // AC-01: a line of the server's own only for an egg in shell mode.
  const canOwnLine =
    definition !== undefined &&
    isShellMode(definition) &&
    canPerform(user, "admin.servers.startup", onNode);

  /** Another node allows other networks: only the modes every node knows stay chosen. */
  function resetNetwork() {
    setSettings((current) =>
      current.mode === "host" || current.mode === "custom"
        ? { ...current, mode: "node", networkName: "" }
        : current,
    );
  }

  function rangeText(min: number, max: number): string {
    const from = new Intl.NumberFormat(i18n.locale).format(min);
    const to = new Intl.NumberFormat(i18n.locale).format(max);
    return t`Enter a whole number from ${from} to ${to}.`;
  }

  function fieldText(field: string): string {
    switch (field) {
      case "name":
        return t`Enter a name with 1 to 64 characters.`;
      case "node_id":
        return t`Select a node.`;
      case "owner_id":
        return t`Choose an existing user as the owner.`;
      case "allocation":
        return t`Choose an available host port or automatic assignment.`;
      case "deploy_tags":
        return t`Enter 1 to 8 valid node tags.`;
      case "deploy_port_range":
        return t`Enter both ports from 1 to 65,535, the first not above the second, or leave both empty.`;
      case "egg_id":
        return t`Select an egg.`;
      case "image_label":
        return t`Select an image of the egg.`;
      case "startup_label":
        return t`Select a startup command of the egg.`;
      case "container_port":
        return rangeText(PORT.min, PORT.max);
      case "backup_limit":
        return rangeText(0, BACKUP_LIMIT_MAX);
      case "database_limit":
        return rangeText(0, DATABASE_LIMIT_MAX);
      case "allocation_limit":
        return t`Enter a whole number from 0 to 100, or leave it empty.`;
      case "description":
        return detailsText("/description") ?? "";
      case "external_id":
        return t`Use 1 to 64 letters, digits, dots, underscores, colons or hyphens. The ID must not be used by another server.`;
      case "force_outgoing_ip":
        return t`Forcing the outgoing IP needs a host port on a concrete address that is not loopback, and a node whose Docker runs as root.`;
      case "startup_command":
        return t`The panel refused this command. Check its placeholders.`;
      case "timezone":
        return t`Choose a time zone from the list.`;
      case "network_mode":
        return t`The node does not allow this network mode.`;
      case "network_name":
        return t`The node does not allow this network.`;
      case "crash:enabled":
        return crashText("enabled");
      case "crash:clean_exit_is_crash":
        return crashText("clean_exit_is_crash");
      case "crash:lock_seconds":
        return crashText("lock_seconds");
      case "crash:excerpt_lines":
        return crashText("excerpt_lines");
      case "start_on_completion":
      case "autostart":
      case "skip_install":
        return t`This choice is not accepted.`;
      case "variables":
        return t`A required variable is empty. Fill in every required variable.`;
      case "memory_mib":
      case "cpu_percent":
      case "disk_mib":
        return rangeText(LIMITS[field].min, LIMITS[field].max);
      case "unlimited_disk":
      case "unlimited_cpu":
      case "cpu_mode":
      case "dedicated_cores":
      case "jvm_mode":
      case "jvm_profile":
      case "jvm_extra_flags":
      case "confirm_contention":
        return resourceText(field);
      default:
        return t`This value is not accepted by the egg's rules.`;
    }
  }

  function readVariable(data: FormData, variable: EggVariable, index: number): string {
    if (variable.rules.type === "boolean") {
      return data.get(`var-${index}`) === "on"
        ? (variable.rules.true_value ?? "")
        : (variable.rules.false_value ?? "");
    }
    return String(data.get(`var-${index}`) ?? "");
  }

  function validate(data: FormData): {
    body?: ServerCreateRequest;
    errors: Errors;
    /** The label rows of the request, to place an error the panel reports. */
    labelRows: readonly string[];
  } {
    const container = readContainer(data, NEW_CONTAINER);
    const labelRows = container.rows;
    const next: Errors = containerErrors(container.problems);
    const name = String(data.get("name") ?? "").trim();
    if (name === "" || [...name].length > NAME_MAX) next.name = fieldText("name");
    if (ownerTypedButNotPicked(data, owner)) {
      next.owner_id = t`Pick a user from the list, or clear the search.`;
    }
    const nodeId = String(data.get("node_id") ?? "");
    let deploy: ServerCreateRequest["deploy"];
    if (deploying) {
      const read = readDeploy(data);
      Object.assign(next, read.errors);
      deploy = read.deploy;
    } else if (nodeId === "") next.node_id = fieldText("node_id");
    if (
      !deploying &&
      !ownAddress &&
      allocation !== "auto" &&
      allocation !== "none" &&
      !freeAllocations.some((item) => item.id === allocation)
    ) {
      next.allocation = fieldText("allocation");
    }
    if (selectedEggId === undefined || definition === undefined) next.egg_id = fieldText("egg_id");

    const limits: Record<LimitField, number> = { memory_mib: 0, cpu_percent: 0, disk_mib: 0 };
    const cpuRequest = readCpu(data);
    const dedicated = cpuRequest.mode === "dedicated";
    const cores = cpuRequest.dedicated_cores ?? 0;
    if (dedicated && (!Number.isInteger(cores) || cores < 1 || cores > 64)) {
      next.dedicated_cores = resourceText("dedicated_cores");
    }
    const unlimited = readUnlimited(data, canUnlimited);
    if (dedicated && unlimited?.cpu === true) next.unlimited_cpu = resourceText("unlimited_cpu");
    for (const field of Object.keys(LIMITS) as LimitField[]) {
      // D14: in dedicated mode CPU (%) is the cores × 100.
      if (field === "cpu_percent" && dedicated) {
        limits.cpu_percent = cores * 100;
        continue;
      }
      const raw = String(data.get(field) ?? "").trim();
      const value = Number(raw);
      if (
        raw === "" ||
        !Number.isInteger(value) ||
        value < LIMITS[field].min ||
        value > LIMITS[field].max
      ) {
        next[field] = fieldText(field);
      }
      limits[field] = value;
    }
    if (selectedEggId === undefined || definition === undefined) {
      return { errors: next, labelRows };
    }

    const backupLimitRaw = String(data.get("backup_limit") ?? "0").trim();
    const backupLimit = Number(backupLimitRaw);
    if (
      backupLimitRaw === "" ||
      !Number.isInteger(backupLimit) ||
      backupLimit < 0 ||
      backupLimit > BACKUP_LIMIT_MAX
    ) {
      next.backup_limit = fieldText("backup_limit");
    }
    const databaseLimitRaw = String(data.get("database_limit") ?? "0").trim();
    const databaseLimit = Number(databaseLimitRaw);
    if (
      databaseLimitRaw === "" ||
      !Number.isInteger(databaseLimit) ||
      databaseLimit < 0 ||
      databaseLimit > DATABASE_LIMIT_MAX
    ) {
      next.database_limit = fieldText("database_limit");
    }
    const allocationLimitRaw = String(data.get("allocation_limit") ?? "").trim();
    const allocationLimit = Number(allocationLimitRaw);
    if (!/^\d*$/.test(allocationLimitRaw) || allocationLimit > ALLOCATION_LIMIT_MAX) {
      next.allocation_limit = fieldText("allocation_limit");
    }
    const more = readCreateSettings(settings, {
      outdated: nodeGap(chosenNode) !== undefined,
      ownLine: canOwnLine,
      definition,
      takesPort,
      forcible,
    });
    for (const problem of more.problems) next[problem] = fieldText(problem);
    for (const field of more.beyondNode) {
      if (next[field] === undefined) {
        next[field] =
          t`This node cannot apply this value yet. Use the default, or select another node.`;
      }
    }
    if (more.lineProblem !== undefined) next.startup_command = lineText(more.lineProblem);
    const portRaw = String(data.get("container_port") ?? "").trim();
    const port = Number(portRaw);
    if (portRaw === "" || !Number.isInteger(port) || port < PORT.min || port > PORT.max) {
      next.container_port = fieldText("container_port");
    }
    const imageLabel = String(data.get("image_label") ?? "");
    const startupLabel = String(data.get("startup_label") ?? "");
    const variables = definition.variables.map((variable, index) => {
      const value = readVariable(data, variable, index);
      const problem = checkVariableValue(variable.rules, value);
      if (problem !== undefined) next[`var:${index}`] = problemText(problem, variable);
      return { env_name: variable.env_name, value };
    });
    const jvmRuntime = definition.runtime === "jvm";
    const jvm = jvmRuntime ? readJvm(data) : undefined;
    if (jvm?.problem !== undefined) next.jvm_extra_flags = flagsText(jvm.problem);
    if (Object.keys(next).length > 0) return { errors: next, labelRows };
    const own = containerCreate(container.values);
    const confirm = data.get("confirm_unlimited_cpu_contention") === "on";
    return {
      body: {
        name,
        ...(owner !== undefined ? { owner_id: owner.id } : {}),
        ...(deploy !== undefined ? { deploy } : { node_id: nodeId }),
        ...(takesPort
          ? {
              allocations:
                allocation === "auto"
                  ? {
                      auto: {
                        ip: null,
                        port_start: null,
                        port_end: null,
                        dedicated_ip: false,
                        count: 1,
                      },
                    }
                  : { primary_id: allocation, additional_ids: [] },
            }
          : {}),
        // D30: the deprecated enum says "the egg in egg_id"; egg_id carries it.
        egg: "egg_id",
        egg_id: selectedEggId,
        // TASK-0592: a container setting left alone follows the node and is not sent.
        ...own,
        limits: {
          ...limits,
          ...own.limits,
          // SPEC-0004: only what differs from the defaults is sent (shared, auto, no flags).
          ...(unlimited !== undefined && (unlimited.disk || unlimited.cpu) ? { unlimited } : {}),
        },
        image_label: imageLabel,
        startup_label: startupLabel,
        container_port: port,
        variables,
        // D45: from a backup the panel restores instead of installing.
        skip_install:
          definition.install === null || fromBackup !== undefined
            ? false
            : data.get("skip_install") === "on",
        // SPEC-0006 D18, D94: absent means 0; only a set limit is sent.
        ...(backupLimit > 0 ? { backup_limit: backupLimit } : {}),
        // SPEC-0007 Behavior § 3: absent means 0 (databases turned off).
        ...(databaseLimit > 0 ? { database_limit: databaseLimit } : {}),
        // TASK-0597: only what was changed is sent, so the panel's or the node's default applies.
        ...(allocationLimitRaw !== "" ? { allocation_limit: allocationLimit } : {}),
        ...more.body,
        ...(fromBackup !== undefined ? { from_backup_id: fromBackup.id } : {}),
        ...(dedicated ? { cpu: cpuRequest } : {}),
        ...(jvm !== undefined ? { jvm: jvm.jvm } : {}),
        ...(confirm ? { confirm_unlimited_cpu_contention: true } : {}),
      },
      errors: next,
      labelRows,
    };
  }

  // Focus moves after React has committed the new errors (not on a timer).
  const [focusRequest, setFocusRequest] = useState(0);
  // When the error belongs to a field that is not rendered (or disabled), its
  // text becomes the form-level message instead of disappearing.
  const errorsRef = useRef<Errors>({});
  errorsRef.current = errors;
  useEffect(() => {
    if (focusRequest === 0) return;
    const target = formRef.current?.querySelector<HTMLElement>(
      '[aria-invalid="true"]:not(:disabled)',
    );
    if (target !== null && target !== undefined) {
      // TASK-0313: a field inside the closed limits disclosure opens it first.
      const disclosure = target.closest("details");
      if (disclosure !== null) disclosure.open = true;
      target.focus();
      return;
    }
    const texts = [...new Set(Object.values(errorsRef.current))].filter(
      (text): text is string => text !== undefined,
    );
    if (texts.length > 0) setFormError(texts.join(" "));
  }, [focusRequest]);
  const focusFirstInvalid = () => setFocusRequest((count) => count + 1);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const { body, errors: clientErrors, labelRows } = validate(new FormData(event.currentTarget));
    setErrors(clientErrors);
    setFormError(undefined);
    if (body === undefined) {
      focusFirstInvalid();
      return;
    }

    const serialized = JSON.stringify(body);
    const key =
      lastAttempt.current?.body === serialized ? lastAttempt.current.key : crypto.randomUUID();
    lastAttempt.current = { key, body: serialized };

    setPending(true);
    setRejections(undefined);
    try {
      const server = await unwrap(
        api.POST("/api/application/servers", {
          body,
          params: { header: { "Idempotency-Key": key } },
        }),
      );
      await queryClient.invalidateQueries({ queryKey: serverKeys.list() });
      await navigate({
        to: "/servers/$serverId",
        params: { serverId: server.id },
        ignoreBlocker: true,
      });
    } catch (error) {
      if (!(error instanceof ApiError)) {
        setFormError(t`The server could not be created. Check your connection and try again.`);
        return;
      }
      if (error.code === "validation_failed" && error.fieldErrors.length > 0) {
        const mapped: Errors = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const container = containerFieldForPointer(fieldError.pointer, labelRows);
          const field = fieldForPointer(fieldError.pointer);
          if (container !== undefined) {
            Object.assign(mapped, containerErrors({ [container.field]: container.problem }));
          } else if (field === undefined) unmapped = true;
          else mapped[field] = fieldText(field);
        }
        setErrors(mapped);
        if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
        focusFirstInvalid();
      } else if (error.code === "no_deployable_node") {
        setRejections([...error.deployRejections]);
        // The reasons appear above the form; focus moves to the tags to change them.
        formRef.current?.querySelector<HTMLElement>('[name="deploy_tags"]')?.focus();
      } else if (error.code === "not_found") {
        setErrors({ node_id: t`The selected node or egg no longer exists.` });
        focusFirstInvalid();
      } else if (error.code === "backup_wrong_node") {
        setErrors({
          node_id: t`The backup is stored for another node. Select the node of the backup.`,
        });
        focusFirstInvalid();
      } else if (
        error.code === "auto_allocation_unavailable" ||
        error.code === "allocation_in_use" ||
        error.code === "allocation_unavailable"
      ) {
        setErrors({
          allocation: t`No usable host port is available. Refresh the ports, choose another node, or add allocations to this node.`,
        });
        if (canListAllocations && nodeId !== "" && !deploying) void free.refetch();
        focusFirstInvalid();
      } else if (error.code === "node_full") {
        setErrors({ node_id: t`This node has no free server slots. Select another node.` });
        focusFirstInvalid();
      } else if (error.code === "cpu_cores_unavailable") {
        setErrors(
          body.cpu?.mode === "dedicated"
            ? { dedicated_cores: problemMessage(i18n, "cpu_cores_unavailable") }
            : { cpu_mode: problemMessage(i18n, "cpu_cores_unavailable") },
        );
        focusFirstInvalid();
      } else if (error.code === "node_capacity_exceeded") {
        setErrors({ memory_mib: problemMessage(i18n, "node_capacity_exceeded") });
        focusFirstInvalid();
      } else if (error.code === "disk_allocation_exceeded") {
        setErrors({ disk_mib: problemMessage(i18n, "disk_allocation_exceeded") });
        focusFirstInvalid();
      } else if (
        error.code === "feature_unavailable" &&
        body.limits.memory_mib > LEGACY_MEMORY_MAX_MIB
      ) {
        const legacyMax = formatMiB(LEGACY_MEMORY_MAX_MIB, i18n.locale);
        setErrors({
          memory_mib: deploying
            ? t`No suitable node takes more than ${legacyMax} of memory: the nodes that fit run an older version. Update a node, or enter less memory.`
            : t`The daemon of this node is too old for more than ${legacyMax} of memory. Update the node, select another one, or enter less memory.`,
        });
        focusFirstInvalid();
      } else if (error.code === "feature_unavailable" && hasLifecycleParts(body)) {
        setFormError(
          t`The daemon of this node is too old for some of the settings under “More settings”. Update the node, select another one, or leave them at the node's default.`,
        );
      } else if (error.code === "network_mode_unavailable") {
        setErrors({ network_mode: fieldText("network_mode") });
        focusFirstInvalid();
      } else if (error.code === "feature_unavailable" && hasContainerParts(body)) {
        // TASK-0592: automatic placement passes over nodes that are too old.
        setFormError(
          deploying
            ? t`No suitable node can apply the container limits: the nodes that fit run an older version. Update a node, or clear the container limits.`
            : t`The daemon of this node is too old for the container limits. Update the node, select another one, or clear the container limits.`,
        );
      } else {
        setFormError(
          error.code === "conflict"
            ? t`The server was not created: something with the same details exists already. Check your entries.`
            : error.code !== undefined
              ? problemMessage(i18n, error.code)
              : t`The server could not be created. Try again.`,
        );
      }
    } finally {
      setPending(false);
    }
  }

  /** The values the summary shows, read from the uncontrolled form. */
  function readDraft(form: HTMLFormElement): CreateServerDraft {
    const data = new FormData(form);
    const number = (name: string, fallback: number) => {
      const raw = data.get(name);
      if (raw === null) return fallback;
      const text = String(raw).trim();
      return text === "" ? Number.NaN : Number(text);
    };
    const unlimited = readUnlimited(data, canUnlimited);
    return {
      memoryMib: number("memory_mib", draft.memoryMib),
      diskMib: number("disk_mib", draft.diskMib),
      cpuPercent:
        cpu.mode === "dedicated" ? cpu.cores * 100 : number("cpu_percent", draft.cpuPercent),
      unlimitedDisk: unlimited?.disk === true,
      unlimitedCpu: unlimited?.cpu === true,
      backupLimit: number("backup_limit", 0),
      databaseLimit: number("database_limit", 0),
    };
  }

  /** Every text of the form by control name; a checkbox that is off is absent. */
  function readTyped(form: HTMLFormElement): Record<string, string> {
    return Object.fromEntries(
      [...new FormData(form)].flatMap(([name, value]) =>
        typeof value === "string" ? [[name, value]] : [],
      ),
    );
  }

  /** What the preview of a startup line knows before the server exists. */
  function knownValue(key: string): KnownValue {
    if (definition === undefined) return undefined;
    if (key.startsWith("var.")) {
      const values = Object.fromEntries(
        definition.variables.map((variable, index) => {
          const value = typed[`var-${index}`];
          if (Object.keys(typed).length === 0) return [variable.env_name, variable.default];
          return variable.rules.type === "boolean"
            ? [
                variable.env_name,
                (value === "on" ? variable.rules.true_value : variable.rules.false_value) ?? "",
              ]
            : [variable.env_name, value ?? ""];
        }),
      );
      return knownVariable(key, definition.variables, values, SECRET_ENVS);
    }
    const value = {
      "server.memory_mib": draft.memoryMib,
      "server.cpu_percent": draft.cpuPercent,
      "server.disk_mib": draft.diskMib,
      "server.container_port": Number(typed.container_port ?? definition.default_port),
      "server.ip": "0.0.0.0",
    }[key];
    return value === undefined || Number.isNaN(value) ? undefined : { value: String(value) };
  }
  const eggLine =
    (
      definition?.startup.find((command) => command.label === typed.startup_label) ??
      definition?.startup[0]
    )?.argv.join(" ") ?? "";

  const summaryNode: SummaryNode = deploying
    ? { kind: "deploy" }
    : nodeId === ""
      ? { kind: "none" }
      : !canPerform(user, "admin.nodes.manage", onNode)
        ? { kind: "forbidden" }
        : node.data !== undefined
          ? { kind: "ready", node: node.data }
          : node.isError
            ? { kind: "error" }
            : { kind: "loading" };

  const nodeOptions = nodes.nodes;
  const tagged = nodeOptions.some((option) => (option.tags?.length ?? 0) > 0);

  /** Control props; `hasHint` links the FormField hint, an error links its text. */
  function fieldProps(field: string, hasHint = false) {
    const ids = [
      ...(hasHint ? [`${id}-${field}-hint`] : []),
      ...(errors[field] !== undefined ? [`${id}-${field}-error`] : []),
    ];
    return {
      id: `${id}-${field}`,
      name: field,
      "aria-invalid": errors[field] !== undefined,
      "aria-describedby": ids.length > 0 ? ids.join(" ") : undefined,
    };
  }

  const nodeHint: ReactNode = !nodes.allowed ? (
    <Trans>Choosing nodes needs the permission to see nodes.</Trans>
  ) : nodes.loading ? (
    <Trans>Loading nodes…</Trans>
  ) : nodes.failed ? undefined : nodeOptions.length === 0 ? (
    <Trans>
      There are no nodes yet.{" "}
      <Link to="/admin/nodes" className="underline underline-offset-4">
        Add a node
      </Link>{" "}
      first.
    </Trans>
  ) : undefined;

  let eggHint: ReactNode;
  if (!canReadEggs) eggHint = <Trans>You need permission to see eggs to create a server.</Trans>;
  else if (eggs.isPending) eggHint = <Trans>Loading eggs…</Trans>;
  else if (eggs.isError) {
    eggHint = isApiError(eggs.error, "feature_unavailable")
      ? problemMessage(i18n, "feature_unavailable")
      : undefined;
  } else if (eggOptions.length === 0) {
    eggHint = (
      <Trans>
        There are no eggs yet.{" "}
        <Link to="/admin/eggs/import" className="underline underline-offset-4">
          Import an egg
        </Link>{" "}
        first.
      </Trans>
    );
  }

  return (
    <form
      ref={formRef}
      noValidate
      aria-labelledby={`${id}-title`}
      onSubmit={(event) => void handleSubmit(event)}
      onChange={(event) => {
        setDraft(readDraft(event.currentTarget));
        if (canOwnLine) setTyped(readTyped(event.currentTarget));
        guard.onChange();
      }}
      className="flex min-w-0 flex-col gap-5 max-xl:[&_:is(a,button,input,select,summary,textarea)]:scroll-mb-36 xl:grid xl:grid-cols-[minmax(0,1fr)_minmax(18rem,22rem)]"
    >
      <h2 id={`${id}-title`} className="sr-only">
        {fromBackup !== undefined ? t`Create a server from a backup` : t`Create server`}
      </h2>
      <div className="flex min-w-0 flex-col gap-5">
        <FormSection id={`${id}-basics`} title={t`Basics`}>
          {/* TASK-0313 (density rule 3): name and owner side by side from 1280 px. */}
          <div className="grid min-w-0 gap-5 xl:grid-cols-2 xl:items-start">
            <FormField id={`${id}-name`} label={t`Name`} error={errors.name}>
              <Input
                {...fieldProps("name")}
                type="text"
                defaultValue={prefill?.name}
                maxLength={NAME_MAX}
                autoComplete="off"
                className="h-10"
              />
            </FormField>
            {canPickOwner && (
              <OwnerPicker
                inputId={`${id}-owner_id`}
                legend={t`Owner`}
                status={
                  owner !== undefined ? (
                    <Trans>The server belongs to {owner.label}.</Trans>
                  ) : (
                    <Trans>Without a choice, the server belongs to you.</Trans>
                  )
                }
                currentOwnerId={undefined}
                chosen={owner}
                onChoose={(next) => {
                  setOwner(next);
                  setErrors((current) => ({ ...current, owner_id: undefined }));
                }}
                error={errors.owner_id}
                errorId={`${id}-owner_id-error`}
              />
            )}
          </div>
        </FormSection>

        <FormSection id={`${id}-placement`} title={t`Placement`}>
          {rejections !== undefined && (
            <DeployRejections
              rejections={rejections}
              nodeName={(candidate) =>
                nodeOptions.find((option) => option.id === candidate)?.name ?? candidate
              }
            />
          )}
          {/* D21: automatic placement needs tagged nodes; without any, only the node choice. */}
          {fromBackup === undefined && tagged && (
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-2 text-sm leading-none font-medium">{t`Placement`}</legend>
              <label className="flex min-h-10 items-start gap-2 text-sm">
                <input
                  type="radio"
                  name="placement"
                  value="node"
                  className="mt-0.5 size-4 accent-primary"
                  checked={placement === "node"}
                  onChange={() => {
                    setPlacement("node");
                    setRejections(undefined);
                  }}
                />
                <span>
                  <Trans>On a node I choose</Trans>
                </span>
              </label>
              <label className="flex min-h-10 items-start gap-2 text-sm">
                <input
                  type="radio"
                  name="placement"
                  value="deploy"
                  className="mt-0.5 size-4 accent-primary"
                  checked={placement === "deploy"}
                  onChange={() => {
                    setPlacement("deploy");
                    setNodeId("");
                    resetNetwork();
                  }}
                />
                <span>
                  <Trans>Automatically on a node with matching tags</Trans>
                </span>
              </label>
            </fieldset>
          )}
          {deploying && <DeployFields formId={id} errors={errors} />}

          {/* TASK-0313: node and host port side by side from 1280 px. */}
          <div className="grid min-w-0 gap-5 empty:hidden xl:grid-cols-2 xl:items-start">
            {!deploying && (
              <FormField
                id={`${id}-node_id`}
                label={t`Node`}
                error={errors.node_id}
                hint={nodeHint}
              >
                <select
                  {...fieldProps("node_id", nodeHint !== undefined)}
                  className={selectClass}
                  disabled={nodes.loading || nodeOptions.length === 0}
                  value={nodeId}
                  onChange={(event) => {
                    setNodeId(event.currentTarget.value);
                    setAllocation("auto");
                    resetNetwork();
                    setErrors((current) => ({ ...current, allocation: undefined }));
                  }}
                >
                  <option value="" disabled>
                    {t`Select a node`}
                  </option>
                  {nodeOptions.map((node) => (
                    <option key={node.id} value={node.id}>
                      {node.status === "online" ? node.name : t`${node.name} (offline)`}
                    </option>
                  ))}
                </select>
                {nodes.failed && (
                  <LoadError
                    compact
                    title={t`Nodes could not be loaded.`}
                    error={nodes.error}
                    fallback={t`Nodes could not be loaded.`}
                    onRetry={nodes.retry}
                  />
                )}
              </FormField>
            )}

            {!deploying && (
              <FormField
                id={`${id}-allocation`}
                label={t`Host port`}
                error={errors.allocation}
                hint={
                  ownAddress ? (
                    <Trans>
                      With the chosen network mode the server gets an address of its own and needs
                      no host port.
                    </Trans>
                  ) : (
                    <>
                      <Trans>
                        Automatic assignment reserves the next free port when the server is created.
                        No host port is intended for internal servers behind a proxy.
                      </Trans>
                      {nodeId !== "" && canListAllocations && (
                        <span className="block" role="status">
                          {free.isPending ? (
                            <Trans>Loading free host ports…</Trans>
                          ) : free.isError ? (
                            <Trans>Host ports could not be loaded. Try refreshing the ports.</Trans>
                          ) : freeAllocations.length === 0 ? (
                            <Trans>
                              No free host ports are available on this node. Add allocations or
                              select another node.
                            </Trans>
                          ) : undefined}
                        </span>
                      )}
                      {nodeId !== "" && !canListAllocations && (
                        <span className="block">
                          <Trans>
                            Choosing a specific port requires permission to manage this node.
                            Automatic assignment is available.
                          </Trans>
                        </span>
                      )}
                    </>
                  )
                }
              >
                <select
                  {...fieldProps("allocation", true)}
                  value={ownAddress ? "none" : allocation}
                  onChange={(event) => setAllocation(event.currentTarget.value)}
                  className={selectClass}
                  disabled={nodeId === "" || ownAddress}
                >
                  <option value="auto">{t`Automatic (next free port)`}</option>
                  <option value="none">{t`No host port (internal server)`}</option>
                  {freeAllocations.map((item) => {
                    const address = formatAddress(item.ip, item.port);
                    const backedUp = prefill?.allocations.includes(address) === true;
                    return (
                      <option key={item.id} value={item.id}>
                        {backedUp ? t`${address} (from backup)` : address}
                      </option>
                    );
                  })}
                </select>
                {nodeId !== "" && canListAllocations && (
                  <div className="flex flex-wrap items-center gap-3">
                    <Button
                      type="button"
                      variant="outline"
                      aria-busy={free.isFetching}
                      aria-disabled={free.isFetching}
                      onClick={() => {
                        if (!free.isFetching) void free.refetch();
                      }}
                    >
                      <Trans>Refresh ports</Trans>
                    </Button>
                    <Link
                      to="/admin/nodes/$nodeId/allocations"
                      params={{ nodeId }}
                      className="rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4"
                    >
                      <Trans>Manage node allocations</Trans>
                    </Link>
                  </div>
                )}
              </FormField>
            )}
          </div>

          {prefill !== undefined && prefill.allocations.length > 0 && (
            <div className="flex flex-col gap-1 text-sm" data-fact="backup-allocations">
              <p className="font-medium">
                <Trans>Addresses of the backed-up server</Trans>
              </p>
              <ul className="flex flex-wrap gap-2 font-mono text-xs" translate="no">
                {prefill.allocations.map((address) => (
                  <li key={address} className="rounded bg-muted px-1.5 py-0.5 break-all">
                    {address}
                  </li>
                ))}
              </ul>
              <p className="text-muted-foreground">
                <Trans>Matching free addresses are marked in the host port selector above.</Trans>
              </p>
            </div>
          )}
        </FormSection>

        <FormSection id={`${id}-game`} title={t`Game`}>
          <FormField id={`${id}-egg_id`} label={t`Egg`} error={errors.egg_id} hint={eggHint}>
            <select
              {...fieldProps("egg_id", eggHint !== undefined)}
              className={selectClass}
              disabled={eggOptions.length === 0}
              value={selectedEggId ?? ""}
              onChange={(event) => {
                setEggId(event.currentTarget.value);
                // The fields and a line of the server's own belong to the previous egg.
                setTyped({});
                setSettings((current) => ({ ...current, own: null }));
                // Egg-specific errors belong to the previous egg.
                setErrors((current) =>
                  Object.fromEntries(
                    Object.entries(current).filter(([field]) =>
                      [
                        "name",
                        "node_id",
                        "memory_mib",
                        "cpu_percent",
                        "disk_mib",
                        "cpu_mode",
                        "dedicated_cores",
                        "unlimited_disk",
                        "unlimited_cpu",
                        "confirm_contention",
                      ].includes(field),
                    ),
                  ),
                );
              }}
            >
              {eggOptions.length === 0 && (
                <option value="">
                  {!canReadEggs || eggs.isSuccess
                    ? t`No eggs`
                    : eggs.isError
                      ? t`Not available`
                      : t`Loading eggs…`}
                </option>
              )}
              {eggOptions.map((option) => (
                <option key={option.id} value={option.id}>
                  {option.name}
                </option>
              ))}
            </select>
            {eggs.isError && !isApiError(eggs.error, "feature_unavailable") && (
              <LoadError
                compact
                title={t`Eggs could not be loaded.`}
                error={eggs.error}
                fallback={t`Eggs could not be loaded.`}
                onRetry={() => eggs.refetch()}
              />
            )}
          </FormField>
          {eggs.hasNextPage && (
            <div>
              <LoadMoreButton pending={eggs.isFetchingNextPage} onLoad={eggs.fetchNextPage}>
                <Trans>Load more eggs</Trans>
              </LoadMoreButton>
            </div>
          )}

          {selectedEggId !== undefined && definition === undefined && (
            <p role={egg.isError ? "alert" : "status"} className="text-sm text-muted-foreground">
              {egg.isError ? (
                <Trans>The egg could not be loaded. Select it again or try later.</Trans>
              ) : (
                <Trans>Loading the egg…</Trans>
              )}
            </p>
          )}
          {definition !== undefined && (
            <EggFields
              key={selectedEggId}
              formId={id}
              definition={definition}
              prefill={
                prefill !== undefined && prefill.egg_id === selectedEggId ? prefill : undefined
              }
              fromBackup={fromBackup !== undefined}
              errors={errors}
              fieldProps={fieldProps}
              backends={nodeId === "" ? undefined : backends}
            />
          )}
        </FormSection>

        <FormSection id={`${id}-resources`} title={t`Resources`}>
          <CpuFields
            formId={id}
            node={node.data}
            nodeLoading={node.isFetching}
            nodeAccess={canPerform(user, "admin.nodes.manage", onNode)}
            errors={errors}
            onChange={(mode, cores) => setCpu({ mode, cores })}
          />
          <div className="grid gap-4 sm:grid-cols-3">
            {(Object.keys(LIMITS) as LimitField[]).map((field) =>
              field === "cpu_percent" && cpu.mode === "dedicated" ? (
                <FormField
                  key="cpu-dedicated"
                  id={`${id}-cpu_percent`}
                  label={t`CPU (%)`}
                  error={errors.cpu_percent}
                  hint={<Trans>Set by the dedicated cores.</Trans>}
                >
                  <Input
                    id={`${id}-cpu_percent`}
                    type="number"
                    readOnly
                    autoComplete="off"
                    value={Number.isFinite(cpu.cores) ? cpu.cores * 100 : ""}
                    className="h-10 tabular-nums"
                    aria-invalid={errors.cpu_percent !== undefined}
                    aria-describedby={
                      errors.cpu_percent !== undefined
                        ? `${id}-cpu_percent-hint ${id}-cpu_percent-error`
                        : `${id}-cpu_percent-hint`
                    }
                  />
                </FormField>
              ) : (
                <FormField
                  key={field}
                  id={`${id}-${field}`}
                  label={
                    field === "memory_mib"
                      ? t`RAM (container, ${mib})`
                      : field === "cpu_percent"
                        ? t`CPU (%)`
                        : t`Disk (${mib})`
                  }
                  error={errors[field]}
                >
                  <Input
                    {...fieldProps(field)}
                    type="number"
                    inputMode="numeric"
                    min={LIMITS[field].min}
                    max={LIMITS[field].max}
                    step={1}
                    defaultValue={prefill?.limits[field] ?? LIMITS[field].initial}
                    autoComplete="off"
                    className="h-10 tabular-nums"
                  />
                </FormField>
              ),
            )}
          </div>
          <p className="text-sm text-muted-foreground">
            <Trans>
              RAM is the container's memory limit; the Java heap is computed after creation from it
              and shown on the server page. CPU 100 % is one core. The disk limit is the size of the
              server's storage.
            </Trans>
          </p>
          {/* The confirmation follows a visible choice (dedicated cores, or
              unlimited CPU in the limits below), so it stays in view. */}
          {(unlimitedCpu || cpu.mode === "dedicated") && (
            <ContentionField formId={id} errors={errors} />
          )}
        </FormSection>

        {/* TASK-0313 (density rule 5): the limits most servers keep at 0 sit
            behind one closed disclosure, like the server diagnostics; the
            summary rail shows their values. */}
        <OptionalSection
          id={`${id}-limits`}
          name="limits"
          title={t`Limits`}
          summary={
            definition?.runtime === "jvm"
              ? canUnlimited
                ? t`Unlimited resources, Java settings, backups, databases and container limits`
                : t`Java settings, backups, databases and container limits`
              : canUnlimited
                ? t`Unlimited resources, backups, databases and container limits`
                : t`Backups, databases and container limits`
          }
        >
          {/* TASK-0314 (rule 5): every advanced resource setting sits in this
              one disclosure, not half of them in the resources panel. */}
          {canUnlimited && (
            <UnlimitedFields formId={id} errors={errors} onCpuChange={setUnlimitedCpu} />
          )}
          {definition?.runtime === "jvm" && (
            <JvmFields
              key={`jvm-${selectedEggId}`}
              formId={id}
              errors={errors}
              heapHint={
                <Trans>
                  This egg runs Java. The heap and the profile are computed after creation; the
                  server page shows them.
                </Trans>
              }
            />
          )}
          <div className="grid min-w-0 gap-5 sm:grid-cols-2 sm:items-start">
            <FormField
              id={`${id}-backup_limit`}
              label={t`Backup limit`}
              error={errors.backup_limit}
              hint={<Trans>0 to 1,000 backups the server may keep. 0 turns backups off.</Trans>}
            >
              <Input
                {...fieldProps("backup_limit", true)}
                type="number"
                inputMode="numeric"
                min={0}
                max={BACKUP_LIMIT_MAX}
                step={1}
                defaultValue={0}
                autoComplete="off"
                className="h-10 max-w-xs tabular-nums"
              />
            </FormField>
            <FormField
              id={`${id}-database_limit`}
              label={t`Database limit`}
              error={errors.database_limit}
              hint={<Trans>0 to 100 databases the server may have. 0 turns databases off.</Trans>}
            >
              <Input
                {...fieldProps("database_limit", true)}
                type="number"
                inputMode="numeric"
                min={0}
                max={DATABASE_LIMIT_MAX}
                step={1}
                defaultValue={0}
                autoComplete="off"
                className="h-10 max-w-xs tabular-nums"
              />
            </FormField>
            <FormField
              id={`${id}-allocation_limit`}
              label={t`Allocation limit for the owner`}
              error={errors.allocation_limit}
              hint={
                <Trans>
                  How many allocations the owner and subusers may have in total, the primary
                  included (0 to 100). Empty: they cannot add any themselves.
                </Trans>
              }
            >
              <Input
                {...fieldProps("allocation_limit", true)}
                inputMode="numeric"
                autoComplete="off"
                className="h-10 max-w-xs tabular-nums"
              />
            </FormField>
          </div>
          <ContainerFields
            formId={id}
            errors={errors}
            current={NEW_CONTAINER}
            defaults={deploying ? undefined : nodeDefaults(node.data?.settings)}
          />
        </OptionalSection>

        <OptionalSection
          id={`${id}-more`}
          name="more"
          title={t`More settings`}
          summary={t`Description, external ID, first start, crash handling, time zone and network mode`}
        >
          <CreateSettingsFields
            formId={id}
            settings={settings}
            onChange={(change) => {
              setSettings((current) => ({ ...current, ...change }));
              // The reset buttons and the time zone list fire no change event of the form.
              guard.onChange();
            }}
            errors={errors}
            node={chosenNode}
            mayAllocate={canPerform(user, "admin.servers.allocations", onNode)}
            takesPort={takesPort}
            command={canOwnLine ? { eggLine, known: knownValue } : undefined}
          />
        </OptionalSection>
      </div>

      <CreateServerSummary
        node={summaryNode}
        ports={{
          free:
            canListAllocations && nodeId !== "" && !deploying
              ? free.data === undefined
                ? undefined
                : freeAllocations.length
              : undefined,
          takesOne: allocation !== "none" && !ownAddress,
        }}
        draft={draft}
        egg={definition}
        eggLoading={selectedEggId !== undefined && definition === undefined && !egg.isError}
        actions={
          <>
            {/* Beside the button: the form is far longer than the screen. */}
            {formError !== undefined && (
              <p role="alert" className="w-full flex-none! text-sm break-words text-destructive">
                {formError}
              </p>
            )}
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Creating…</Trans> : <Trans>Create server</Trans>}
            </Button>
            <Link to={listPath} className={buttonVariants({ variant: "outline" })}>
              <Trans>Cancel</Trans>
            </Link>
          </>
        }
      />
    </form>
  );
}

/** One group of the create form: a panel with its heading (audit P-10). */
function FormSection({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  return (
    <section
      aria-labelledby={id}
      className="flex min-w-0 flex-col gap-5 rounded-xl border bg-card p-4 sm:px-[1.4375rem] sm:py-5"
    >
      <h3 id={id} className="text-section break-words">
        {title}
      </h3>
      {children}
    </section>
  );
}

/**
 * A closed group of optional settings: a native <details> styled like the
 * server diagnostics disclosure (find-in-page opens it; a field error opens
 * it before the field takes focus).
 */
function OptionalSection({
  id,
  name,
  title,
  summary,
  children,
}: {
  id: string;
  name: "limits" | "more";
  title: string;
  summary: string;
  children: ReactNode;
}) {
  return (
    <details
      className="group min-w-0 rounded-xl border bg-card"
      {...(name === "limits" ? { "data-optional": "" } : { "data-more-settings": "" })}
    >
      <summary className="flex min-h-11 cursor-pointer list-none flex-wrap items-baseline gap-x-3 gap-y-1 rounded-xl px-4 py-3 hover:bg-subtle focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring sm:px-[1.4375rem] [&::-webkit-details-marker]:hidden">
        <span id={id} className="flex items-center gap-1.5 text-section break-words">
          <ChevronRightIcon
            aria-hidden="true"
            className="size-4 shrink-0 transition-transform group-open:rotate-90 motion-reduce:transition-none"
          />
          {title}
        </span>
        <span className="text-sm text-muted-foreground">{summary}</span>
      </summary>
      <section
        aria-labelledby={id}
        className="flex min-w-0 flex-col gap-5 border-t p-4 sm:px-[1.4375rem] sm:py-5"
      >
        {children}
      </section>
    </details>
  );
}

type FieldPropsFn = (
  field: string,
  hasHint?: boolean,
) => {
  id: string;
  name: string;
  "aria-invalid": boolean;
  "aria-describedby": string | undefined;
};

/** The backup's value as the variable's default; hidden values were never in it (D21). */
function withPrefilledValue(
  variable: EggVariable,
  prefill: BackupServerDescription | undefined,
): EggVariable {
  const saved = prefill?.variables.find((entry) => entry.env_name === variable.env_name);
  return saved === undefined ? variable : { ...variable, default: saved.value };
}

/** The fields that depend on the selected egg; remounted (reset to defaults) per egg. */
function EggFields({
  formId,
  definition,
  prefill,
  fromBackup = false,
  errors,
  fieldProps,
  backends,
}: {
  formId: string;
  definition: EggDefinition;
  /** SPEC-0006 D45: the backup's description when it names this egg. */
  prefill?: BackupServerDescription | undefined;
  fromBackup?: boolean;
  errors: Errors;
  fieldProps: FieldPropsFn;
  /** Servers on the selected node for BACKEND_ADDRESS; undefined before a node is chosen. */
  backends: AdminServerListItem[] | undefined;
}) {
  const { t } = useLingui();
  const variablesId = `${formId}-variables`;
  // Values the Velocity pickers set (audit J-08); `rev` remounts the input.
  const [overrides, setOverrides] = useState<Record<string, Override>>({});
  // A new proxy gets its own forwarding secret; a backup never holds one (D21).
  const [forwardingSecret] = useState(generateSecret);
  const hasForwardingSecret = definition.variables.some(
    (variable) => variable.env_name === FORWARDING_SECRET_ENV,
  );

  function setValues(values: Record<string, string>) {
    setOverrides((previous) => {
      const next = { ...previous };
      for (const [env, value] of Object.entries(values)) {
        next[env] = { value, rev: (previous[env]?.rev ?? 0) + 1 };
      }
      return next;
    });
  }

  /** The literal of a boolean variable of this egg, if it declares one. */
  function literal(env: string, on: boolean): Record<string, string> {
    const rules = definition.variables.find((variable) => variable.env_name === env)?.rules;
    const value = rules?.type === "boolean" ? (on ? rules.true_value : rules.false_value) : null;
    return value === null || value === undefined ? {} : { [env]: value };
  }

  function initial(variable: EggVariable): EggVariable {
    const prefilled = withPrefilledValue(variable, prefill);
    return prefilled.env_name === FORWARDING_SECRET_ENV && prefilled.default === ""
      ? { ...prefilled, default: forwardingSecret }
      : prefilled;
  }

  return (
    <>
      {/* TASK-0313: image, startup command and container port in one row from 1280 px. */}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3 xl:items-start">
        <FormField id={`${formId}-image_label`} label={t`Image`} error={errors.image_label}>
          <select
            {...fieldProps("image_label")}
            className={selectClass}
            defaultValue={
              definition.images.find((image) => image.label === prefill?.image_label)?.label ??
              definition.images[0]?.label
            }
          >
            {definition.images.map((image) => (
              <option key={image.label} value={image.label}>
                {image.label}
              </option>
            ))}
          </select>
        </FormField>
        <FormField
          id={`${formId}-startup_label`}
          label={t`Startup command`}
          error={errors.startup_label}
        >
          <select
            {...fieldProps("startup_label")}
            className={selectClass}
            defaultValue={
              definition.startup.find((command) => command.label === prefill?.startup_label)
                ?.label ?? definition.startup[0]?.label
            }
          >
            {definition.startup.map((command) => (
              <option key={command.label} value={command.label}>
                {command.label}
              </option>
            ))}
          </select>
        </FormField>
        <FormField
          id={`${formId}-container_port`}
          label={t`Container port`}
          error={errors.container_port}
          hint={
            <Trans>
              The port the game listens on inside the container, 1024 to 65535. The egg's default is{" "}
              {definition.default_port}.
            </Trans>
          }
        >
          <Input
            {...fieldProps("container_port", true)}
            type="number"
            inputMode="numeric"
            min={PORT.min}
            max={PORT.max}
            step={1}
            defaultValue={prefill?.container_port ?? definition.default_port}
            className="h-10"
          />
        </FormField>
      </div>
      {fromBackup ? (
        <p className="text-sm text-muted-foreground" data-notice="restore-instead-of-install">
          <Trans>The install script does not run: the files come from the backup.</Trans>
        </p>
      ) : definition.install !== null ? (
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <input
              {...fieldProps("skip_install")}
              type="checkbox"
              className={checkboxClass}
              aria-describedby={
                errors.skip_install !== undefined
                  ? `${formId}-skip_install-hint ${formId}-skip_install-error`
                  : `${formId}-skip_install-hint`
              }
            />
            <Label htmlFor={`${formId}-skip_install`}>
              <Trans>Skip the install script</Trans>
            </Label>
          </div>
          <p id={`${formId}-skip_install-hint`} className="ps-6 text-sm text-muted-foreground">
            <Trans>The server starts without the files the script would download.</Trans>
          </p>
          {errors.skip_install !== undefined && (
            <p id={`${formId}-skip_install-error`} className="text-sm text-destructive">
              {errors.skip_install}
            </p>
          )}
        </div>
      ) : (
        <p className="text-sm text-muted-foreground">
          <Trans>This egg has no install script.</Trans>
        </p>
      )}

      {definition.variables.length > 0 && (
        <fieldset
          className="flex flex-col gap-4"
          aria-describedby={errors.variables !== undefined ? `${variablesId}-error` : undefined}
        >
          <legend className="mb-3 text-sm font-semibold">
            <Trans>Variables</Trans>
          </legend>
          {errors.variables !== undefined && (
            <p id={`${variablesId}-error`} className="-mt-2 text-sm text-destructive">
              {errors.variables}
            </p>
          )}
          <div className="grid min-w-0 gap-5 md:grid-cols-2 md:items-start">
            {definition.variables.map((variable, index) => (
              <VariableField
                key={variable.env_name}
                formId={formId}
                index={index}
                variable={initial(variable)}
                override={overrides[variable.env_name]}
                error={errors[`var:${index}`]}
                generate={SECRET_ENVS.includes(variable.env_name)}
                extra={
                  variable.rules.type !== "string" ? undefined : variable.env_name ===
                    BACKEND_ADDRESS_ENV ? (
                    <BackendPicker
                      formId={`${formId}-var-${index}`}
                      backends={backends}
                      copySecret={hasForwardingSecret}
                      onPick={(address) => setValues({ [BACKEND_ADDRESS_ENV]: address })}
                      onSecret={(secret) => setValues({ [FORWARDING_SECRET_ENV]: secret })}
                    />
                  ) : variable.env_name === BACKEND_SECRET_ENV ? (
                    <ProxyPicker
                      formId={`${formId}-var-${index}`}
                      servers={backends}
                      onPick={(secret) =>
                        setValues({
                          [BACKEND_SECRET_ENV]: secret,
                          ...literal(BACKEND_ENABLED_ENV, true),
                          ...literal(ONLINE_MODE_ENV, false),
                        })
                      }
                    />
                  ) : undefined
                }
              />
            ))}
          </div>
        </fieldset>
      )}
    </>
  );
}

/** A value a picker set; a new `rev` replaces what the field shows. */
type Override = { value: string; rev: number };

/** One field per variable by its rule type (§ Variable semantics, AC-37). */
function VariableField({
  formId,
  index,
  variable,
  override,
  error,
  generate = false,
  extra,
}: {
  formId: string;
  index: number;
  variable: EggVariable;
  override?: Override | undefined;
  error: string | undefined;
  /** A "Generate a secret" button next to a string field. */
  generate?: boolean;
  /** A picker below the control that fills this or other fields. */
  extra?: ReactNode;
}) {
  const { t } = useLingui();
  const rulesSummary = useRulesSummary({ hint: true });
  const id = `${formId}-var-${index}`;
  const name = `var-${index}`;
  const hintId = `${id}-hint`;
  const errorId = `${id}-error`;
  const describedBy = error !== undefined ? `${hintId} ${errorId}` : hintId;
  const rules = variable.rules;
  const adminOnly = variable.user_access !== "write";
  const [switchOn, setSwitchOn] = useState(variable.default === rules.true_value);
  const [seenRev, setSeenRev] = useState(0);
  if (override !== undefined && override.rev !== seenRev) {
    setSeenRev(override.rev);
    if (rules.type === "boolean") setSwitchOn(override.value === rules.true_value);
  }
  const value = override?.value ?? variable.default;
  const inputRef = useRef<HTMLInputElement>(null);

  let control: ReactNode;
  switch (rules.type) {
    case "boolean":
      control = (
        <div className="flex items-center gap-2">
          <SettingsSwitch
            id={id}
            name={name}
            checked={switchOn}
            onChange={(event) => setSwitchOn(event.currentTarget.checked)}
            aria-invalid={error !== undefined}
            aria-describedby={describedBy}
          />
          <Label htmlFor={id} className="leading-snug break-words">
            {variable.name}
          </Label>
        </div>
      );
      break;
    case "enum":
      control = (
        <select
          id={id}
          name={name}
          defaultValue={variable.default}
          className={selectClass}
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
        >
          {!rules.values.includes(variable.default) && <option value="">{t`(empty)`}</option>}
          {rules.values.map((value) => (
            <option key={value} value={value}>
              {value === "" ? t`(empty)` : value}
            </option>
          ))}
        </select>
      );
      break;
    case "integer":
      control = (
        <Input
          key={override?.rev ?? 0}
          id={id}
          name={name}
          type="text"
          inputMode="numeric"
          defaultValue={value}
          autoComplete="off"
          className="h-10 font-mono"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
        />
      );
      break;
    case "string":
      control = (
        <Input
          key={override?.rev ?? 0}
          ref={inputRef}
          id={id}
          name={name}
          type="text"
          defaultValue={value}
          autoComplete="off"
          spellCheck={false}
          className="h-10 font-mono"
          aria-invalid={error !== undefined}
          aria-describedby={describedBy}
          {...(rules.max_length !== null ? { maxLength: rules.max_length } : {})}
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
      {generate && rules.type === "string" ? (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <div className="min-w-0 flex-1 basis-64">{control}</div>
          <Button
            type="button"
            variant="outline"
            aria-controls={id}
            onClick={() => {
              if (inputRef.current !== null) inputRef.current.value = generateSecret();
            }}
          >
            <Trans>Generate a secret</Trans>
          </Button>
        </div>
      ) : (
        control
      )}
      {extra}
      <div id={hintId} className="flex flex-col gap-0.5 text-sm text-muted-foreground">
        <span className="break-words">
          <code className="font-mono text-xs break-all">{variable.env_name}</code> ·{" "}
          {rulesSummary(rules)}
        </span>
        {variable.description !== "" && <span className="break-words">{variable.description}</span>}
        {adminOnly && (
          <span className="font-medium text-foreground">
            {variable.user_access === "hidden"
              ? t`Admin only: hidden from the server owner.`
              : t`Admin only: the server owner can see but not change it.`}
          </span>
        )}
      </div>
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

/**
 * Velocity backend picker (SPEC-0004 D12, AC-36): fills BACKEND_ADDRESS with
 * the bridge address of a server on the same node. Every server of the node is
 * listed (admin list, SPEC-0005 D22); its bridge address comes from the server
 * itself when picked. The field stays editable. With `copySecret` (the egg
 * declares VELOCITY_FORWARDING_SECRET, audit J-08) a backend that already sits
 * behind Velocity also gives its VELOCITY_SECRET to the proxy.
 */
function BackendPicker({
  formId,
  backends,
  copySecret = false,
  onPick,
  onSecret,
}: {
  formId: string;
  backends: AdminServerListItem[] | undefined;
  copySecret?: boolean;
  onPick: (address: string) => void;
  onSecret?: (secret: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const pickerId = `${formId}-backend`;
  const statusId = `${pickerId}-status`;
  const options = backends ?? [];
  const [pickError, setPickError] = useState<string | undefined>(undefined);
  const [copiedFrom, setCopiedFrom] = useState<string | undefined>(undefined);
  const hint =
    backends === undefined
      ? t`Select a node first to pick a backend server on it.`
      : options.length === 0
        ? t`There are no other servers on this node yet.`
        : t`Fills the address with the server's bridge address; it works only on the same node.`;

  async function pick(serverId: string) {
    setPickError(undefined);
    setCopiedFrom(undefined);
    try {
      const picked = await queryClient.fetchQuery(serverQueryOptions(serverId));
      if (typeof picked.bridge_address !== "string") {
        setPickError(t`This server has no bridge address yet; it gets one at its first start.`);
        return;
      }
      onPick(picked.bridge_address);
      if (!copySecret || onSecret === undefined) return;
      const secret = await readServerVariable(serverId, BACKEND_SECRET_ENV);
      if (secret !== undefined && secret !== "") {
        onSecret(secret);
        setCopiedFrom(picked.name);
      }
    } catch (error) {
      setPickError(failureText(i18n, error, t`The server could not be loaded. Try again.`));
    }
  }
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={pickerId} className="text-sm font-normal">
        <Trans>Fill from a server on this node</Trans>
      </Label>
      <select
        id={pickerId}
        className={selectClass}
        disabled={options.length === 0}
        defaultValue=""
        aria-describedby={copySecret ? `${pickerId}-hint ${statusId}` : `${pickerId}-hint`}
        onChange={(event) => {
          if (event.currentTarget.value !== "") void pick(event.currentTarget.value);
        }}
      >
        <option value="">{t`Choose a backend server`}</option>
        {options.map((candidate) => (
          <option key={candidate.id} value={candidate.id}>
            {candidate.name}
          </option>
        ))}
      </select>
      <p id={`${pickerId}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
      {copySecret && (
        <p id={statusId} role="status" className="text-sm break-words text-muted-foreground">
          {copiedFrom !== undefined
            ? t`The forwarding secret was copied from ${copiedFrom}, which is already set up behind Velocity.`
            : ""}
        </p>
      )}
      {pickError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {pickError}
        </p>
      )}
    </div>
  );
}

function FormField({
  id,
  label,
  error,
  hint,
  children,
}: {
  id: string;
  label: string;
  error: string | undefined;
  hint?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {children}
      {hint !== undefined && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}
