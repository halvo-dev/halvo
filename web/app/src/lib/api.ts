// The one wrapper around the generated panel client (AGENTS.md §8, 05 §3).
// Every request in the app goes through `api`; there are no hand-written fetch calls.
import {
  type ApiClient,
  type components,
  createApiClient,
  type Problem,
  type ProblemCode,
  problems,
} from "@halvo/api-client";

export type Schemas = components["schemas"];
export type User = Schemas["User"];
export type Session = Schemas["Session"];
export type Node = Schemas["Node"];
export type Enrollment = Schemas["Enrollment"];
export type Server = Schemas["Server"];
export type LastCommand = Schemas["LastCommand"];
export type ConsoleToken = Schemas["ConsoleToken"];
export type FieldError = Schemas["FieldError"];
/** The stored egg (SPEC-0002 D49). `Schemas["Egg"]` is only the deprecated server field (D30). */
export type EggRecord = Schemas["EggRecord"];
export type EggSummary = Schemas["EggSummary"];
export type EggDefinition = Schemas["EggDefinition"];
export type EggVariable = Schemas["EggVariable"];
export type EggVariableRules = Schemas["EggVariableRules"];
export type EggImportPreview = Schemas["EggImportPreview"];
export type EggImportIssue = Schemas["EggImportIssue"];
export type AdminServer = Schemas["AdminServer"];
export type InstallStatus = Schemas["InstallStatus"];
export type InstallState = Schemas["InstallState"];
// SPEC-0004 (resources and performance).
export type ServerLimits = Schemas["ServerLimits"];
export type ServerResources = Schemas["ServerResources"];
export type AppliedResources = Schemas["AppliedResources"];
export type EffectiveStartup = Schemas["EffectiveStartup"];
export type ServerExit = Schemas["ServerExit"];
export type ServerJvmSettings = Schemas["ServerJvmSettings"];
export type ServerCpuRequest = Schemas["ServerCpuRequest"];
export type PendingResourceUpdate = Schemas["PendingResourceUpdate"];
export type MigrationStatus = Schemas["MigrationStatus"];
export type NodeCheck = Schemas["NodeCheck"];
export type NodeCpuCore = Schemas["NodeCpuCore"];
export type NodeUsage = Schemas["NodeUsage"];
export type NodeAllocation = Schemas["NodeAllocation"];
export type NodeSettings = Schemas["NodeSettings"];
// SPEC-0005 (core operations).
export type Allocation = Schemas["Allocation"];
export type AllocationRef = Schemas["AllocationRef"];
export type AutoAllocationSettings = Schemas["AutoAllocationSettings"];
export type ServerAllocation = Schemas["ServerAllocation"];
export type AdminServerListItem = Schemas["AdminServerListItem"];
export type DeletionState = Schemas["DeletionState"];
export type Subuser = Schemas["Subuser"];
export type ServerStartup = Schemas["ServerStartup"];
export type StartupVariable = Schemas["StartupVariable"];
export type UserDirectoryEntry = Schemas["UserDirectoryEntry"];
// SPEC-0006 (backups).
export type Backup = Schemas["Backup"];
export type AdminBackup = Schemas["AdminBackup"];
export type Restore = Schemas["Restore"];
// SPEC-0009 (TASK-0088): login states, factors, sudo, account security and API keys.
export type LoginResult = Schemas["LoginResult"];
export type AuthState = Schemas["AuthState"];
export type MfaFactorKind = Schemas["MfaFactorKind"];
export type MfaStatus = Schemas["MfaStatus"];
export type Account = Schemas["Account"];
export type TotpSetup = Schemas["TotpSetup"];
export type RecoveryCodes = Schemas["RecoveryCodes"];
export type Passkey = Schemas["Passkey"];
export type Identity = Schemas["Identity"];
export type OAuthProvider = Schemas["OAuthProvider"];
export type AccountSession = Schemas["AccountSession"];
export type ApiKey = Schemas["ApiKey"];
export type ApiKeyCreate = Schemas["ApiKeyCreate"];
export type ApiKeyCreated = Schemas["ApiKeyCreated"];
export type IdentityProvider = Schemas["IdentityProvider"];
export type IdentityProviderCreate = Schemas["IdentityProviderCreate"];
export type IdentityProviderUpdate = Schemas["IdentityProviderUpdate"];
export type IdentityProviderKind = Schemas["IdentityProviderKind"];
export type IdentityProviderAlg = Schemas["IdentityProviderAlg"];
export type WebAuthnRequestOptionsJSON = Schemas["WebAuthnRequestOptionsJSON"];
export type WebAuthnCreationOptionsJSON = Schemas["WebAuthnCreationOptionsJSON"];
export type WebAuthnAuthenticationResponse = Schemas["WebAuthnAuthenticationResponse"];
export type WebAuthnRegistrationResponse = Schemas["WebAuthnRegistrationResponse"];
// SPEC-0012 (TASK-0118): updates, the setup wizard, the egg index and the mail delivery status.
export type UpdateOverview = Schemas["UpdateOverview"];
export type UpdateRun = Schemas["UpdateRun"];
export type UpdateRunState = Schemas["UpdateRunState"];
export type UpdateStep = Schemas["UpdateStep"];
export type UpdateRelease = Schemas["UpdateRelease"];
export type UpdatePreflight = Schemas["UpdatePreflight"];
export type UpdatePreflightCheck = Schemas["UpdatePreflightCheck"];
export type UpdateIndexState = Schemas["UpdateIndexState"];
export type NodeUpdateState = Schemas["NodeUpdateState"];
export type SetupState = Schemas["SetupState"];
export type SetupStep = Schemas["SetupStep"];
export type SetupStepState = Schemas["SetupStepState"];
export type SetupStepUpdate = Schemas["SetupStepUpdate"];
export type EggIndexSource = Schemas["EggIndexSource"];
export type EggIndexSourceState = Schemas["EggIndexSourceState"];
export type IndexEgg = Schemas["IndexEgg"];
export type MailDeliveryStatus = Schemas["MailDeliveryStatus"];

