// TASK-0597: the optional settings of a new server. Only what was changed goes
// into the request, so that the default of the panel or the node applies to
// everything else, also when it changes later.
import { EXTERNAL_ID_PATTERN } from "@/features/admin-servers/details-form";
import {
  type CrashDraft,
  crashBeyondOldNodes,
  crashOverrides,
  crashProblems,
  FOLLOW_NODE,
  hasOwnAddress,
  type NetworkMode,
} from "@/features/admin-servers/lifecycle-model";
import { checkDetails } from "@/features/settings/details-rules";
import { type LineProblem, lineProblem } from "@/features/startup/shell-line";
import type { EggDefinition, Node, Schemas } from "@/lib/api";

type CreateRequest = Schemas["ServerCreateRequest"];

export interface CreateSettings {
  description: string;
  externalId: string;
  startOnCompletion: boolean;
  forceOutgoingIp: boolean;
  /** The server's own startup line; null uses the egg's command. */
  own: string | null;
  crash: CrashDraft;
  autostart: boolean;
  /** "" follows the node. */
  timezone: string;
  mode: NetworkMode | "node";
  networkName: string;
}

export const NEW_SETTINGS: CreateSettings = {
  description: "",
  externalId: "",
  startOnCompletion: false,
  forceOutgoingIp: false,
  own: null,
  crash: FOLLOW_NODE,
  autostart: true,
  timezone: "",
  mode: "node",
  networkName: "",
};

/** The mode the server gets: the chosen one, or the node's default where it is known. */
export function effectiveMode(
  settings: Pick<CreateSettings, "mode" | "networkName">,
  node: Node | undefined,
): { mode: NetworkMode | undefined; ownAddress: boolean } {
  const standard = node?.settings?.default_network;
  const followed = settings.mode === "node";
  const mode = followed ? standard?.mode : (settings.mode as NetworkMode);
  const name = followed ? standard?.network_name : settings.networkName;
  return {
    mode,
    ownAddress: mode !== undefined && hasOwnAddress(mode, name, node?.custom_networks),
  };
}

export type SettingsProblem =
  | "description"
  | "external_id"
  | "network_name"
  | "crash:lock_seconds"
  | "crash:excerpt_lines";

/** The settings a node before NodeLink v1.13 cannot apply. */
export type GapProblem = "crash:lock_seconds" | "crash:excerpt_lines" | "autostart" | "timezone";

export interface SettingsRead {
  body: Partial<CreateRequest>;
  problems: SettingsProblem[];
  /** What the chosen node cannot apply; the panel would refuse the server. */
  beyondNode: GapProblem[];
  lineProblem: LineProblem | undefined;
}

export function readCreateSettings(
  settings: CreateSettings,
  {
    outdated,
    ownLine,
    definition,
    takesPort,
    forcible,
  }: {
    /** The chosen node has no NodeLink v1.13 (see `nodeGap`). */
    outdated: boolean;
    /** The viewer may give the server its own startup line and the egg takes one. */
    ownLine: boolean;
    definition: Pick<EggDefinition, "variables"> | undefined;
    /** The server gets a host port on a chosen node. */
    takesPort: boolean;
    /** The network mode and the node allow a forced outgoing IP (see `forcedIpRefusal`). */
    forcible: boolean;
  },
): SettingsRead {
  const problems: SettingsProblem[] = [];
  const externalId = settings.externalId.trim();
  if (checkDetails("name", settings.description).has("/description")) problems.push("description");
  if (externalId !== "" && !EXTERNAL_ID_PATTERN.test(externalId)) problems.push("external_id");
  const body: Partial<CreateRequest> = {
    ...(settings.description !== "" ? { description: settings.description } : {}),
    ...(externalId !== "" ? { external_id: externalId } : {}),
    ...(settings.startOnCompletion ? { start_on_completion: true } : {}),
    // The address is the one of the host port; without one the choice is off.
    ...(settings.forceOutgoingIp && forcible && takesPort ? { force_outgoing_ip: true } : {}),
  };
  for (const field of crashProblems(settings.crash)) problems.push(`crash:${field}`);
  if (settings.mode === "custom" && settings.networkName === "") problems.push("network_name");
  const crash = crashOverrides(FOLLOW_NODE, settings.crash);
  const own = ownLine ? settings.own : null;
  const beyondNode: GapProblem[] = outdated
    ? [
        ...crashBeyondOldNodes(settings.crash).map((field) => `crash:${field}` as const),
        ...(settings.autostart ? [] : ["autostart" as const]),
        ...(settings.timezone === "" ? [] : ["timezone" as const]),
      ]
    : [];
  return {
    body: {
      ...body,
      ...(own !== null ? { startup_command: own } : {}),
      ...(crash !== undefined ? { crash_overrides: crash } : {}),
      ...(settings.autostart ? {} : { autostart: false }),
      ...(settings.timezone !== "" ? { timezone: settings.timezone } : {}),
      ...(settings.mode !== "node" ? { network_mode: settings.mode } : {}),
      ...(settings.mode === "custom" ? { network_name: settings.networkName } : {}),
    },
    problems,
    beyondNode,
    lineProblem:
      own === null
        ? undefined
        : lineProblem(own, definition?.variables.map((variable) => variable.env_name) ?? []),
  };
}

/** The settings of `body` a node older than NodeLink v1.13 cannot apply. */
export function hasLifecycleParts(body: Partial<CreateRequest>): boolean {
  return (
    body.crash_overrides !== undefined ||
    body.autostart !== undefined ||
    body.timezone !== undefined ||
    body.network_mode !== undefined
  );
}
