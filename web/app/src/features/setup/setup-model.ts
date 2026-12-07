// The setup wizard's model (SPEC-0012 D20, D33, D45; TASK-0118): step labels,
// the state query and the one call that completes or skips a step.
import type { MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { queryOptions } from "@tanstack/react-query";
import { api, type SetupState, type SetupStep, type SetupStepUpdate, unwrap } from "@/lib/api";

export const setupKeys = {
  state: ["setup", "state"] as const,
  handover: ["setup", "handover"] as const,
};

/**
 * `GET /api/setup/state`. Without a setup session only `initialized` and
 * `session = false` (D19); 404 `setup_completed` after completion; 403
 * `forbidden` over plain HTTP.
 */
export const setupStateQueryOptions = queryOptions({
  queryKey: setupKeys.state,
  queryFn: async () => withoutHandoverUrl(await unwrap(api.GET("/api/setup/state"))),
  staleTime: 0,
  retry: false,
});

export const STEP_LABELS: Record<SetupStep, MessageDescriptor> = {
  language: msg`Language`,
  instance: msg`Name and address`,
  admin: msg`Admin account`,
  mail: msg`Mail server`,
  recovery: msg`Recovery words`,
  master_key: msg`Master key backup`,
  backup_target: msg`Backup target`,
  node: msg`This server as a node`,
  eggs: msg`Eggs`,
};

/** `PUT /api/setup/steps/{step}`: the wizard's state after the step. */
export function updateSetupStep(step: SetupStep, body: SetupStepUpdate): Promise<SetupState> {
  return unwrap(api.PUT("/api/setup/steps/{step}", { params: { path: { step } }, body }));
}

/** Steps after the admin step use the normal application API with the admin's session (D45(8)). */
export const SESSION_STEPS: ReadonlySet<SetupStep> = new Set([
  "mail",
  "backup_target",
  "node",
  "eggs",
]);

/** The 12-character base32 setup code; spaces and hyphens are ignored (D19). */
export function normalizeSetupCode(raw: string): string {
  return raw.replaceAll(/[\s-]/g, "").toUpperCase();
}

export function setupCodeValid(raw: string): boolean {
  return /^[A-Z2-7]{12}$/.test(normalizeSetupCode(raw));
}

/**
 * The state as the wizard keeps it: `handover_url` carries the one-time token
 * (a secret), so it never enters the query cache, whatever the panel sent.
 */
export function withoutHandoverUrl(state: SetupState): SetupState {
  return state.handover_url === null ? state : { ...state, handover_url: null };
}

/**
 * The handover URL of the instance step (D35, D45(7)): only an https URL on
 * `/setup` of exactly the domain just entered, whose token is in the
 * fragment, is followed; anything else is ignored.
 */
export function handoverTarget(url: string | null, host: string): URL | undefined {
  if (url === null) return undefined;
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "https:" || parsed.pathname !== "/setup") return undefined;
  if (host === "" || parsed.hostname !== host.toLowerCase() || parsed.port !== "") return undefined;
  if (parsed.search !== "" || parsed.username !== "" || parsed.password !== "") return undefined;
  if (!parsed.hash.startsWith("#token=")) return undefined;
  return parsed;
}