const PROBLEM_TYPE_PREFIX = "urn:halvo:problem:";

function isProblemCode(value: unknown): value is ProblemCode {
  return typeof value === "string" && Object.hasOwn(problems, value);
}

function isProblem(value: unknown): value is Problem {
  return (
    typeof value === "object" &&
    value !== null &&
    "code" in value &&
    isProblemCode(value.code) &&
    "status" in value &&
    typeof value.status === "number"
  );
}

/** Seconds from a `Retry-After` header (delta-seconds or HTTP date), if present. */
function parseRetryAfter(header: string | null, now: number): number | undefined {
  if (header === null || header.trim() === "") return undefined;
  if (/^\d+$/.test(header.trim())) return Number(header.trim());
  const date = Date.parse(header);
  if (Number.isNaN(date)) return undefined;
  return Math.max(0, Math.ceil((date - now) / 1000));
}

/**
 * A failed panel request. Only the problem code, field pointers and the panel's
 * `detail` (a fixed, safe explanation such as the violated import limit) are
 * kept; the request body is never part of the error (S-13).
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: ProblemCode | undefined;
  readonly fieldErrors: readonly FieldError[];
  readonly retryAfterSeconds: number | undefined;
  readonly detail: string | undefined;
  /** SPEC-0014 D21, D65: why each node in the caller's scope is no deploy candidate. */
  readonly deployRejections: NonNullable<Problem["deploy_rejections"]>;

  constructor(status: number, problem: Problem | undefined, retryAfterSeconds?: number) {
    super(`Panel request failed with status ${status}${problem ? ` (${problem.code})` : ""}`);
    this.name = "ApiError";
    this.status = status;
    this.code = problem?.code;
    this.fieldErrors = problem?.errors ?? [];
    this.retryAfterSeconds = retryAfterSeconds;
    this.detail = typeof problem?.detail === "string" ? problem.detail : undefined;
    this.deployRejections = problem?.deploy_rejections ?? [];
  }
}

export function isApiError(error: unknown, code?: ProblemCode): error is ApiError {
  return error instanceof ApiError && (code === undefined || error.code === code);
}

/** The catalog code of a problem type URI (`urn:halvo:problem:<code>`), or the raw value. */
export function problemCodeFromType(type: string): string {
  return type.startsWith(PROBLEM_TYPE_PREFIX) ? type.slice(PROBLEM_TYPE_PREFIX.length) : type;
}

// Operations whose 401 is an answer, not a lost session: login answers 401
// invalid_credentials, and a 401 on logout means the session is already gone.
// The anonymous reset and setup routes (SPEC-0008 D16, D15, D47) answer 401
// `token_invalid` for a used or expired link; that is no session to restore.
const NO_SESSION_REDIRECT = new Set<string>([
  "/api/client/auth/login",
  "/api/client/auth/logout",
  "/api/client/auth/password-reset",
  "/api/client/auth/password-reset/confirm",
  "/api/client/auth/account-setup",
  "/api/client/auth/account-setup/resend",
  // SPEC-0009: the second step and the first-factor setup answer 401 when the
  // pending session expired (D38); their pages say so and offer a new sign-in.
  "/api/client/auth/passkey/options",
  "/api/client/auth/passkey/verify",
  "/api/client/auth/recover",
  "/api/client/auth/state",
  // SPEC-0009 D46: the email change link answers 401 `token_invalid` for a used
  // or expired link, with or without a session; the page says so.
  "/api/client/account/email/confirm",
  "/api/client/auth/mfa/totp",
  "/api/client/auth/mfa/recovery",
  "/api/client/auth/mfa/email/request",
  "/api/client/auth/mfa/email/verify",
  "/api/client/auth/mfa/passkey/options",
  "/api/client/auth/mfa/passkey/verify",
  "/api/client/auth/setup/totp",
  "/api/client/auth/setup/totp/confirm",
  "/api/client/auth/setup/email",
  "/api/client/auth/setup/email/confirm",
  "/api/client/auth/setup/passkey/options",
  "/api/client/auth/setup/passkey",
  // SPEC-0012 (TASK-0118): the setup wizard's own session (the setup cookie)
  // answers 401 `token_invalid` when it expired or was revoked; the wizard
  // shows the code form again, it is no panel session to restore.
  "/api/setup/state",
  "/api/setup/session",
  "/api/setup/handover",
  "/api/setup/steps/{step}",
  "/api/setup/complete",
]);
// SPEC-0009 D90: 403 `mfa_required` means "this session has not finished its
// second step" (or dropped to `mfa_setup_required` after a policy change, D40).
// Every operation outside the steps themselves sends the user to the step; the
// steps and the session probe (the `_app` route redirects itself) handle it.
const MFA_STEP_PREFIXES = ["/api/client/auth/mfa/", "/api/client/auth/setup/"];
// `POST /api/client/auth/sudo` answers 403 `mfa_required` when it refuses the
// password while password login is off (D92); the sudo dialog shows that.
const MFA_STEP_EXEMPT = new Set<string>([
  "/api/client/auth/session",
  "/api/client/auth/logout",
  "/api/client/auth/sudo",
]);

async function isMfaRequired(schemaPath: string, response: Response): Promise<boolean> {
  if (response.status !== 403) return false;
  if (MFA_STEP_EXEMPT.has(schemaPath)) return false;
  if (MFA_STEP_PREFIXES.some((prefix) => schemaPath.startsWith(prefix))) return false;
  try {
    const body: unknown = await response.clone().json();
    return isProblem(body) && body.code === "mfa_required";
  } catch {
    return false;
  }
}

let mfaRequiredHandler: (() => void) | undefined;

/** Registers what happens when an operation answers 403 `mfa_required` (go to the second step). */
export function setMfaRequiredHandler(handler: (() => void) | undefined): void {
  mfaRequiredHandler = handler;
}
// Operations whose 401 `invalid_credentials` is an answer (a wrong current
// password, SPEC-0003 § 6.1), while any other 401 there means the session is gone.
// SPEC-0009 D9: a wrong password in the sudo dialog is such an answer too, and
// so is the password re-entered for the account deletion (D26, DELETE).
const CREDENTIAL_CHECKS = new Set<string>([
  "/api/client/account",
  "/api/client/account/password",
  "/api/client/auth/sudo",
]);

async function isCredentialAnswer(schemaPath: string, response: Response): Promise<boolean> {
  if (!CREDENTIAL_CHECKS.has(schemaPath)) return false;
  try {
    const body: unknown = await response.clone().json();
    return isProblem(body) && body.code === "invalid_credentials";
  } catch {
    return false;
  }
}

let unauthorizedHandler: (() => void) | undefined;

/** Registers what happens when any call returns 401 (clear the cache, go to /login). */
export function setUnauthorizedHandler(handler: (() => void) | undefined): void {
  unauthorizedHandler = handler;
}

let serverForbiddenHandler: ((serverId: string) => void) | undefined;

/**
 * Registers what happens when a server-scoped client call returns 403: the
 * caller's grants changed (D43), so the server (and its `effective_permissions`)
 * must be refetched for the UI to drop the revoked actions.
 */
export function setServerForbiddenHandler(handler: ((serverId: string) => void) | undefined): void {
  serverForbiddenHandler = handler;
}

let adminForbiddenHandler: (() => void) | undefined;

/**
 * Registers what happens when an admin (application API) call returns 403:
 * the caller's admin grants the UI follows may be stale (SPEC-0010 D53), so
 * they are fetched again.
 */
export function setAdminForbiddenHandler(handler: (() => void) | undefined): void {
  adminForbiddenHandler = handler;
}

interface MaintenanceHandler {
  /** A call answered 503 `maintenance`; `Retry-After` says when to try again. */
  report: (retryAfterSeconds: number | undefined) => void;
  /** A call that maintenance would refuse succeeded: the update is over. */
  end: () => void;
}

let maintenanceHandler: MaintenanceHandler | undefined;

/** Registers what happens on 503 `maintenance` answers and when they stop (SPEC-0012 D13). */
export function setMaintenanceHandler(handler: MaintenanceHandler | undefined): void {
  maintenanceHandler = handler;
}

// D49(1): these stay up during maintenance (the sign-in steps, the state
// probe, sudo, logout, health and the branding files), so their success says
// nothing about the end of maintenance.
const MAINTENANCE_UNGATED = new Set<string>([
  "/api/client/health",
  "/api/application/settings/branding/{asset}",
]);

function maintenanceGated(schemaPath: string): boolean {
  if (schemaPath.startsWith("/api/client/auth/") || MAINTENANCE_UNGATED.has(schemaPath)) {
    return false;
  }
  return schemaPath.startsWith("/api/client/") || schemaPath.startsWith("/api/application/");
}

async function isMaintenance(response: Response): Promise<boolean> {
  if (response.status !== 503) return false;
  try {
    const body: unknown = await response.clone().json();
    return isProblem(body) && body.code === "maintenance";
  } catch {
    return false;
  }
}

const SERVER_SCOPED_PATH = "/api/client/servers/{server_id}";
const SERVER_ID_IN_URL = /^\/api\/client\/servers\/([^/]+)/;

/** The server ID of a 403 on a server-scoped client operation, if this response is one. */
function forbiddenServerId(schemaPath: string, request: Request, response: Response) {
  if (response.status !== 403 || !schemaPath.startsWith(SERVER_SCOPED_PATH)) return undefined;
  // The server itself never answers 403 (no access is 404, D21); refetching it
  // on its own 403 would only loop.
  if (schemaPath === SERVER_SCOPED_PATH && request.method === "GET") return undefined;
  const match = SERVER_ID_IN_URL.exec(new URL(request.url).pathname);
  return match?.[1] === undefined ? undefined : decodeURIComponent(match[1]);
}

function createClient(): ApiClient {
  const client = createApiClient({
    // Same origin; an absolute base keeps `Request` valid outside the browser (Vitest).
    baseUrl: window.location.origin,
    credentials: "same-origin",
    // Resolved per call, so test interceptors installed later still apply.
    fetch: (request) => globalThis.fetch(request),
  });
  client.use({
    async onResponse({ request, response, schemaPath }) {
      const forbiddenServer = forbiddenServerId(schemaPath, request, response);
      if (forbiddenServer !== undefined) serverForbiddenHandler?.(forbiddenServer);
      if (response.status === 403 && schemaPath.startsWith("/api/application/")) {
        adminForbiddenHandler?.();
      }
      if (await isMfaRequired(schemaPath, response)) mfaRequiredHandler?.();
      if (await isMaintenance(response)) {
        maintenanceHandler?.report(
          parseRetryAfter(response.headers.get("Retry-After"), Date.now()),
        );
      } else if (response.ok && maintenanceGated(schemaPath)) {
        maintenanceHandler?.end();
      }
      if (
        response.status === 401 &&
        !NO_SESSION_REDIRECT.has(schemaPath) &&
        !(await isCredentialAnswer(schemaPath, response))
      ) {
        unauthorizedHandler?.();
      }
      return undefined;
    },
  });
  return client;
}

/** The typed panel client. Use it only through `unwrap` so failures become `ApiError`s. */
export const api: ApiClient = createClient();

type FetchResult<T> =
  | { data: T; error?: never; response: Response }
  | { data?: never; error?: unknown; response: Response };

/** Resolves to the success body or throws an `ApiError` with the problem code. */
export async function unwrap<T>(request: Promise<FetchResult<T>>): Promise<T> {
  const result = await request;
  if (result.response.ok) {
    // openapi-fetch types `data` per success status; 204 responses have none.
    return result.data as T;
  }
  const problem = isProblem(result.error) ? result.error : undefined;
  throw new ApiError(
    result.response.status,
    problem,
    parseRetryAfter(result.response.headers.get("Retry-After"), Date.now()),
  );
}
